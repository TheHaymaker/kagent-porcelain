package bot

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// GrantsAdded is what AddToolGrants did: the bot before and after, the
// tools it newly granted, and whether it turned handoff on. Nothing added
// and handoff not turned on means nothing changed.
type GrantsAdded struct {
	Before store.Bot
	After  store.Bot
	// Added are the tools newly granted, per server, in the order given.
	Added []store.ToolGrant
	// HandoffOn is true when this call turned handoff on.
	HandoffOn bool
}

// Changed reports whether AddToolGrants changed the bot.
func (g GrantsAdded) Changed() bool { return len(g.Added) > 0 || g.HandoffOn }

// AddToolGrants adds tools to a bot's grants and, with setHandoff, turns
// its handoff on, as one change: one version and one audit event. Each
// entry of adds names a server and the tools to add to the bot's grant for
// it, creating the grant at the end if the bot has none. Nothing else is
// removed or reordered, and handoff is never turned off.
//
// It goes through the same path as Update, so the change is validated
// (tool names, forbidden and autonomy-gated tools, the crew's tools),
// versioned, audited with ev's attribution, and the bot's Agent is
// re-applied. ev.Summary, if set, is a note on why, appended after what
// changed (e.g. "at the platform's request").
//
// When every tool is already granted and handoff is already on (or not
// asked for) it changes nothing: Changed is false and After is Before. A
// retired bot is refused, as Update refuses it. There is no permission
// check: the caller is trusted (an operator in the server's pod).
func (s *Service) AddToolGrants(ctx context.Context, botID string, adds []store.ToolGrant, setHandoff bool, ev store.AuditEvent) (GrantsAdded, error) {
	var want []store.ToolGrant
	for _, a := range adds {
		server := strings.TrimSpace(a.Server)
		if server == "" {
			return GrantsAdded{}, fmt.Errorf("%w: which MCP server?", ErrInvalid)
		}
		i := slices.IndexFunc(want, func(g store.ToolGrant) bool { return g.Server == server })
		if i < 0 {
			want = append(want, store.ToolGrant{Server: server})
			i = len(want) - 1
		}
		for _, t := range a.Tools {
			if t = strings.TrimSpace(t); t != "" && !slices.Contains(want[i].Tools, t) {
				want[i].Tools = append(want[i].Tools, t)
			}
		}
		if len(want[i].Tools) == 0 {
			return GrantsAdded{}, fmt.Errorf("%w: name the tools to grant on %s", ErrInvalid, server)
		}
	}
	if len(want) == 0 && !setHandoff {
		return GrantsAdded{}, fmt.Errorf("%w: nothing to change", ErrInvalid)
	}
	b, err := s.Store.GetBot(ctx, botID)
	if err != nil {
		return GrantsAdded{}, fmt.Errorf("bot %s: %w", botID, err)
	}
	out := GrantsAdded{Before: b, After: b}
	if b.Status == store.BotRetired {
		return out, fmt.Errorf("%w: bot %s is retired", ErrConflict, b.Name)
	}
	grants := make([]store.ToolGrant, len(b.ToolGrants))
	for i, g := range b.ToolGrants {
		grants[i] = store.ToolGrant{Server: g.Server, Tools: slices.Clone(g.Tools)}
	}
	var named []string
	for _, w := range want {
		i := slices.IndexFunc(grants, func(g store.ToolGrant) bool { return g.Server == w.Server })
		if i < 0 {
			grants = append(grants, store.ToolGrant{Server: w.Server})
			i = len(grants) - 1
		}
		added := store.ToolGrant{Server: w.Server}
		for _, t := range w.Tools {
			if !slices.Contains(grants[i].Tools, t) {
				grants[i].Tools = append(grants[i].Tools, t)
				added.Tools = append(added.Tools, t)
				named = append(named, w.Server+"/"+t)
			}
		}
		if len(added.Tools) > 0 {
			out.Added = append(out.Added, added)
		}
	}
	var c Change
	var notes []string
	if len(out.Added) > 0 {
		c.ToolGrants = &grants
		notes = append(notes, "added "+strings.Join(named, ", "))
	}
	if setHandoff && !b.Handoff {
		on := true
		c.Handoff = &on
		out.HandoffOn = true
		notes = append(notes, "turned handoff on")
	}
	if !out.Changed() {
		return out, nil
	}
	note := strings.Join(notes, "; ")
	if r := strings.TrimSpace(ev.Summary); r != "" {
		note += " " + r
	}
	ev.Summary = note
	if ev.Type == "" {
		ev.Type = AuditUpdated
	}
	after, err := s.applyChange(ctx, b, c, ev)
	if err != nil {
		return GrantsAdded{Before: b, After: b}, err
	}
	out.After = after
	return out, nil
}
