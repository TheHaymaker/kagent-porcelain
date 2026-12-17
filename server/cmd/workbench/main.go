// Command workbench is the Workbench server: kagent's controller with
// Workbench's authenticator, authorizer, tables, gRPC services and MCP tools
// compiled in. One process, one API, one database, one audit stream.
//
// It reads kagent's controller configuration exactly as kagent's own binary
// does, plus a Workbench configuration file.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/app"
	kconfig "github.com/kagent-dev/kagent/go/core/pkg/config"
	"github.com/kagent-dev/kagent/go/core/pkg/migrations"
	"github.com/kagent-dev/kagent/go/core/pkg/postgres"
	"golang.org/x/oauth2/google"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/durationpb"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/thehaymaker/kagent-porcelain/server/internal/accesstoken"
	"github.com/thehaymaker/kagent-porcelain/server/internal/api"
	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/authz"
	"github.com/thehaymaker/kagent-porcelain/server/internal/autocreate"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/botlib"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/config"
	"github.com/thehaymaker/kagent-porcelain/server/internal/connector"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/evidence"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hooks"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/images"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ledger"
	"github.com/thehaymaker/kagent-porcelain/server/internal/lesson"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/mcptools"
	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging/teams"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/preview"
	"github.com/thehaymaker/kagent-porcelain/server/internal/readiness"
	"github.com/thehaymaker/kagent-porcelain/server/internal/registry"
	"github.com/thehaymaker/kagent-porcelain/server/internal/schedule"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/usage"
	"github.com/thehaymaker/kagent-porcelain/server/internal/workflow"
	"github.com/thehaymaker/kagent-porcelain/server/internal/writeback"
	wbmigrations "github.com/thehaymaker/kagent-porcelain/server/migrations"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	kagentPath := flag.String("config", "/etc/kagent/controller.yaml", "kagent controller configuration")
	wbPath := flag.String("workbench-config", "/etc/workbench/workbench.yaml", "Workbench configuration")
	check := flag.Bool("check-config", false, "validate both configurations and exit")
	access := flag.String("check-integration-access", "", "report a GitLab integration's token scopes and project role, then exit")
	addTools := flag.String("add-bot-tools", "", "grant bots tools, and turn handoff on, then exit: "+
		"<bot id>:<server>:<tool>[,<tool>...][;<bot id>:<server>:<tool>...] or <bot id>:+handoff")
	setStatus := flag.String("set-bot-status", "", "pause or resume a bot, then exit: <bot id>:<paused|active>[:<reason>]")
	crewTools := flag.String("add-crew-tools", "", "allow crews more tools, then exit: <crew id>:<server>:<tool>[,<tool>...][;...]")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	runServer := run
	if *access != "" {
		runServer = func(ctx context.Context, kagentPath, wbPath string, _ bool) error {
			return checkIntegrationAccess(ctx, kagentPath, wbPath, *access, os.Stdout)
		}
	}
	if *addTools != "" {
		runServer = func(ctx context.Context, kagentPath, wbPath string, _ bool) error {
			return addBotTools(ctx, kagentPath, wbPath, *addTools, os.Stdout)
		}
	}
	if *setStatus != "" {
		runServer = func(ctx context.Context, kagentPath, wbPath string, _ bool) error {
			return setBotStatus(ctx, kagentPath, wbPath, *setStatus, os.Stdout)
		}
	}
	if *crewTools != "" {
		runServer = func(ctx context.Context, kagentPath, wbPath string, _ bool) error {
			return addCrewTools(ctx, kagentPath, wbPath, *crewTools, os.Stdout)
		}
	}
	if err := runServer(ctx, *kagentPath, *wbPath, *check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// keepConversations turns kagent's idle-session expiry off unless the
// configuration sets it. kagent deletes a session a week after its last turn
// by default, but Workbench keeps pointing at sessions long after: an app's
// "Open the conversation", work items, approvals and the audit log. An
// explicit sessions.idleTtl is respected.
func keepConversations(cfg *configv1.ControllerConfig) {
	if cfg.Sessions == nil {
		cfg.Sessions = &configv1.SessionsConfig{}
	}
	if cfg.Sessions.IdleTtl == nil {
		cfg.Sessions.IdleTtl = durationpb.New(0)
	}
}

func run(ctx context.Context, kagentPath, wbPath string, check bool) error {
	kcfg := &configv1.ControllerConfig{}
	if err := kconfig.Load(kagentPath, kcfg); err != nil {
		return err
	}
	keepConversations(kcfg)
	kconfig.DefaultController(kcfg)
	if err := kconfig.Validate(kcfg); err != nil {
		return err
	}
	kconfig.ResolveControllerPaths(kcfg, kagentPath)
	cfg, err := config.Load(wbPath)
	if err != nil {
		return err
	}
	if check {
		return nil
	}
	log := slog.Default()

	internalKey, err := readSecret(cfg.Identity.InternalKeyFile)
	if err != nil {
		return fmt.Errorf("identity.internalKeyFile: %w", err)
	}

	// Workbench's tables share kagent's database and login, in their own
	// schema. kagent migrates them (ExtraMigrations) before serving.
	pool, err := openDB(ctx, kcfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	db := store.New(pool)

	pol := cfg.Policy()
	authorizer, err := authz.New(cfg.Authorization, cfg.ApproverGroups())
	if err != nil {
		return err
	}
	signIns := &links{store: db, seen: map[string]time.Time{}}
	authn, err := identity.New(cfg.Identity.Issuers, identity.NewDiscoveryKeySet(ctx, nil), signIns, internalKey)
	if err != nil {
		return err
	}
	authn.SystemGroups = cfg.Authorization.PlatformGroups

	kc, err := kagent.Dial(kcfg.GetServer().GetBindAddress(), authn)
	if err != nil {
		return err
	}
	defer kc.Close()

	recorder := audit.StoreRecorder{Store: db, Log: log}
	notifier := &notify.Notifier{Store: db, BaseURL: cfg.PublicURL, Log: log}
	googleClient := googleClients(ctx, log)
	if s := cfg.Notifications.SMTP; s != nil {
		notifier.Deliverers = append(notifier.Deliverers, notify.SMTP{Addr: s.Addr, From: s.From, Auth: smtpAuth(s.Addr)})
	}
	if t := cfg.Notifications.Teams; t != nil {
		secret, err := readSecret(t.SecretFile)
		if err != nil {
			return fmt.Errorf("notifications.teams.secretFile: %w", err)
		}
		notifier.Deliverers = append(notifier.Deliverers, notify.Webhook{Name: notify.Teams, URL: t.URL, Secret: secret})
	}
	if cfg.Notifications.FCMProject != "" {
		notifier.Deliverers = append(notifier.Deliverers, notify.FCM{Project: cfg.Notifications.FCMProject, Client: googleClient(), Store: db})
	}

	var deployer registry.Deployer = registry.LogDeployer{}
	if cfg.Production.Deployer == "cloudrun" {
		deployer = &registry.CloudRun{Config: cfg.Production.CloudRun, Client: googleClient()}
	} else {
		log.Warn("production deployer is \"log\": promotions are recorded but nothing is deployed")
	}
	reg := &registry.Registry{Store: db, Deployer: deployer, Audit: recorder, Notify: notifier}
	approvals := &approval.Service{Store: db, Policy: pol, Kagent: kc, Audit: recorder, Notify: notifier, Promoter: reg,
		CallbackURL: cfg.Hooks.CallbackURL, Log: log}
	validator, err := components.NewValidator()
	if err != nil {
		return err
	}
	meter := &usage.Meter{Store: db, Notify: notifier}
	provisioner, gateway, err := crewProvisioner(cfg.Crews, googleClient)
	if err != nil {
		return err
	}
	crews, bots := newCrewsAndBots(cfg, db, recorder, kc, provisioner, log)
	approvals.Crews = crews
	lessons, consolidator, err := newLessons(cfg.Lessons, db, recorder, log)
	if err != nil {
		return err
	}
	lessons.Crews = crews
	bots.Approvals = approvals
	// The crew's approval reviewer looks at data sharing, connector deploy
	// and workflow publish requests first (P3.10).
	approvals.Reviewers = bots
	// A crew that has spent its budget starts no more bot runs (P0.6).
	bots.Budget = meter
	approvals.Appliers = map[policy.Kind]approval.Applier{policy.BotChange: bots}
	crews.BotCrew = botCrew(bots)
	// The conductor starts task sessions as the goal's requester over
	// loopback A2A, like every other Workbench call into kagent; a task
	// assigned to a bot runs as the bot's agent.
	// A task waits, saying why, while its crew or requester is over budget.
	conductor := &ledger.Conductor{Store: db, Sessions: kc, Bots: bots, Budget: meter, Audit: recorder, CallbackURL: cfg.Hooks.CallbackURL,
		Phases: cfg.Work.PhaseAgents, MaxAttempts: cfg.Work.MaxAttempts, Log: log}
	ingestion, err := setupIngest(cfg, db, recorder, googleClient, log)
	if err != nil {
		return err
	}
	integrations, err := setupIntegrations(cfg, ingestion, db, recorder, log)
	if err != nil {
		return err
	}
	var runFinished func(context.Context, store.Bot, store.BotRun, string)
	if ingestion != nil {
		runFinished = triageFinished(ingestion.consumer, log)
	}
	botRunners, closeBots, err := botRunnables(ctx, cfg.Bots, bots, kcfg.GetServer().GetBindAddress(), authn, kc, runFinished, log)
	if err != nil {
		return err
	}
	defer closeBots()
	if ingestion != nil {
		ingestion.consumer.Crews = crews
		// A crew may tighten who starts its bots (P5.13).
		ingestion.consumer.Starts = crews
		// A crew's maintainers hear about items Triage leaves for a person.
		ingestion.consumer.Notify = notifier
		if botRunners != nil {
			// Bots run: routed work starts them (ADR 0009, 0010).
			ingestion.consumer.Starter = bots
			// A bot that used its runs on a merge request, or whose crew has
			// spent its budget, is a refusal, not trouble that may pass: the
			// item waits at once, with the reason, instead of being retried.
			ingestion.consumer.Refused = func(err error) bool {
				return errors.Is(err, bot.ErrRunLimit) || errors.Is(err, usage.ErrBudgetSpent)
			}
		}
	}
	server := &api.Server{Store: db, Authz: authorizer, Approvals: approvals, Registry: reg, Meter: meter, Components: validator,
		Links: authn, Kagent: kc, Audit: recorder, Policy: pol, Crews: crews, WorkCrews: crews, Work: conductor, Lessons: lessons, Bots: bots}
	// The preview proxy (requirement 32): test versions framed in Workbench,
	// from an origin and a listener of their own.
	var previewProxy *preview.Proxy
	if p := cfg.Preview; p != nil {
		signer, err := preview.NewSigner(internalKey)
		if err != nil {
			return err
		}
		origin, err := preview.ParseOrigin(p.Origin)
		if err != nil {
			return fmt.Errorf("preview.origin: %w", err)
		}
		server.Previews = &preview.Linker{Signer: signer, Origin: origin, ServicePrefix: p.ServicePrefix}
		// With the proxy on, a preview is only ever the app's own service.
		reg.PreviewAddress = server.Previews.CheckAddress
		previewProxy = &preview.Proxy{Signer: signer, Origin: origin, Apps: api.PreviewApps{Store: db}, FrameAncestors: p.FrameAncestors,
			ServicePrefix: p.ServicePrefix, Audience: p.Audience, SessionTTL: p.SessionTTL.D(), Log: log}
		switch {
		case p.IDToken == "none":
		case p.IDToken == "metadata" || p.IDToken == "" && p.Audience != "":
			previewProxy.IDToken = preview.MetadataIDToken(nil)
		default:
			// IAP on a Cloud Run service refuses an ID token for the service's
			// own address; a JWT signed as the server's account passes.
			previewProxy.IDToken, previewProxy.Audience = (&preview.SignedJWT{}).Token, ""
		}
	}
	if b := cfg.Work.EvidenceBucket; b != "" {
		server.Evidence = &evidence.GCS{Bucket: b, HTTP: googleClient()}
	}
	if gateway != nil {
		// The bot form offers the models the gateway serves.
		server.Models = gateway
	}
	if cfg.Crews.LiteLLM != nil {
		server.DefaultBotModel = cfg.Crews.LiteLLM.AgentModel
		server.HiddenBotModels = cfg.Crews.LiteLLM.HiddenModels
		server.BotModelList = cfg.Crews.LiteLLM.Models
	}
	if ingestion != nil {
		server.Ingest = ingestion.consumer
		// A bot's "Takes work from" names the rules that route to it.
		bots.Rules = ingestion.consumer.Rules
	}
	// Readiness reads kagent as the server itself: a person needs to know an
	// Agent or tool server is missing even where kagent would not show it
	// to them.
	server.Readiness = &readiness.Service{Store: db, Crews: crews, HasTemplate: bot.HasTemplate,
		Cluster: readiness.KagentCluster{Kagent: kc, As: identity.SystemPrincipal}}
	// Create, on a readiness check or a waiting work item, makes the crews
	// and bots routing names but Workbench does not have (P1.24).
	createdBudget, err := cfg.Crews.CreatedCrewBudget(os.Getenv)
	if err != nil {
		return err
	}
	server.Missing = &autocreate.Service{Store: db, Crews: crews, Bots: bots, Notify: notifier, Audit: recorder,
		PlatformGroups: cfg.Authorization.PlatformGroups, BudgetCents: createdBudget}
	if ingestion != nil {
		server.Readiness.Rules = ingestion.consumer.Rules
		server.Missing.Items = ingestion.consumer
		server.Missing.Rules = ingestion.consumer.Rules
		ingestion.consumer.HasTemplate = bot.HasTemplate
	}
	if seedDefaults(cfg.Crews, provisioner) {
		// The default crews and bots (P1.25) are made, where missing, at
		// every start, so each deploy seeds them; existing ones are kept.
		go func() {
			res, err := server.Missing.Seed(ctx)
			if err != nil {
				log.WarnContext(ctx, "seeding the default crews failed", "error", err)
				return
			}
			log.InfoContext(ctx, "seeded the default crews", "crew", res.Crew.Slug, "newCrew", res.NewCrew, "bots", res.Bots, "skipped", res.Skipped)
		}()
		// Each person's "My work" crew (P1.25) is made at their first
		// sign-in, and gets default bots it lacks at later ones.
		signIns.setSignedIn(func(ctx context.Context, p store.Person) {
			res, err := server.Missing.MyWork(ctx, p)
			if err != nil {
				log.WarnContext(ctx, "seeding a My work crew failed", "person", p.ID, "error", err)
				return
			}
			if res.NewCrew || len(res.Bots) > 0 || len(res.Skipped) > 0 {
				log.InfoContext(ctx, "seeded a My work crew", "crew", res.Crew.Slug, "newCrew", res.NewCrew, "bots", res.Bots, "skipped", res.Skipped)
			}
		})
	}
	server.Integrations = integrations
	if integrations != nil {
		// Crew secrets (P4.4) are sealed with the integrations' credential
		// key, each under its own prefixed ID.
		server.Secrets = integrations.Sealer
		// A setup run's Connect button stores the token it makes as a
		// crew secret through the same sealing (ADR 0022).
		integrations.CrewSecrets = server
	}
	server.Schedules = &schedule.Service{Kagent: kc, Bots: db, Audit: recorder, Reports: db, ReportAgent: cfg.Work.ReportAgent}
	// Personal tokens and CI keys (P5.14): checked on every request, and
	// accepted on /mcp only.
	tokens := &accesstoken.Service{Store: db, Audit: recorder, IsPlatform: func(g []string) bool { return authorizer.Has(g, authz.PlatformEngineer) }}
	authn.Tokens, server.Tokens = tokens, tokens
	tools := &mcptools.Tools{Store: db, Registry: reg, Approvals: approvals, Components: validator, Audit: recorder, Work: conductor, Lessons: lessons, Bots: bots,
		Reports:    server.Schedules,
		IsPlatform: func(g []string) bool { return authorizer.Has(g, authz.PlatformEngineer) },
		// The agent builder offers a new bot only the models its crew allows.
		BotModels: func(ctx context.Context, crewID string) ([]string, string, error) {
			m, err := crews.AllowedModels(ctx, crewID)
			return m, crews.DefaultModel, err
		}}
	imageSvc, err := newImages(cfg.Images, db)
	if err != nil {
		return err
	}
	tools.Images, server.Images = imageSvc, imageSvc
	// The Concierge offers integration setup runs (ADR 0022).
	tools.Integrations = integrations
	if sb := cfg.Integrations.SetupBrowserConfig(); sb != nil && integrations != nil {
		// The guided setup browser (phase 2): one pod per run, in its own
		// namespace, which only reaches the GitLab host and sign-in hosts.
		kube, ok := provisionerKube(provisioner)
		if !ok {
			return errors.New("integrations.setupBrowser needs crews.kubernetes: the browser runs in the cluster")
		}
		integrations.SetupBrowser = &integration.SetupBrowser{SignInHosts: sb.SignInHosts,
			Pods: integration.KubeBrowsers{Client: kube.Client, Namespace: sb.Namespace, Image: sb.Image,
				EgressProxy: sb.EgressProxy, Headless: sb.Headless}}
		// Ends runs whose server went away and removes pods no run holds.
		ingestion.workers = append(ingestion.workers, &integration.BrowserReaper{Service: integrations})
		log.Info("the Setup card's guided browser is on", "namespace", sb.Namespace, "headless", sb.Headless)
	}
	if cfg.Connectors != nil {
		// Connector test copies (P4.5) run in their own namespace, apart from
		// the crews' real tools; they need the cluster crews use.
		kube, ok := provisionerKube(provisioner)
		if !ok {
			return errors.New("connectors needs crews.kubernetes: test copies run in the cluster")
		}
		tools.Connectors = &connector.Service{Store: db, Cluster: connector.Kube{Client: kube.Client}, Caller: connector.MCPCaller{},
			Config: *cfg.Connectors, Audit: recorder, Log: log, SecretValue: server.CrewSecretValue,
			IsPlatform: func(g []string) bool { return authorizer.Has(g, authz.PlatformEngineer) },
			Role: func(ctx context.Context, personID string, groups []string, crewID string) (string, error) {
				r, err := crews.RoleOf(ctx, personID, groups, crewID)
				return string(r), err
			}}
	}
	lib, err := newLibrary(cfg, pol, db, approvals, authorizer, validator, crews, recorder, googleClient, log)
	if err != nil {
		return err
	}
	if lib != nil {
		server.Library, tools.Library = lib, lib
		// Library skills on bots (P2.26 option A): each pin is resolved and
		// its digest checked when it is set and whenever the Agent is applied.
		bots.Skills = lib
		approvals.Decided = append(approvals.Decided, lib.ApprovalDecided)
		consolidator.Library = library.LessonSkills{Library: lib}
		// Crew conventions (P5.15) are drafted into the Library as a skill.
		lessons.Conventions = library.LessonSkills{Library: lib}
		// The bot library (P1.26): crews share bots through the Library,
		// and a newly published version reaches the bots that follow it.
		server.BotLibrary = &botlib.Service{Store: db, Bots: bots, Library: lib, Crews: crews, Audit: recorder,
			IsPlatform: func(g []string) bool { return authorizer.Has(g, authz.PlatformEngineer) }}
		lib.Published = append(lib.Published, server.BotLibrary.Follow)
		if tools.Connectors != nil {
			// Connector deploys (P4.6): approved, a merge request in the
			// crew's GitOps project, like a Library install.
			tools.Connectors.Approvals, tools.Connectors.GitOps = approvals, lib.GitOps
			tools.Connectors.GitOpsCrews = library.DirectoryCrews{Records: crews, PathTemplate: cfg.Library.GitOps.PathTemplate}
			approvals.Appliers[policy.ConnectorDeploy] = tools.Connectors
		}
	}
	// Crew workflows (P6.2): a published workflow is a routing rule, tool
	// grants and a goal template, and each of its runs is a goal.
	var flows *workflow.Service
	if lib != nil {
		flows = &workflow.Service{Store: db, Checker: lib, Approvals: approvals, Bots: bots, Goals: conductor, Audit: recorder, Log: log,
			IsPlatform: func(g []string) bool { return authorizer.Has(g, authz.PlatformEngineer) },
			Role: func(ctx context.Context, personID string, groups []string, crewID string) (string, error) {
				r, err := crews.RoleOf(ctx, personID, groups, crewID)
				return string(r), err
			}}
		if integrations != nil {
			// The routing rule is proposed in the crew's linked repository.
			flows.Routing = integrations
		}
		approvals.Appliers[policy.WorkflowPublish] = flows
		conductor.Reported = flows.Reported
		server.Workflows, tools.Workflows = flows, flows
		if ingestion != nil && botRunners != nil {
			// Work a rule sends to a published workflow starts a run of it;
			// everything else still starts the bot.
			flows.Next = ingestion.consumer.Starter
			ingestion.consumer.Starter = flows
		}
	}

	var hookExtras []route
	hookHandler := &hooks.Handler{Approvals: approvals, Meter: meter, Work: conductor, PushIssuer: cfg.Hooks.PushIssuer, PushURL: cfg.Hooks.CallbackURL,
		Bots: bots, Log: log, Ready: func(ctx context.Context) error { return pool.Ping(ctx) }}
	if cfg.Hooks.CallbackURL != "" {
		hookHandler.PushKeys = hooks.RemoteKeys(ctx, "http://"+loopback(kcfg.GetServer().GetBindAddress())+"/.well-known/jwks.json")
	}
	if cfg.Hooks.UsageSecretFile != "" {
		if hookHandler.UsageSecret, err = readSecret(cfg.Hooks.UsageSecretFile); err != nil {
			return fmt.Errorf("hooks.usageSecretFile: %w", err)
		}
	}
	if ingestion != nil {
		hookHandler.Ingest = ingestion.receivers
	}

	// Chat over Teams (ADR 0015): a channel-neutral driver, the Bot
	// Framework transport on its own listener, and Teams notifications
	// through the same bot.
	var messagingMux *http.ServeMux
	var teamsReplier writeback.TeamsReplier
	if t := cfg.Messaging.Teams; t != nil {
		password, err := readSecret(t.AppPasswordFile)
		if err != nil {
			return fmt.Errorf("messaging.teams.appPasswordFile: %w", err)
		}
		var work messaging.WorkSink = messaging.NoWork{}
		if ingestion != nil {
			// A channel message that mentions a crew is that crew's work.
			work = teams.WorkSink{Ingest: ingestion.receivers, Crews: crews}
		}
		driver := &messaging.Driver{Store: db, Agent: kc, Approvals: approvals, Audit: recorder, Components: validator,
			Work: work, DefaultAgent: cfg.Messaging.DefaultAgent, PublicURL: cfg.PublicURL,
			StreamInterval: cfg.Messaging.StreamInterval.D(), Log: log}
		transport := &teams.Transport{
			Verifier:     &teams.Verifier{AppID: t.AppID, Issuers: t.Issuers, Keys: teams.NewOpenIDKeys(ctx, t.OpenIDMetadataURL, nil)},
			Connector:    &teams.RESTConnector{Client: teams.TokenClient(ctx, t.AppID, string(password), t.AppTenant), ServiceHosts: t.ServiceHosts},
			Driver:       driver,
			LinkedIssuer: t.LinkedIssuer,
			Tenants:      t.Tenants,
			Log:          log,
		}
		driver.AddChannel(messaging.Channel{Transport: transport, Renderer: teams.Renderer{BaseURL: cfg.PublicURL}})
		teamsReplier = transport
		teamsNotifier := messaging.Notifier{Driver: driver, Name: notify.Teams, Transport: teams.ChannelName}
		notifier.Deliverers = append(notifier.Deliverers, teamsNotifier)
		messagingMux = http.NewServeMux()
		messagingMux.Handle("POST "+teams.MessagesPath, transport)
		messagingMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		if t.NotifySecretFile != "" {
			secret, err := readSecret(t.NotifySecretFile)
			if err != nil {
				return fmt.Errorf("messaging.teams.notifySecretFile: %w", err)
			}
			hookExtras = append(hookExtras, route{"POST /hooks/teams/notify", messaging.WebhookReceiver{Notifier: teamsNotifier, Store: db, Secret: secret}})
		}
	}

	// Bots reply where their work came from (requirement 28); Teams replies
	// go through the messaging transport.
	tools.WriteBack = writeback.New(cfg.WriteBack, &http.Client{Timeout: 30 * time.Second}, teamsReplier, recorder)
	server.Readiness.WriteBack = func(source string) bool { _, ok := tools.WriteBack.Adapters[source]; return ok }
	// A bot started on a GitLab merge request or pipeline is told the head
	// commit's pipeline state, read with the same credentials (P1.30).
	bots.Pipelines = tools.WriteBack
	if integrations != nil {
		// A GitLab integration with a stored credential posts with it; the
		// server-wide writeBack.gitlab token covers the rest.
		tools.WriteBack.Integrations = integrations
	}
	if ingestion != nil {
		// Triage hands off through the consumer and posts its reason on
		// the issue (ADR 0020 section 8).
		tools.Ingest = ingestion.consumer
		ingestion.consumer.WriteBack = tools.WriteBack
	}
	// The Review panel (P1.19): a crew member asks on a merge request, its
	// two reviewers (different model families) review it as tasks of one
	// goal, and Workbench posts one comment with what they found. A third
	// family's checker joins once one is enabled.
	conductor.Panel = &ledger.Panel{DefaultModel: cfg.Crews.LiteLLM.AgentModel, Post: panelPoster(db, tools.WriteBack)}
	if ingestion != nil {
		ingestion.consumer.Panel, ingestion.consumer.Members = conductor, crews
	}

	opts := app.Options{
		Authenticator: authn,
		Authorizer:    authorizer,
		ExtraMigrations: []migrations.Source{{Name: "workbench", Schema: wbmigrations.Schema,
			TrackingTable: wbmigrations.TrackingTable, FS: wbmigrations.FS, Dir: "."}},
		GRPCServices:   server.Register,
		MethodPolicies: api.MethodPolicies(),
		// The person-facing tools are known once the tools are registered,
		// which kagent does while starting.
		MCPExtensions: func(m *mcpsdk.Server) error {
			if err := tools.Register(m); err != nil {
				return err
			}
			server.PersonTools = tools.PersonTools()
			return nil
		},
		SetupWithManager: func(m manager.Manager) error {
			if err := m.Add(approval.Redeliver{Service: approvals, Interval: cfg.RedeliverInterval.D()}); err != nil {
				return err
			}
			// A request the reviewer bot has not decided in 30 minutes goes
			// to a crew maintainer.
			if err := m.Add(approval.ReviewSweep{Service: approvals}); err != nil {
				return err
			}
			if err := m.Add(ledger.Sweeper{Conductor: conductor, Interval: cfg.Work.SweepInterval.D()}); err != nil {
				return err
			}
			if provisioner != nil && (provisioner.Keys != nil || provisioner.Bots != nil || provisioner.Credentials != nil || bots.Agents != nil) {
				// Crews' gateway keys carry their budgets (ADR 0019, phase 0),
				// their namespaces hold what the bot pack needs (P1.18), and
				// then their bots' Agents (P1.29).
				r := crew.GatewayReconciler{Service: crews, Interval: cfg.Crews.SyncInterval.D()}
				if bots.Agents != nil {
					r.After = func(ctx context.Context) { bots.SyncAgents(ctx) }
				}
				if err := m.Add(r); err != nil {
					return err
				}
			}
			if ingestion != nil {
				for _, w := range ingestion.workers {
					if err := m.Add(w); err != nil {
						return err
					}
				}
			}
			if flows != nil {
				if err := m.Add(&workflow.Scheduler{Service: flows, Log: log}); err != nil {
					return err
				}
			}
			if lib != nil {
				if err := m.Add(library.Reconciler{Service: lib, Interval: cfg.Library.ReconcileInterval.D()}); err != nil {
					return err
				}
			}
			if err := m.Add(consolidator); err != nil {
				return err
			}
			for _, r := range botRunners {
				if err := m.Add(r); err != nil {
					return err
				}
			}
			if bq := cfg.Audit.BigQuery; bq != nil {
				return m.Add(&audit.BigQueryExporter{Store: db, Client: googleClient(), Config: *bq, Log: log})
			}
			return nil
		},
	}

	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return app.Run(ctx, kcfg, opts) })
	hookMux := hookHandler.ServeMux()
	for _, r := range hookExtras {
		hookMux.Handle(r.pattern, r.handler)
	}
	group.Go(func() error { return serveHooks(ctx, cfg.Hooks.BindAddress, hookMux) })
	if messagingMux != nil {
		group.Go(func() error { return serveMessaging(ctx, cfg.Messaging.BindAddress, messagingMux) })
	}
	if previewProxy != nil {
		group.Go(func() error { return servePreview(ctx, cfg.Preview.BindAddress, previewProxy) })
	}
	return group.Wait()
}

// openDB opens Workbench's tables: kagent's database and login, with
// Workbench's schema on the search path.
func openDB(ctx context.Context, kcfg *configv1.ControllerConfig) (*pgxpool.Pool, error) {
	dbURL, err := kconfig.ReadSecret(kcfg.GetDatabase().GetReadWrite().GetUrlFile())
	if err != nil {
		return nil, fmt.Errorf("database.readWrite.urlFile: %w", err)
	}
	// Same login and role as kagent's read/write pool; see
	// deploy/database/grants.sql for the privileges that role needs.
	poolCfg, err := postgres.PoolConfig(strings.TrimSpace(dbURL), kcfg.GetDatabase().GetReadWrite().GetRole())
	if err != nil {
		return nil, fmt.Errorf("database.readWrite: %w", err)
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{wbmigrations.Schema}.Sanitize()
	return pgxpool.NewWithConfig(ctx, poolCfg)
}

// googleClients returns Google Cloud clients with the pod's default
// credentials, or the plain client when there are none.
func googleClients(ctx context.Context, log *slog.Logger) func() *http.Client {
	return func() *http.Client {
		c, err := google.DefaultClient(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			log.Error("google credentials unavailable", "error", err)
			return http.DefaultClient
		}
		return c
	}
}

// newCrewsAndBots builds the crew and bot services as the server runs them.
// The caller sets the bot service's Approvals, and whatever else it needs
// (sessions, schedules, rules).
func newCrewsAndBots(cfg *config.Config, db *store.Store, recorder audit.Recorder, kc crew.Sessions, provisioner *crew.Provisioner,
	log *slog.Logger) (*crew.Service, *bot.Service) {
	// Crews answer membership for work items, lessons, the Library and the
	// work ledger, and their ceilings narrow approvals in the sessions they
	// own (ADR 0007).
	crews := &crew.Service{Store: db, Audit: recorder, Org: cfg.Policy(), Kagent: kc, Provisioner: provisioner,
		DefaultBudgetCents: cfg.Crews.DefaultMonthlyBudgetCents, Log: log}
	if l := cfg.Crews.LiteLLM; l != nil {
		// The organisation's model list: what a crew may allow its bots.
		crews.Models, crews.DefaultModel = l.Models, l.AgentModel
	}
	bots := &bot.Service{Store: db, Audit: recorder, CrewTools: crews, CrewModels: crews, Log: log}
	if kube, ok := provisionerKube(provisioner); ok && (cfg.Crews.BotAgents == nil || *cfg.Crews.BotAgents) {
		// The server applies each bot's Agent in its crew's namespace
		// (P1.29), after crew provisioning has put its prerequisites there.
		bots.Agents = &bot.Agents{Kube: kube, Models: provisioner}
		if provisioner.Bots != nil {
			bots.Agents.Harness = provisioner.Bots.Harness
		}
	}
	return crews, bots
}

// seedDefaults says whether the server seeds the default crews when it
// starts: as crews.seedDefaults says, else when crews are provisioned on a
// real cluster.
func seedDefaults(c config.CrewsConfig, p *crew.Provisioner) bool {
	if c.SeedDefaults != nil {
		return *c.SeedDefaults
	}
	_, ok := provisionerKube(p)
	return ok
}

// provisionerKube is the cluster crew provisioning uses, when it is a real
// one the bot service can apply Agents with.
func provisionerKube(p *crew.Provisioner) (crew.Kube, bool) {
	if p == nil {
		return crew.Kube{}, false
	}
	k, ok := p.Kube.(crew.Kube)
	return k, ok
}

// crewProvisioner builds crew provisioning from configuration. Each part is
// optional; with Kubernetes off, crews are records only and stay pending.
// The model gateway's client is returned too, nil when none is configured:
// it also lists the models a bot may use.
func crewProvisioner(c config.CrewsConfig, googleClient func() *http.Client) (*crew.Provisioner, *crew.LiteLLM, error) {
	if !c.Kubernetes {
		return nil, nil, nil
	}
	rc, err := ctrlconfig.GetConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("crews.kubernetes: %w", err)
	}
	kube, err := client.New(rc, client.Options{})
	if err != nil {
		return nil, nil, fmt.Errorf("crews.kubernetes: %w", err)
	}
	var gateway *crew.LiteLLM
	p := &crew.Provisioner{Kube: crew.Kube{Client: kube}, Project: c.GCPProject}
	if c.GCPProject != "" {
		p.IAM = crew.GCPIAM{Client: googleClient(), Project: c.GCPProject}
	}
	if l := c.LiteLLM; l != nil {
		master, err := readSecret(l.MasterKeyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("crews.liteLLM.masterKeyFile: %w", err)
		}
		lite := crew.NewLiteLLM(&http.Client{Timeout: 30 * time.Second}, l.URL, string(master))
		p.Keys, gateway = lite, &lite
		if l.AgentModel != "" {
			p.Model = &crew.GatewayModel{Name: cmp.Or(l.ModelConfigName, "workbench-gemini"),
				BaseURL: cmp.Or(l.AgentURL, strings.TrimRight(l.URL, "/")+"/v1"), Model: l.AgentModel}
			p.Models = l.Models
		}
	}
	if cp := c.CredentialProvider; !cp.Disabled {
		keep := cp.Keep
		if len(keep) == 0 {
			keep = []string{"kagent"}
			if b := c.BotPrerequisites; b != nil && b.From != "" {
				keep = []string{b.From}
			}
		}
		p.Credentials = crew.KubeCredentialAccess{Client: kube, Namespace: cp.Namespace, ConfigMap: cp.ConfigMap, Deployment: cp.Deployment, Keep: keep}
	}
	if b := c.BotPrerequisites; b != nil {
		p.Bots = &crew.BotPrerequisites{From: b.From, Harness: cmp.Or(b.Harness, crew.DefaultBotHarness),
			Servers: b.Servers, OptionalServers: b.OptionalServers, WorkerPoolReplicas: b.WorkerPoolReplicas}
		if p.Bots.Servers == nil {
			p.Bots.Servers = crew.DefaultBotServers
		}
		if p.Bots.OptionalServers == nil {
			p.Bots.OptionalServers = crew.DefaultOptionalBotServers
		}
	}
	return p, gateway, nil
}

// newLibrary builds the Library from its configuration, or returns nil when
// it is not configured.
func newLibrary(cfg *config.Config, pol policy.Policy, db *store.Store, approvals *approval.Service, authorizer *authz.Authorizer,
	validator *components.Validator, crews library.CrewRecords, recorder audit.Recorder, googleClient func() *http.Client,
	log *slog.Logger) (*library.Service, error) {
	lc := cfg.Library
	if lc == nil {
		return nil, nil
	}
	reviewers := lc.ReviewerGroups
	if len(reviewers) == 0 {
		reviewers = pol.For(policy.LibraryPublish).ApproverGroups
	}
	if len(reviewers) == 0 && cfg.DefaultApproverGroup != "" {
		reviewers = []string{cfg.DefaultApproverGroup}
	}
	lib := &library.Service{Store: db, Approvals: approvals, Repository: lc.Repository, Audit: recorder,
		IsPlatform:     func(groups []string) bool { return authorizer.Has(groups, authz.PlatformEngineer) },
		Crews:          library.DirectoryCrews{Records: crews, PathTemplate: lc.GitOps.PathTemplate},
		PlatformGroups: cfg.Authorization.PlatformGroups, ReviewerGroups: reviewers,
		Rules:         library.ManifestRules{Components: validator.Components(), ForbiddenOrigins: []string{cfg.PublicURL}, Bot: bot.LibraryManifest},
		ForbiddenTool: bot.Forbidden,
		Log:           log}
	if lc.InMemory {
		log.Warn("library is in memory: versions are not pushed and installs open no merge requests")
		lib.Pusher, lib.GitOps = &library.MemoryPusher{}, &library.MemoryGitOps{}
		if lib.Repository == "" {
			lib.Repository = "memory.invalid/workbench-library"
		}
		return lib, nil
	}
	lib.Pusher = &library.Registry{Client: googleClient()}
	g := lc.GitOps.GitLab
	token, err := readSecret(g.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("library.gitops.gitlab.tokenFile: %w", err)
	}
	lib.GitOps = &library.GitLab{BaseURL: g.BaseURL, Project: g.Project, TargetBranch: g.TargetBranch, Token: token,
		Client: &http.Client{Timeout: 30 * time.Second}}
	return lib, nil
}

// newLessons builds the learning loop. Without a model gateway lessons are
// recalled by text search and consolidation only backfills. Without the
// Library (ADR 0012), which run sets as the submitter, promotion candidates
// are listed but not submitted.
func newLessons(cfg config.Lessons, db *store.Store, rec audit.Recorder, log *slog.Logger) (*lesson.Service, *lesson.Consolidator, error) {
	svc := &lesson.Service{Store: db, Audit: rec, PromoteAfter: cfg.PromoteAfter, Log: log}
	con := &lesson.Consolidator{Service: svc, Interval: cfg.ConsolidateInterval.D(), Similarity: cfg.Similarity}
	if g := cfg.Gateway; g != nil {
		gw := &lesson.Gateway{BaseURL: g.URL, EmbeddingModel: g.EmbeddingModel, ChatModel: g.ChatModel}
		if g.APIKeyFile != "" {
			key, err := readSecret(g.APIKeyFile)
			if err != nil {
				return nil, nil, fmt.Errorf("lessons.gateway.apiKeyFile: %w", err)
			}
			gw.APIKey = string(key)
		}
		if g.EmbeddingModel != "" {
			svc.Embedder = gw.Embedder()
		}
		if g.ChatModel != "" {
			con.Summarizer = gw.Summarizer()
		}
	}
	return svc, con, nil
}

// newImages builds the Designer's image tool (plan P0.14). Without an images
// section no agent can make images.
func newImages(cfg *config.Images, db *store.Store) (*images.Service, error) {
	if cfg == nil {
		return nil, nil
	}
	key, err := readSecret(cfg.APIKeyFile)
	if err != nil {
		return nil, fmt.Errorf("images.apiKeyFile: %w", err)
	}
	gw := &images.Gateway{BaseURL: cfg.Gateway, APIKey: string(key), Model: cfg.Model, HTTP: &http.Client{Timeout: 2 * time.Minute}}
	return &images.Service{Store: db, Maker: gw, Model: cfg.Model, PriceMicros: int64(math.Round(cfg.PriceUSD * 1e6)), Agents: cfg.Agents}, nil
}

func serveHooks(ctx context.Context, addr string, h http.Handler) error {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("hooks listener: %w", err)
	}
	return nil
}

// route is an extra handler on the internal hooks listener.
type route struct {
	pattern string
	handler http.Handler
}

// serveMessaging runs the channel webhook listener. It is the one Workbench
// listener the web app's public host proxies to (ADR 0015), and it serves
// nothing but channel endpoints.
func serveMessaging(ctx context.Context, addr string, h http.Handler) error {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("messaging listener: %w", err)
	}
	return nil
}

// servePreview runs the preview proxy's listener. Responses stream and
// WebSockets stay open, so only reading the request head is timed.
func servePreview(ctx context.Context, addr string, h http.Handler) error {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("preview listener: %w", err)
	}
	return nil
}

func loopback(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || host == "0.0.0.0" || host == "::" {
		return "127.0.0.1:" + port
	}
	return addr
}

func readSecret(path string) ([]byte, error) {
	s, err := kconfig.ReadSecret(path)
	if err != nil {
		return nil, err
	}
	return []byte(strings.TrimSpace(s)), nil
}

// smtpAuth uses SMTP_USERNAME and SMTP_PASSWORD from the environment, where
// a Kubernetes Secret puts them, or no authentication (an IP-allowlisted relay).
func smtpAuth(addr string) smtp.Auth {
	user, pass := os.Getenv("SMTP_USERNAME"), os.Getenv("SMTP_PASSWORD")
	if user == "" {
		return nil
	}
	host, _, _ := net.SplitHostPort(addr)
	return smtp.PlainAuth("", user, pass, host)
}

// links adapts the store to the authenticator. Sign-ins are recorded at most
// once every five minutes per person, so a busy client does not write on
// every request. Each recorded sign-in also calls signedIn, when set, in
// the background, so the request does not wait for it.
type links struct {
	store    *store.Store
	mu       sync.Mutex
	seen     map[string]time.Time
	signedIn func(context.Context, store.Person)
}

func (l *links) setSignedIn(f func(context.Context, store.Person)) {
	l.mu.Lock()
	l.signedIn = f
	l.mu.Unlock()
}

func (l *links) ResolveLink(ctx context.Context, issuer, subject string) (string, error) {
	return l.store.ResolveLink(ctx, issuer, subject)
}

func (l *links) PersonGroups(ctx context.Context, id string) (string, string, []string, error) {
	p, err := l.store.GetPerson(ctx, id)
	return p.Email, p.DisplayName, p.Groups, err
}

func (l *links) Seen(ctx context.Context, id, email, name string, groups []string) {
	l.mu.Lock()
	last, ok := l.seen[id]
	if ok && time.Since(last) < 5*time.Minute {
		l.mu.Unlock()
		return
	}
	l.seen[id] = time.Now()
	signedIn := l.signedIn
	l.mu.Unlock()
	p := store.Person{ID: id, Email: email, DisplayName: name, Groups: groups}
	if err := l.store.UpsertPerson(ctx, p); err != nil {
		slog.Default().WarnContext(ctx, "record sign-in", "error", err)
		return
	}
	if signedIn != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		go func() {
			defer cancel()
			signedIn(ctx, p)
		}()
	}
}
