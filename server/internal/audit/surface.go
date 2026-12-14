package audit

import "github.com/thehaymaker/kagent-porcelain/server/internal/store"

// Surfaces (P5.12). Every event is recorded with one of these, and events
// recorded before them are mapped onto them when read: see
// store.CanonicalSurface for the rules.
//
// A person's act shows where they were; a bot's or Workbench's own act
// shows what set it off.
const (
	SurfaceWeb      = store.SurfaceWeb      // a person, in the web app
	SurfaceMobile   = store.SurfaceMobile   // a person, in the phone app
	SurfaceTeams    = store.SurfaceTeams    // a person, in Teams
	SurfaceMCP      = store.SurfaceMCP      // a person's own MCP client, on /mcp
	SurfaceCLI      = store.SurfaceCLI      // a person, with wb
	SurfaceWebhook  = store.SurfaceWebhook  // work that came in from a connected system
	SurfaceSchedule = store.SurfaceSchedule // a schedule or heartbeat
	SurfaceHandoff  = store.SurfaceHandoff  // one bot handing work to another
	SurfaceSystem   = store.SurfaceSystem   // Workbench's own housekeeping
)

// Surfaces lists every surface, people's first.
func Surfaces() []string { return append([]string(nil), store.Surfaces...) }
