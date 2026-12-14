package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/botlib"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// botLibWorld is the create world with the Library and the bot library.
func botLibWorld(t *testing.T) createWorld {
	t.Helper()
	w := newCreateWorld(t)
	w.srv.Library = &library.Service{Store: w.s, Approvals: w.srv.Approvals, Pusher: &library.MemoryPusher{}, GitOps: &library.MemoryGitOps{},
		Audit: w.rec, Repository: "registry.example.com/library", Crews: library.StaticCrews{}, PlatformGroups: []string{"platform"},
		ReviewerGroups: []string{"approvers"}, IsPlatform: func(g []string) bool { return w.srv.Authz.Has(g, "platform") },
		Rules: library.ManifestRules{Bot: bot.LibraryManifest}}
	w.srv.Approvals.Decided = append(w.srv.Approvals.Decided, w.srv.Library.ApprovalDecided)
	w.srv.BotLibrary = &botlib.Service{Store: w.s, Bots: w.srv.Bots, Library: w.srv.Library, Crews: w.crews, Audit: w.rec,
		IsPlatform: func(g []string) bool { return w.srv.Authz.Has(g, "platform") }}
	w.srv.Library.Published = append(w.srv.Library.Published, w.srv.BotLibrary.Follow)
	return w
}

// crewFor makes a crew maintained by carol with the given grants and
// autonomy ceiling.
func (w createWorld) crewFor(t *testing.T, slug, ceiling string, grants ...store.CrewToolGrant) store.Crew {
	t.Helper()
	ctx := context.Background()
	pa := crew.Actor{ID: "pat", Platform: true}
	c, _, err := w.crews.Create(ctx, pa, crew.NewCrew{Slug: slug, Name: slug, Grants: grants,
		Owners: []store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "carol"}}})
	if err != nil {
		t.Fatal(err)
	}
	if ceiling != "" {
		if _, err := w.crews.SetCeiling(ctx, pa, c.ID, crew.Ceiling{MaxAutonomy: ceiling}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// publish submits a bot version as bob and has pat (a platform reviewer)
// approve it.
func (w createWorld) publish(t *testing.T, botID, semver string) *wb.PublishBotResponse {
	t.Helper()
	ctx := context.Background()
	*w.as = bobM
	res, err := w.srv.PublishBot(ctx, &wb.PublishBotRequest{BotId: botID, Semver: semver, Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION,
		Description: "Writes release notes", Note: "please review"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != wb.LibraryVersionStatus_LIBRARY_VERSION_STATUS_IN_REVIEW || res.ApprovalId == "" {
		t.Fatalf("%+v", res)
	}
	*w.as = pat
	if _, err := w.srv.Decide(ctx, &wb.DecideRequest{ApprovalId: res.ApprovalId, Approved: true}); err != nil {
		t.Fatal(err)
	}
	return res
}

// The bot library (P1.26): a crew publishes a bot; another crew uses it and
// follows new versions with its own autonomy and grants, never wider than
// its ceiling; a copy stays as it was; a pinned bot keeps to its version
// until it is unpinned.
func TestBotLibrary(t *testing.T) {
	w := botLibWorld(t)
	ctx := context.Background()
	pa := crew.Actor{ID: "pat", Platform: true}
	all := []store.CrewToolGrant{{Server: "workbench-api", Tool: "*"}, {Server: "gitlab-mcp", Tool: "*"}, {Server: "build-mcp", Tool: "*"}}
	if _, err := w.crews.SetGrants(ctx, pa, w.apps.ID, all); err != nil {
		t.Fatal(err)
	}
	// Bob's crew's bot, made from the Implementer at draft, with a lesson.
	d, _ := bot.Template("implementer")
	d.Metadata.Name, d.Spec.Goal, d.Spec.Lessons = "release-notes", "Write release notes for each merge.", []string{"les_1"}
	src, err := w.srv.Bots.Create(ctx, bot.Person{ID: "bob"}, w.apps.ID, d)
	if err != nil {
		t.Fatal(err)
	}

	// Only the crew's maintainers publish.
	*w.as = aliceR
	if _, err := w.srv.PublishBot(ctx, &wb.PublishBotRequest{BotId: src.ID, Semver: "1.0.0", Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION}); code(err) != codes.PermissionDenied {
		t.Fatalf("a member published: %v", err)
	}
	v1 := w.publish(t, src.ID, "1.0.0")
	e, err := w.s.GetLibraryEntry(ctx, v1.EntryId)
	if err != nil || e.Kind != "bot" || e.Name != "release-notes" || e.Scope != "organisation" {
		t.Fatalf("%+v %v", e, err)
	}
	pv, _ := w.s.GetLibraryVersion(ctx, v1.VersionId)
	if pv.Status != store.LibraryPublished || strings.Contains(string(pv.Manifest), "les_1") || strings.Contains(string(pv.Manifest), "crew-apps/") {
		t.Fatalf("published manifest carries the crew's lessons or namespace: %s %s", pv.Status, pv.Manifest)
	}
	// A bot version is used, not installed.
	if _, err := w.srv.InstallLibraryVersion(ctx, &wb.InstallLibraryVersionRequest{VersionId: v1.VersionId, CrewId: w.apps.ID}); code(err) != codes.FailedPrecondition {
		t.Fatalf("installed a bot: %v", err)
	}

	// Carol's crews: web uses it, with a suggest ceiling and no GitLab
	// writes; docs copies it; ops uses it pinned to 1.0.0.
	read := []store.CrewToolGrant{{Server: "workbench-api", Tool: "*"}, {Server: "gitlab-mcp", Tool: "gitlab_get_file"}, {Server: "gitlab-mcp", Tool: "gitlab_get_project"},
		{Server: "gitlab-mcp", Tool: "gitlab_list_files"}, {Server: "gitlab-mcp", Tool: "gitlab_get_merge_request"}}
	web := w.crewFor(t, "web", store.AutonomySuggest, read...)
	docs := w.crewFor(t, "docs", "", all...)
	ops := w.crewFor(t, "ops", "", all...)
	carol := identity.Caller{ID: "carol", Groups: []string{"requesters"}}

	*w.as = aliceR
	if _, err := w.srv.UseLibraryBot(ctx, &wb.UseLibraryBotRequest{CrewId: web.ID, EntryId: e.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("someone who does not maintain the crew used a bot in it: %v", err)
	}
	*w.as = carol
	used, err := w.srv.UseLibraryBot(ctx, &wb.UseLibraryBotRequest{CrewId: web.ID, EntryId: e.ID})
	if err != nil {
		t.Fatal(err)
	}
	if used.Bot.Status != wb.BotStatus_BOT_STATUS_DRAFT || used.Bot.Owner.GetId() != "carol" || used.Origin.Mode != wb.BotLibraryMode_BOT_LIBRARY_MODE_USE ||
		used.Origin.Semver != "1.0.0" || used.Origin.Pinned || used.Origin.EntryName != "release-notes" {
		t.Fatalf("%+v", used)
	}
	webBot, _ := w.s.GetBot(ctx, used.Bot.Id)
	// A ceiling lower than the bot's autonomy clamps it, and tools the crew
	// may not use are left out.
	if webBot.Autonomy != store.AutonomySuggest || webBot.AgentRef != web.Namespace+"/implementer" || len(webBot.LessonRefs) != 0 {
		t.Fatalf("%+v", webBot)
	}
	for _, g := range webBot.ToolGrants {
		for _, tool := range g.Tools {
			if ok, _ := w.crews.Allowed(ctx, web.ID, g.Server, tool); !ok {
				t.Errorf("web's bot holds %s/%s, which web may not use", g.Server, tool)
			}
		}
	}
	if !slices.Contains(used.Dropped, "gitlab-mcp/gitlab_commit_files") {
		t.Fatalf("dropped %v", used.Dropped)
	}
	webGrants := webBot.ToolGrants

	cp, err := w.srv.UseLibraryBot(ctx, &wb.UseLibraryBotRequest{CrewId: docs.ID, EntryId: e.ID, Copy: true})
	if err != nil || cp.Origin.Mode != wb.BotLibraryMode_BOT_LIBRARY_MODE_COPY {
		t.Fatalf("%+v %v", cp, err)
	}
	if b, _ := w.s.GetBot(ctx, cp.Bot.Id); b.Autonomy != store.AutonomyDraft {
		t.Fatalf("a draft ceiling keeps draft: %s", b.Autonomy)
	}
	pinned, err := w.srv.UseLibraryBot(ctx, &wb.UseLibraryBotRequest{CrewId: ops.ID, EntryId: e.ID, VersionId: v1.VersionId})
	if err != nil || !pinned.Origin.Pinned {
		t.Fatalf("%+v %v", pinned, err)
	}
	if _, err := w.srv.PinLibraryBot(ctx, &wb.PinLibraryBotRequest{BotId: cp.Bot.Id}); code(err) != codes.FailedPrecondition {
		t.Fatalf("pinned a copy: %v", err)
	}
	// A bot that follows a library bot is not published as its own.
	if _, err := w.srv.PublishBot(ctx, &wb.PublishBotRequest{BotId: used.Bot.Id, Semver: "1.0.0", Scope: wb.LibraryScope_LIBRARY_SCOPE_ORGANISATION}); code(err) != codes.FailedPrecondition {
		t.Fatalf("published a used bot: %v", err)
	}

	// A new version reaches the bot that uses it, and not the copy or the
	// pinned one. Web keeps its own autonomy and grants: the version adds a
	// tool, which web does not get without a person granting it.
	*w.as = bobM
	newGoal := "Write release notes and a changelog entry for each merge."
	var tools []store.ToolGrant
	for _, g := range src.ToolGrants {
		if g.Server == "gitlab-mcp" {
			g.Tools = append(slices.Clone(g.Tools), "gitlab_get_issue")
		}
		tools = append(tools, g)
	}
	if _, err := w.srv.Bots.Update(ctx, bot.Person{ID: "bob"}, src.ID, 0, bot.Change{Goal: &newGoal, ToolGrants: &tools}); err != nil {
		t.Fatal(err)
	}
	v2 := w.publish(t, src.ID, "1.1.0")
	webBot, _ = w.s.GetBot(ctx, used.Bot.Id)
	if webBot.Goal != newGoal || webBot.Autonomy != store.AutonomySuggest || !slices.EqualFunc(webBot.ToolGrants, webGrants, func(a, b store.ToolGrant) bool {
		return a.Server == b.Server && slices.Equal(a.Tools, b.Tools)
	}) {
		t.Fatalf("web after 1.1.0: %q %s %v (had %v)", webBot.Goal, webBot.Autonomy, webBot.ToolGrants, webGrants)
	}
	if u, _ := w.s.GetBotLibraryUse(ctx, used.Bot.Id); u.VersionID != v2.VersionId {
		t.Fatalf("web has %s", u.VersionID)
	}
	if b, _ := w.s.GetBot(ctx, cp.Bot.Id); b.Goal != d.Spec.Goal {
		t.Fatalf("the copy followed: %q", b.Goal)
	}
	if b, _ := w.s.GetBot(ctx, pinned.Bot.Id); b.Goal != d.Spec.Goal {
		t.Fatalf("the pinned bot followed: %q", b.Goal)
	}

	// Versions show what changed.
	*w.as = carol
	vs, err := w.srv.ListLibraryBotVersions(ctx, &wb.ListLibraryBotVersionsRequest{EntryId: e.ID})
	if err != nil || len(vs.Versions) != 2 || vs.Versions[0].Semver != "1.1.0" ||
		!slices.Contains(vs.Versions[0].Changes, "Goal changed") || !slices.Contains(vs.Versions[0].Changes, "Tools added: gitlab-mcp/gitlab_get_issue") ||
		!slices.Equal(vs.Versions[1].Changes, []string{"First version"}) {
		t.Fatalf("%+v %v", vs, err)
	}

	// Pin web to 1.0.0, then let it follow again.
	pin, err := w.srv.PinLibraryBot(ctx, &wb.PinLibraryBotRequest{BotId: used.Bot.Id, VersionId: v1.VersionId})
	if err != nil || !pin.Origin.Pinned || pin.Origin.Semver != "1.0.0" || pin.Origin.LatestSemver != "1.1.0" {
		t.Fatalf("%+v %v", pin, err)
	}
	if b, _ := w.s.GetBot(ctx, used.Bot.Id); b.Goal != d.Spec.Goal || b.Autonomy != store.AutonomySuggest {
		t.Fatalf("pinned to 1.0.0: %q %s", b.Goal, b.Autonomy)
	}
	unpin, err := w.srv.PinLibraryBot(ctx, &wb.PinLibraryBotRequest{BotId: used.Bot.Id})
	if err != nil || unpin.Origin.Pinned || unpin.Origin.Semver != "1.1.0" {
		t.Fatalf("%+v %v", unpin, err)
	}
	if b, _ := w.s.GetBot(ctx, used.Bot.Id); b.Goal != newGoal {
		t.Fatalf("unpinned: %q", b.Goal)
	}

	// Where a bot came from; bob's own bot came from nowhere.
	o, err := w.srv.GetBotLibraryOrigin(ctx, &wb.GetBotLibraryOriginRequest{BotId: pinned.Bot.Id})
	if err != nil || o.Origin == nil || !o.Origin.Pinned || o.Origin.Semver != "1.0.0" {
		t.Fatalf("%+v %v", o, err)
	}
	if o, err := w.srv.GetBotLibraryOrigin(ctx, &wb.GetBotLibraryOriginRequest{BotId: src.ID}); err != nil || o.Origin != nil {
		t.Fatalf("%+v %v", o, err)
	}
	for _, typ := range []string{botlib.EventPublished, botlib.EventUsed, botlib.EventCopied, botlib.EventFollowed, botlib.EventPinned} {
		if !slices.Contains(w.rec.Types(), typ) {
			t.Errorf("not audited: %s", typ)
		}
	}
}

// A library bot's manifest is checked as a bot: a namespaced agent,
// lessons or a secret-looking heartbeat setting is refused.
func TestBotLibraryManifest(t *testing.T) {
	d, _ := bot.Template("docs-writer")
	ok := bot.LibraryDefinition(store.Bot{Name: "docs-writer", Goal: d.Spec.Goal, AgentRef: "crew-x/docs-writer", LessonRefs: []string{"les_1"},
		ToolGrants: d.Spec.ToolGrants})
	if ok.Spec.Agent != "docs-writer" || len(ok.Spec.Lessons) != 0 {
		t.Fatalf("%+v", ok.Spec)
	}
	for _, bad := range []string{
		`{"apiVersion":"workbench.dev/v1","kind":"Bot","metadata":{"name":"docs-writer"},"spec":{"memoryScope":"bot","goal":"g","agent":"crew-x/docs-writer"}}`,
		`{"apiVersion":"workbench.dev/v1","kind":"Bot","metadata":{"name":"docs-writer"},"spec":{"memoryScope":"bot","goal":"g","agent":"docs-writer","lessons":["les_1"]}}`,
		`{"apiVersion":"workbench.dev/v1","kind":"Bot","metadata":{"name":"docs-writer"},"spec":{"memoryScope":"bot","goal":"","agent":"docs-writer"}}`,
		`{"apiVersion":"workbench.dev/v1","kind":"Bot","metadata":{"name":"docs-writer"},"spec":{"memoryScope":"bot","goal":"g","agent":"docs-writer","toolGrants":[{"server":"gitlab-mcp","tools":["gitlab_merge_merge_request"]}]}}`,
	} {
		if _, err := bot.LibraryManifest([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := bot.LibraryManifest([]byte(`{"apiVersion":"workbench.dev/v1","kind":"Bot","metadata":{"name":"docs-writer"},"spec":{"memoryScope":"bot","goal":"g","agent":"docs-writer"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := library.ValidateManifest(library.KindBot, "docs-writer", []byte(`{}`), nil, library.ManifestRules{}); err == nil {
		t.Fatal("a server without bot rules took a bot version")
	}
}
