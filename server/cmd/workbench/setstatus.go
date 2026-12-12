package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// botStatusChange is what --set-bot-status asks of one bot.
type botStatusChange struct {
	BotID  string
	To     string
	Reason string
}

// parseBotStatus reads a --set-bot-status spec:
//
//	<bot id>:<paused|active>[:<reason>]
//
// Retiring is left to people: it is not offered here.
func parseBotStatus(spec string) (botStatusChange, error) {
	parts := strings.SplitN(strings.TrimSpace(spec), ":", 3)
	c := botStatusChange{}
	if len(parts) >= 2 {
		c.BotID, c.To = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	}
	if len(parts) == 3 {
		c.Reason = strings.TrimSpace(parts[2])
	}
	if c.BotID == "" || (c.To != store.BotPaused && c.To != store.BotActive) {
		return botStatusChange{}, fmt.Errorf("--set-bot-status: %q is not <bot id>:<paused|active>[:<reason>]", spec)
	}
	if c.Reason == "" {
		c.Reason = deployReason
	}
	return c, nil
}

// setBotStatus pauses or resumes one bot through the bot service as the
// server runs it (--set-bot-status): the same lifecycle checks as the API,
// its schedules and Agent re-applied, audited as workbench-deploy.
// Operators run it in the server's pod.
func setBotStatus(ctx context.Context, kagentPath, wbPath, spec string, out io.Writer) error {
	c, err := parseBotStatus(spec)
	if err != nil {
		return err
	}
	_, bots, done, err := deployBots(ctx, kagentPath, wbPath, out)
	if err != nil {
		return err
	}
	defer done()
	before, err := bots.Get(ctx, c.BotID)
	if err != nil {
		return fmt.Errorf("bot %s: %w", c.BotID, err)
	}
	if before.Status == c.To {
		fmt.Fprintf(out, "bot %s (%s): already %s; nothing changed\n", before.Name, before.ID, c.To)
		return nil
	}
	p := bot.Person{ID: deployActor, Surface: deploySurface, Platform: true}
	after, err := bots.SetStatus(ctx, p, c.BotID, c.To, c.Reason)
	if err != nil {
		return fmt.Errorf("bot %s (%s): %w", before.Name, c.BotID, err)
	}
	fmt.Fprintf(out, "bot %s (%s)\n  status: %s -> %s\n  reason: %s\n", after.Name, after.ID, before.Status, after.Status, c.Reason)
	if after.AgentError != "" {
		return fmt.Errorf("bot %s: the status is saved, but its Agent was not applied: %s", after.Name, after.AgentError)
	}
	return nil
}
