// Package botlib is the bot library (P1.26): crews share bots through the
// Library (ADR 0012) without export and import. A crew publishes one of its
// bots as a versioned Library entry of kind bot, reviewed like any other
// entry; another crew then either uses it, so the bot follows each new
// version (unless pinned to one) while keeping the using crew's own
// autonomy, run cap and tool grants, or copies it in, as a crew-owned bot
// that no longer follows. Nothing a library bot does is ever wider than the
// using crew's ceiling and grants. Export and import stay for moving bots
// between Workbench installs.
package botlib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Errors, beside the bot, crew and library packages' own.
var (
	ErrInvalid    = errors.New("invalid")
	ErrPermission = errors.New("permission denied")
	// ErrNotAllowed: the bot or version is not in a state for it.
	ErrNotAllowed = errors.New("not allowed")
)

// Audit event types.
const (
	EventPublished = "bot.library_submitted"
	EventUsed      = "bot.library_used"
	EventCopied    = "bot.library_copied"
	EventFollowed  = "bot.library_followed"
	EventPinned    = "bot.library_pinned"
)

// Surface is what the bot library's own changes to a bot are recorded as.
const Surface = "library"

// Service is the bot library.
type Service struct {
	Store   *store.Store
	Bots    *bot.Service
	Library *library.Service
	Crews   *crew.Service
	Audit   audit.Recorder
	// IsPlatform reports whether directory groups make someone a platform
	// engineer.
	IsPlatform func(groups []string) bool
	Log        *slog.Logger
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) platform(c identity.Caller) bool {
	return s.IsPlatform != nil && s.IsPlatform(c.Groups)
}

// mayManage: the crew's maintainers and platform engineers manage a crew's
// bots from the library.
func (s *Service) mayManage(ctx context.Context, c identity.Caller, crewID string) error {
	if s.platform(c) {
		return nil
	}
	role, err := s.Crews.RoleOf(ctx, c.ID, c.Groups, crewID)
	if err != nil {
		return err
	}
	if role != crew.Maintainer {
		return fmt.Errorf("%w: only the crew's maintainers or a platform engineer can do that", ErrPermission)
	}
	return nil
}

func (s *Service) record(ctx context.Context, actor, surface, typ, summary string, detail map[string]any) {
	if s.Audit != nil {
		s.Audit.Record(ctx, store.AuditEvent{Type: typ, ActorID: actor, Surface: surface, Summary: summary, Detail: detail})
	}
}

// Publish submits a version of one of a crew's bots to the Library for
// review: the bot's definition without its lessons or its crew's namespace
// (bot.LibraryDefinition), as version semver of the Library entry of kind
// bot with the bot's name, made in the given scope if it is not there yet.
// Organisation scope shares it with every crew; crew scope keeps it in the
// bot's own crew. The version is published, and reaches the crews that use
// it, when someone else approves it.
func (s *Service) Publish(ctx context.Context, c identity.Caller, botID, semver string, scope library.Scope, description, note string) (store.LibraryVersion, store.Approval, error) {
	b, err := s.Store.GetBot(ctx, botID)
	if err != nil {
		return store.LibraryVersion{}, store.Approval{}, err
	}
	if err := s.mayManage(ctx, c, b.CrewID); err != nil {
		return store.LibraryVersion{}, store.Approval{}, err
	}
	if b.Status == store.BotRetired {
		return store.LibraryVersion{}, store.Approval{}, fmt.Errorf("%w: a retired bot is not published", ErrNotAllowed)
	}
	if u, err := s.Store.GetBotLibraryUse(ctx, b.ID); err == nil && u.Mode == store.BotLibraryUse {
		return store.LibraryVersion{}, store.Approval{}, fmt.Errorf("%w: this bot follows a library bot; copy it to publish your own", ErrNotAllowed)
	}
	scopeID := ""
	switch scope {
	case library.ScopeOrganisation:
	case library.ScopeCrew:
		scopeID = b.CrewID
	default:
		return store.LibraryVersion{}, store.Approval{}, fmt.Errorf("%w: publish a bot to its crew or to the organisation", ErrInvalid)
	}
	manifest, err := json.Marshal(bot.LibraryDefinition(b))
	if err != nil {
		return store.LibraryVersion{}, store.Approval{}, err
	}
	e, err := s.Store.FindLibraryEntry(ctx, string(library.KindBot), string(scope), scopeID, b.Name)
	if errors.Is(err, store.ErrNotFound) {
		e, err = s.Library.CreateEntry(ctx, c, library.EntryInput{Kind: library.KindBot, Name: b.Name,
			Description: strings.TrimSpace(firstNonEmpty(description, b.DisplayName, b.Name)), Scope: scope, ScopeID: scopeID})
	}
	if err != nil {
		return store.LibraryVersion{}, store.Approval{}, err
	}
	v, err := s.Library.CreateVersion(ctx, c, e.ID, library.VersionInput{Semver: strings.TrimSpace(semver), Manifest: manifest})
	if err != nil {
		return v, store.Approval{}, err
	}
	v, a, err := s.Library.SubmitForReview(ctx, c, v.ID, note)
	if err != nil {
		return v, a, err
	}
	s.record(ctx, c.ID, c.Surface, EventPublished, fmt.Sprintf("Submitted bot %s %s to the Library", b.Name, v.Semver),
		map[string]any{"bot": b.ID, "crew": b.CrewID, "entryId": e.ID, "versionId": v.ID, "scope": scope, "approvalId": a.ID})
	return v, a, nil
}

// UseInput makes a bot in a crew from a library bot.
type UseInput struct {
	CrewID  string
	EntryID string
	// VersionID, when set, is the version to take; with Copy false the bot
	// is pinned to it. Empty takes the latest published version, and a
	// used bot then follows new ones.
	VersionID string
	// Copy makes a crew-owned copy that no longer follows.
	Copy bool
}

// Used is what Use made.
type Used struct {
	Bot store.Bot
	Use store.BotLibraryUseRow
	// Dropped are the tools the crew may not use, and those above its
	// autonomy ceiling, left out of the bot.
	Dropped []string
}

// Use makes a draft bot in a crew from a published version of a library
// bot: a used one follows new versions (or keeps to the pinned one), a copy
// is the crew's own. Its autonomy is at most the crew's ceiling, and it is
// granted only the tools the crew may use; the rest are left out and
// listed. Only the crew's maintainers (or a platform engineer) do this, and
// the bot is a draft until one of them turns it on.
func (s *Service) Use(ctx context.Context, c identity.Caller, in UseInput) (Used, error) {
	if err := s.mayManage(ctx, c, in.CrewID); err != nil {
		return Used{}, err
	}
	e, err := s.Library.GetEntry(ctx, c, in.EntryID)
	if err != nil {
		return Used{}, err
	}
	if library.Kind(e.Kind) != library.KindBot {
		return Used{}, fmt.Errorf("%w: %s is a %s, not a bot", ErrInvalid, e.Name, e.Kind)
	}
	switch library.Scope(e.Scope) {
	case library.ScopeCrew:
		if e.ScopeID != in.CrewID {
			return Used{}, fmt.Errorf("%w: this bot belongs to another crew's library; it is shared once published to the organisation", ErrPermission)
		}
	case library.ScopePersonal:
		if e.ScopeID != c.ID {
			return Used{}, library.ErrNotFound
		}
	}
	v, err := pick(e, in.VersionID)
	if err != nil {
		return Used{}, err
	}
	d, err := definitionOf(v)
	if err != nil {
		return Used{}, err
	}
	d, dropped, err := s.fit(ctx, in.CrewID, d)
	if err != nil {
		return Used{}, err
	}
	b, err := s.Bots.Create(ctx, bot.Person{ID: c.ID, Surface: c.Surface, Platform: s.platform(c)}, in.CrewID, d)
	if err != nil {
		return Used{}, err
	}
	mode, pinned := store.BotLibraryUse, ""
	if in.Copy {
		mode = store.BotLibraryCopy
	} else if in.VersionID != "" {
		pinned = v.ID
	}
	u, err := s.Store.CreateBotLibraryUse(ctx, store.BotLibraryUseRow{BotID: b.ID, EntryID: e.ID, CrewID: in.CrewID, Mode: mode,
		VersionID: v.ID, PinnedVersionID: pinned, CreatedBy: c.ID})
	if err != nil {
		return Used{Bot: b, Dropped: dropped}, err
	}
	typ, verb := EventUsed, "Used"
	if in.Copy {
		typ, verb = EventCopied, "Copied"
	}
	s.record(ctx, c.ID, c.Surface, typ, fmt.Sprintf("%s library bot %s %s in a crew", verb, e.Name, v.Semver),
		map[string]any{"bot": b.ID, "crew": in.CrewID, "entryId": e.ID, "versionId": v.ID, "pinned": pinned != "", "dropped": dropped})
	return Used{Bot: b, Use: u, Dropped: dropped}, nil
}

// pick is the version asked for, which must be published (a pin may keep
// to a deprecated one), or the latest published.
func pick(e library.Entry, versionID string) (store.LibraryVersion, error) {
	if versionID == "" {
		if e.Latest == nil {
			return store.LibraryVersion{}, fmt.Errorf("%w: %s has no published version yet", ErrNotAllowed, e.Name)
		}
		return *e.Latest, nil
	}
	i := slices.IndexFunc(e.Versions, func(v store.LibraryVersion) bool { return v.ID == versionID })
	if i < 0 {
		return store.LibraryVersion{}, fmt.Errorf("%w: %s has no such version", ErrInvalid, e.Name)
	}
	v := e.Versions[i]
	if v.Status != store.LibraryPublished && v.Status != store.LibraryDeprecated {
		return store.LibraryVersion{}, fmt.Errorf("%w: version %s is %s; only published versions are used", ErrNotAllowed, v.Semver, v.Status)
	}
	return v, nil
}

func definitionOf(v store.LibraryVersion) (bot.Definition, error) {
	d, err := bot.ParseDefinition(v.Manifest)
	if err != nil {
		return d, fmt.Errorf("version %s: %w", v.Semver, err)
	}
	return d, nil
}

// fit narrows a definition to a crew: at most its autonomy ceiling, and
// only the tools it may use.
func (s *Service) fit(ctx context.Context, crewID string, d bot.Definition) (bot.Definition, []string, error) {
	ceiling, err := s.Crews.MaxAutonomy(ctx, crewID)
	if err != nil {
		return d, nil, err
	}
	d, dropped := d.AtMost(firstNonEmpty(ceiling, bot.CrewDefaultAutonomy))
	var grants []store.ToolGrant
	for _, g := range d.Spec.ToolGrants {
		kept := store.ToolGrant{Server: g.Server}
		for _, t := range g.Tools {
			ok, err := s.Crews.Allowed(ctx, crewID, g.Server, t)
			if err != nil {
				return d, nil, err
			}
			if ok {
				kept.Tools = append(kept.Tools, t)
			} else {
				dropped = append(dropped, g.Server+"/"+t)
			}
		}
		if len(kept.Tools) > 0 {
			grants = append(grants, kept)
		}
	}
	d.Spec.ToolGrants = grants
	return d, dropped, nil
}

// Followed is what following a version did to one bot.
type Followed struct {
	BotID string
	Err   error
}

// Follow brings every bot that uses a library bot, and is not pinned, to
// a newly published version. It is a library.Service Published hook; other
// kinds are ignored. Copies are never touched.
func (s *Service) Follow(ctx context.Context, e store.LibraryEntry, v store.LibraryVersion) {
	for _, f := range s.follow(ctx, e, v) {
		if f.Err != nil {
			s.log().WarnContext(ctx, "a bot did not follow its library bot's new version", "bot", f.BotID, "entry", e.ID, "version", v.Semver, "error", f.Err)
		}
	}
}

func (s *Service) follow(ctx context.Context, e store.LibraryEntry, v store.LibraryVersion) []Followed {
	if library.Kind(e.Kind) != library.KindBot || v.Status != store.LibraryPublished {
		return nil
	}
	uses, err := s.Store.BotLibraryFollowers(ctx, e.ID)
	if err != nil {
		return []Followed{{Err: err}}
	}
	var out []Followed
	for _, u := range uses {
		_, err := s.bring(ctx, identity.SystemPrincipal, Surface, u, v, "")
		out = append(out, Followed{BotID: u.BotID, Err: err})
	}
	return out
}

// bring changes a used bot to a version's definition, keeping what is the
// using crew's own: its autonomy, its run cap, its agent, its lessons, and
// its tool grants, less any tool the version no longer has (a new version
// never widens them; a person grants new tools). The change is audited as
// the library's.
func (s *Service) bring(ctx context.Context, actor, surface string, u store.BotLibraryUseRow, v store.LibraryVersion, pinned string) (store.Bot, error) {
	b, err := s.Store.GetBot(ctx, u.BotID)
	if err != nil {
		return b, err
	}
	if b.Status == store.BotRetired {
		return b, fmt.Errorf("%w: the bot is retired", ErrNotAllowed)
	}
	d, err := definitionOf(v)
	if err != nil {
		return b, err
	}
	has := map[string]bool{}
	for _, g := range d.Spec.ToolGrants {
		for _, t := range g.Tools {
			has[g.Server+"/"+t] = true
		}
	}
	var grants []store.ToolGrant
	for _, g := range b.ToolGrants {
		kept := store.ToolGrant{Server: g.Server}
		for _, t := range g.Tools {
			if has[g.Server+"/"+t] {
				kept.Tools = append(kept.Tools, t)
			}
		}
		if len(kept.Tools) > 0 {
			grants = append(grants, kept)
		}
	}
	var schedules []store.BotSchedule
	for _, sch := range d.Spec.Schedules {
		schedules = append(schedules, store.BotSchedule{Name: sch.Name, Cron: sch.Cron, TimeZone: sch.TimeZone, Prompt: sch.Prompt})
	}
	var milestones []store.BotMilestone
	for _, m := range d.Spec.Milestones {
		milestones = append(milestones, store.BotMilestone{ID: m.ID, Title: m.Title})
	}
	ch := bot.Change{Goal: &d.Spec.Goal, Model: &d.Spec.Model, ToolGrants: &grants, Schedules: &schedules, Triggers: ptr(slices.Clone(d.Spec.Triggers)),
		DisplayName: &d.Metadata.DisplayName, Milestones: &milestones, Handoff: &d.Spec.Handoff,
		Skills: ptr(slices.Clone(d.Spec.Skills))}
	if d.Spec.MemoryScope != "" {
		ch.MemoryScope = &d.Spec.MemoryScope
	}
	if h := d.Spec.Heartbeat; h != nil {
		ch.Heartbeat = &store.BotHeartbeat{Interval: h.Interval, Watcher: h.Watcher, Config: h.Config}
	} else if b.Heartbeat != nil {
		ch.ClearHeartbeat = true
	}
	b, err = s.Bots.Update(ctx, bot.Person{ID: actor, Surface: surface, Platform: true}, b.ID, 0, ch)
	if err != nil {
		return b, err
	}
	if _, err := s.Store.SetBotLibraryVersion(ctx, b.ID, v.ID, pinned); err != nil {
		return b, err
	}
	s.record(ctx, actor, surface, EventFollowed, fmt.Sprintf("Bot %s now has library version %s", b.Name, v.Semver),
		map[string]any{"bot": b.ID, "crew": b.CrewID, "entryId": u.EntryID, "from": u.VersionID, "versionId": v.ID, "pinned": pinned != ""})
	return b, nil
}

// Pin keeps a used bot to one version of its library bot, or, with an
// empty version, lets it follow new versions again and brings it to the
// latest. A copy has nothing to pin.
func (s *Service) Pin(ctx context.Context, c identity.Caller, botID, versionID string) (store.Bot, store.BotLibraryUseRow, error) {
	u, err := s.Store.GetBotLibraryUse(ctx, botID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Bot{}, u, fmt.Errorf("%w: this bot did not come from the library", ErrNotAllowed)
	}
	if err != nil {
		return store.Bot{}, u, err
	}
	if u.Mode != store.BotLibraryUse {
		return store.Bot{}, u, fmt.Errorf("%w: a copy is the crew's own and follows no versions", ErrNotAllowed)
	}
	if err := s.mayManage(ctx, c, u.CrewID); err != nil {
		return store.Bot{}, u, err
	}
	e, err := s.Library.GetEntry(ctx, c, u.EntryID)
	if err != nil {
		return store.Bot{}, u, err
	}
	v, err := pick(e, versionID)
	if err != nil {
		return store.Bot{}, u, err
	}
	b, err := s.bring(ctx, c.ID, c.Surface, u, v, versionID)
	if err != nil {
		return b, u, err
	}
	u, err = s.Store.GetBotLibraryUse(ctx, botID)
	if err != nil {
		return b, u, err
	}
	what := "follows new versions of"
	if versionID != "" {
		what = "is pinned to version " + v.Semver + " of"
	}
	s.record(ctx, c.ID, c.Surface, EventPinned, fmt.Sprintf("Bot %s %s library bot %s", b.Name, what, e.Name),
		map[string]any{"bot": b.ID, "crew": b.CrewID, "entryId": e.ID, "versionId": v.ID, "pinned": versionID != ""})
	return b, u, nil
}

// Origin is where a bot came from in the library.
type Origin struct {
	Use     store.BotLibraryUseRow
	Entry   store.LibraryEntry
	Version store.LibraryVersion
	// Latest is the entry's latest published version, if any.
	Latest *store.LibraryVersion
}

// OriginOf returns where a bot came from, or store.ErrNotFound for a bot
// that did not come from the library.
func (s *Service) OriginOf(ctx context.Context, c identity.Caller, botID string) (Origin, error) {
	u, err := s.Store.GetBotLibraryUse(ctx, botID)
	if err != nil {
		return Origin{}, err
	}
	e, err := s.Library.GetEntry(ctx, c, u.EntryID)
	if err != nil {
		return Origin{Use: u}, err
	}
	o := Origin{Use: u, Entry: e.LibraryEntry, Latest: e.Latest}
	if i := slices.IndexFunc(e.Versions, func(v store.LibraryVersion) bool { return v.ID == u.VersionID }); i >= 0 {
		o.Version = e.Versions[i]
	}
	return o, nil
}

// VersionChanges is a library bot's version with what changed since the
// version published before it.
type VersionChanges struct {
	Version store.LibraryVersion
	Changes []string
}

// Versions lists a library bot's published (and deprecated) versions, newest
// first, each with what changed from the one before.
func (s *Service) Versions(ctx context.Context, c identity.Caller, entryID string) ([]VersionChanges, error) {
	e, err := s.Library.GetEntry(ctx, c, entryID)
	if err != nil {
		return nil, err
	}
	if library.Kind(e.Kind) != library.KindBot {
		return nil, fmt.Errorf("%w: %s is a %s, not a bot", ErrInvalid, e.Name, e.Kind)
	}
	var shown []store.LibraryVersion
	for _, v := range e.Versions {
		if v.Status == store.LibraryPublished || v.Status == store.LibraryDeprecated {
			shown = append(shown, v)
		}
	}
	// Oldest first, to compare each with the one before.
	slices.SortStableFunc(shown, func(a, b store.LibraryVersion) int {
		return publishedAt(a).Compare(publishedAt(b))
	})
	out := make([]VersionChanges, 0, len(shown))
	var prev *bot.Definition
	for _, v := range shown {
		d, err := definitionOf(v)
		if err != nil {
			return nil, err
		}
		changes := []string{"First version"}
		if prev != nil {
			changes = Changes(*prev, d)
		}
		out = append(out, VersionChanges{Version: v, Changes: changes})
		prev = &d
	}
	slices.Reverse(out)
	return out, nil
}

// ptr returns a pointer to v.
func ptr[T any](v T) *T { return &v }

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
