// Package pack holds the bot pack (agents/bots: the bots' AgentTemplates,
// Agents, prompts and the kustomization that makes the prompts ConfigMap),
// built into the server so it can apply a bot's kagent Agent itself
// (P1.29) in the shape deploy/gcp/up.sh bots applies it.
//
// They are copies because the server image is built from server/ alone, so
// go:embed cannot reach agents/. The bot package's tests fail when a copy
// differs from the pack, or a pack file has no copy, so they cannot drift.
package pack

import "embed"

// FS holds agenttemplates.yaml, agents.yaml, kustomization.yaml and
// prompts/*.md, as in agents/bots.
//
//go:embed agenttemplates.yaml agents.yaml kustomization.yaml prompts/*.md
var FS embed.FS
