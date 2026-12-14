package store

import (
	"context"
	"slices"
	"strings"
)

// Surfaces of an audit event (P5.12): where an act came from. A person's
// act shows where they were: the web app, a phone, Teams, their own MCP
// client or wb. A bot's or Workbench's own act shows what set it off: a
// webhook, a schedule or a handoff, or nothing outside Workbench at all.
const (
	SurfaceWeb      = "web"
	SurfaceMobile   = "mobile"
	SurfaceTeams    = "teams"
	SurfaceMCP      = "mcp"
	SurfaceCLI      = "wb"
	SurfaceWebhook  = "webhook"
	SurfaceSchedule = "schedule"
	SurfaceHandoff  = "handoff"
	SurfaceSystem   = "system"
)

// Surfaces lists every surface an event can show, people's first.
var Surfaces = []string{SurfaceWeb, SurfaceMobile, SurfaceTeams, SurfaceMCP, SurfaceCLI, SurfaceWebhook, SurfaceSchedule, SurfaceHandoff, SurfaceSystem}

// internalSurfaces are the labels events carried before P5.12 that name a
// part of Workbench rather than where an act came from.
var internalSurfaces = []string{"", "agent", "mcp", "system", "workbench", "approval", "bot"}

// SystemActor is Workbench acting on its own (identity.SystemPrincipal).
const systemActor = "workbench-system"

// personActor reports whether an audit actor is a person, not a bot, an
// agent or Workbench itself.
func personActor(id string) bool {
	if id == "" || id == systemActor {
		return false
	}
	for _, p := range []string{"bot:", "agent:", "system:", "runtime:"} {
		if strings.HasPrefix(id, p) {
			return false
		}
	}
	return true
}

func triggerSurface(trigger string) string {
	switch trigger {
	case RunSchedule, RunHeartbeat:
		return SurfaceSchedule
	case RunWorkItem, "webhook":
		return SurfaceWebhook
	}
	return ""
}

// CanonicalSurface maps an event onto one of Surfaces. runTrigger answers
// what started the bot run behind the event's session ("" when there is
// none); it is asked only when nothing on the event itself decides.
//
// auditSurfaceSQL is the same mapping for rows already written, which can
// never be rewritten (ADR 0013); TestSurfaceMappingsAgree holds the two
// together. Mapping a mapped event changes nothing.
func CanonicalSurface(e AuditEvent, runTrigger func() string) string {
	raw := strings.ToLower(strings.TrimSpace(e.Surface))
	trigger, _ := e.Detail["trigger"].(string)
	switch {
	case slices.Contains([]string{SurfaceWeb, SurfaceMobile, SurfaceCLI, SurfaceWebhook, SurfaceSchedule, SurfaceHandoff}, raw):
		return raw
	case raw == "cli":
		return SurfaceCLI
	case raw == "ios" || raw == "android":
		return SurfaceMobile
	case strings.Contains(e.Type, "handoff") || strings.Contains(e.Type, "handed_off"):
		return SurfaceHandoff
	case strings.HasPrefix(e.Type, "schedule.") || triggerSurface(trigger) == SurfaceSchedule:
		return SurfaceSchedule
	case triggerSurface(trigger) == SurfaceWebhook:
		return SurfaceWebhook
	case personActor(e.ActorID):
		// A person's act. An agent acting for them in their conversation
		// was labelled "agent"; the conversation is theirs, on the web
		// unless something says otherwise.
		switch raw {
		case SurfaceTeams, SurfaceMCP:
			return raw
		case "/mcp":
			return SurfaceMCP
		}
		return SurfaceWeb
	case strings.HasPrefix(e.Type, "work_item.") || !slices.Contains(internalSurfaces, raw):
		// Work that came in, labelled by its source (gitlab, jira, ...).
		return SurfaceWebhook
	}
	if e.SessionID != "" && runTrigger != nil {
		if t := runTrigger(); t != "" {
			if s := triggerSurface(t); s != "" {
				return s
			}
			// A person started the run, or approved what it waited for.
			return SurfaceWeb
		}
	}
	if strings.HasPrefix(e.ActorID, "runtime:") || strings.HasPrefix(e.ActorID, "agent:") {
		// An agent in a person's conversation.
		return SurfaceWeb
	}
	return SurfaceSystem
}

// auditSurfaceSQL is CanonicalSurface over audit_event e.
const auditSurfaceSQL = `(CASE
	WHEN lower(btrim(e.surface)) IN ('web', 'mobile', 'wb', 'webhook', 'schedule', 'handoff') THEN lower(btrim(e.surface))
	WHEN lower(btrim(e.surface)) = 'cli' THEN 'wb'
	WHEN lower(btrim(e.surface)) IN ('ios', 'android') THEN 'mobile'
	WHEN e.type LIKE '%handoff%' OR e.type LIKE '%handed\_off%' THEN 'handoff'
	WHEN e.type LIKE 'schedule.%' OR e.detail->>'trigger' IN ('schedule', 'heartbeat') THEN 'schedule'
	WHEN e.detail->>'trigger' IN ('work_item', 'webhook') THEN 'webhook'
	WHEN e.actor_id <> '' AND e.actor_id <> 'workbench-system' AND e.actor_id NOT LIKE 'bot:%' AND e.actor_id NOT LIKE 'agent:%'
	     AND e.actor_id NOT LIKE 'system:%' AND e.actor_id NOT LIKE 'runtime:%' THEN
		CASE lower(btrim(e.surface)) WHEN 'teams' THEN 'teams' WHEN 'mcp' THEN 'mcp' WHEN '/mcp' THEN 'mcp' ELSE 'web' END
	WHEN e.type LIKE 'work\_item.%' OR lower(btrim(e.surface)) NOT IN ('', 'agent', 'mcp', 'system', 'workbench', 'approval', 'bot') THEN 'webhook'
	ELSE COALESCE(
		(SELECT CASE WHEN r.trigger IN ('schedule', 'heartbeat') THEN 'schedule' WHEN r.trigger IN ('work_item', 'webhook') THEN 'webhook' ELSE 'web' END
		   FROM bot_run r WHERE e.session_id <> '' AND r.session_id = e.session_id ORDER BY r.started_at DESC LIMIT 1),
		CASE WHEN e.actor_id LIKE 'runtime:%' OR e.actor_id LIKE 'agent:%' THEN 'web' ELSE 'system' END)
END)`

// surfaceFor maps an event about to be written.
func (s *Store) surfaceFor(ctx context.Context, e AuditEvent) string {
	return CanonicalSurface(e, func() string {
		var trigger string
		_ = s.pool.QueryRow(ctx, `SELECT trigger FROM bot_run WHERE session_id = $1 ORDER BY started_at DESC LIMIT 1`, e.SessionID).Scan(&trigger)
		return trigger
	})
}

// UnknownSurface returns the first of in that is not one of Surfaces, or "".
func UnknownSurface(in []string) string {
	for _, s := range in {
		if !slices.Contains(Surfaces, s) {
			return s
		}
	}
	return ""
}
