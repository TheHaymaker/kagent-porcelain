package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	kconfig "github.com/kagent-dev/kagent/go/core/pkg/config"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/config"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Who --add-bot-tools changes bots as, in the audit trail.
const (
	deployActor   = "workbench-deploy"
	deploySurface = "deploy"
	deployReason  = "at the platform's request"
)

// handoffEntry is the spec entry that turns a bot's handoff on.
const handoffEntry = "+handoff"

// botToolsChange is what --add-bot-tools changes on one bot.
type botToolsChange struct {
	BotID   string
	Adds    []store.ToolGrant
	Handoff bool
}

// parseBotTools reads an --add-bot-tools spec:
//
//	<bot id>:<server>:<tool>[,<tool>...][;<bot id>:<server>:<tool>...]
//
// An entry <bot id>:+handoff turns the bot's handoff on. Entries are
// grouped per bot, in the order bots first appear, so each bot changes
// once.
func parseBotTools(spec string) ([]botToolsChange, error) {
	var out []botToolsChange
	for _, entry := range strings.Split(spec, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		botID, rest, ok := strings.Cut(entry, ":")
		botID, rest = strings.TrimSpace(botID), strings.TrimSpace(rest)
		if !ok || botID == "" || rest == "" {
			return nil, fmt.Errorf("--add-bot-tools: %q is not <bot id>:<server>:<tool>[,<tool>...] or <bot id>:%s", entry, handoffEntry)
		}
		i := slices.IndexFunc(out, func(c botToolsChange) bool { return c.BotID == botID })
		if i < 0 {
			out = append(out, botToolsChange{BotID: botID})
			i = len(out) - 1
		}
		if rest == handoffEntry {
			out[i].Handoff = true
			continue
		}
		server, list, ok := strings.Cut(rest, ":")
		server = strings.TrimSpace(server)
		var tools []string
		for _, t := range strings.Split(list, ",") {
			if t = strings.TrimSpace(t); t != "" {
				tools = append(tools, t)
			}
		}
		if !ok || server == "" || len(tools) == 0 || strings.Contains(list, ":") {
			return nil, fmt.Errorf("--add-bot-tools: %q is not <bot id>:<server>:<tool>[,<tool>...] or <bot id>:%s", entry, handoffEntry)
		}
		out[i].Adds = append(out[i].Adds, store.ToolGrant{Server: server, Tools: tools})
	}
	if len(out) == 0 {
		return nil, errors.New("--add-bot-tools: name at least one bot")
	}
	return out, nil
}

// addBotTools grants bots more tools, and turns handoff on, through the bot
// service as the server runs it (--add-bot-tools): validated against the
// bot's definition rules and its crew's tools, versioned, audited as
// workbench-deploy, and each bot's Agent re-applied. Operators run it in
// the server's pod. It stops at the first bot it cannot change; bots
// before it keep their change.
func addBotTools(ctx context.Context, kagentPath, wbPath, spec string, out io.Writer) error {
	changes, err := parseBotTools(spec)
	if err != nil {
		return err
	}
	db, bots, done, err := deployBots(ctx, kagentPath, wbPath, out)
	if err != nil {
		return err
	}
	defer done()
	for _, c := range changes {
		r, err := applyBotTools(ctx, bots, c)
		if err != nil {
			return err
		}
		printBotTools(ctx, out, db, r)
		if r.After.AgentError != "" {
			return fmt.Errorf("bot %s: the change is saved, but its Agent was not applied: %s", r.After.Name, r.After.AgentError)
		}
	}
	return nil
}

// deployBots builds the bot service as the server runs it, for the
// one-shot operator flags (--add-bot-tools, --set-bot-status): the store,
// the audit recorder, the crew tool checks and the Agents setup. done
// closes the database.
func deployBots(ctx context.Context, kagentPath, wbPath string, out io.Writer) (*store.Store, *bot.Service, func(), error) {
	db, _, bots, done, err := deployServices(ctx, kagentPath, wbPath, out)
	return db, bots, done, err
}

// deployServices is deployBots with the crew service too.
func deployServices(ctx context.Context, kagentPath, wbPath string, out io.Writer) (*store.Store, *crew.Service, *bot.Service, func(), error) {
	kcfg := &configv1.ControllerConfig{}
	if err := kconfig.Load(kagentPath, kcfg); err != nil {
		return nil, nil, nil, nil, err
	}
	kconfig.DefaultController(kcfg)
	kconfig.ResolveControllerPaths(kcfg, kagentPath)
	cfg, err := config.Load(wbPath)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	log := slog.Default()
	pool, err := openDB(ctx, kcfg)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	db := store.New(pool)
	provisioner, _, err := crewProvisioner(cfg.Crews, googleClients(ctx, log))
	if err != nil {
		pool.Close()
		return nil, nil, nil, nil, err
	}
	// No kagent sessions: these flags change bot records and start none.
	crews, bots := newCrewsAndBots(cfg, db, audit.StoreRecorder{Store: db, Log: log}, nil, provisioner, log)
	if bots.Agents == nil {
		fmt.Fprintln(out, "note: bot Agents are not applied by this server (crews.kubernetes or crews.botAgents is off); the records change only")
	}
	return db, crews, bots, pool.Close, nil
}

// applyBotTools makes one bot's change, attributed to the deploy.
func applyBotTools(ctx context.Context, bots *bot.Service, c botToolsChange) (bot.GrantsAdded, error) {
	b, err := bots.Get(ctx, c.BotID)
	if err != nil {
		return bot.GrantsAdded{}, fmt.Errorf("bot %s: %w", c.BotID, err)
	}
	ev := store.AuditEvent{ActorID: deployActor, Surface: deploySurface, OnBehalfOfID: b.OwnerID, Summary: deployReason}
	r, err := bots.AddToolGrants(ctx, c.BotID, c.Adds, c.Handoff, ev)
	if err != nil {
		return r, fmt.Errorf("bot %s (%s): %w", b.Name, c.BotID, err)
	}
	return r, nil
}

func printBotTools(ctx context.Context, out io.Writer, db *store.Store, r bot.GrantsAdded) {
	b := r.After
	crewName := b.CrewID
	if c, err := db.GetCrew(ctx, b.CrewID); err == nil && c.Name != "" {
		crewName = fmt.Sprintf("%s (%s)", c.Name, b.CrewID)
	}
	fmt.Fprintf(out, "bot %s (%s)\n  crew:    %s\n", b.Name, b.ID, crewName)
	if r.Changed() {
		fmt.Fprintf(out, "  version: %d -> %d\n", r.Before.Version, b.Version)
	} else {
		fmt.Fprintf(out, "  version: %d -> %d (unchanged: everything named was already in place)\n", r.Before.Version, b.Version)
	}
	for _, a := range r.Added {
		fmt.Fprintf(out, "  added:   %s: %s\n", a.Server, strings.Join(a.Tools, ", "))
	}
	if r.HandoffOn {
		fmt.Fprintln(out, "  handoff: turned on")
	} else {
		fmt.Fprintf(out, "  handoff: %t\n", b.Handoff)
	}
	fmt.Fprintln(out, "  grants:")
	for _, g := range b.ToolGrants {
		fmt.Fprintf(out, "    %s: %s\n", g.Server, strings.Join(g.Tools, ", "))
	}
}
