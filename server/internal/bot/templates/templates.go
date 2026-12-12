// Package templates holds the bot templates a new bot starts from: copies
// of the seeds in agents/bots/seeds, built into the server.
//
// They are copies because the server image is built from server/ alone, so
// go:embed cannot reach agents/. The bot package's tests fail when a copy
// differs from its seed, or a seed has no copy, so they cannot drift. The
// ticket triager is left out: it is retiring, and Triage replaces it.
package templates

import "embed"

// FS holds one <name>.bot.yaml per template.
//
//go:embed *.bot.yaml
var FS embed.FS

// Retiring lists seeds that are not offered as templates.
var Retiring = []string{"ticket-triager"}
