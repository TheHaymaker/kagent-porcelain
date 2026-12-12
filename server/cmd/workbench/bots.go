package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/bot/heartbeat"
	"github.com/thehaymaker/kagent-porcelain/server/internal/config"
	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// botCrew tells crews which crew's bot runs a session, so the crew's
// policy ceiling applies to it. A session that is no bot's has none.
func botCrew(bots *bot.Service) func(ctx context.Context, sessionID string) (string, error) {
	return func(ctx context.Context, sessionID string) (string, error) {
		b, err := bots.ForSession(ctx, sessionID)
		if errors.Is(err, bot.ErrPermission) || errors.Is(err, bot.ErrNotFound) {
			return "", nil
		}
		return b.CrewID, err
	}
}

// triageFinished leaves for a person the item of a Triage run that ended
// without handing it on (ADR 0020 section 8).
func triageFinished(c *ingest.Consumer, log *slog.Logger) func(context.Context, store.Bot, store.BotRun, string) {
	return func(ctx context.Context, b store.Bot, r store.BotRun, outcome string) {
		if !b.Handoff || r.Trigger != store.RunWorkItem {
			return
		}
		ab := ingest.ActingBot{ID: b.ID, Name: b.Name, DisplayName: b.DisplayName, CrewID: b.CrewID, OwnerID: b.OwnerID, Handoff: b.Handoff}
		if err := c.RunFinished(ctx, ab, r.SessionID, outcome); err != nil {
			log.WarnContext(ctx, "leave an unhanded item for a person", "bot", b.ID, "session", r.SessionID, "error", err)
		}
	}
}

// botRunnables gives the bot service its kagent connection and returns the
// leader-elected workers that run bots: the heartbeat scheduler and the run
// tracker. With no bots configuration nothing runs, and bots can only be
// defined.
func botRunnables(_ context.Context, cfg *config.BotsConfig, bots *bot.Service, kagentAddr string, minter kagent.Minter,
	kc kagent.Client, runFinished func(context.Context, store.Bot, store.BotRun, string), log *slog.Logger) ([]manager.Runnable, func(), error) {
	if cfg == nil || !cfg.Run {
		return nil, func() {}, nil
	}
	k, err := bot.DialKagent(kagentAddr, minter)
	if err != nil {
		return nil, nil, err
	}
	bots.Sessions, bots.Schedules = k, k
	client := &http.Client{Timeout: 20 * time.Second}
	watchers := heartbeat.Factory{HTTP: client}
	if g := cfg.GitLab; g != nil {
		token, err := readSecret(g.TokenFile)
		if err != nil {
			_ = k.Close()
			return nil, nil, fmt.Errorf("bots.gitlab.tokenFile: %w", err)
		}
		watchers.GitLab = heartbeat.GitLabClient{BaseURL: g.BaseURL, Token: string(token), HTTP: client}
	}
	if j := cfg.Jira; j != nil {
		token, err := readSecret(j.TokenFile)
		if err != nil {
			_ = k.Close()
			return nil, nil, fmt.Errorf("bots.jira.tokenFile: %w", err)
		}
		watchers.Jira = heartbeat.JiraClient{BaseURL: j.BaseURL, Email: j.Email, Token: string(token), HTTP: client}
	}
	return []manager.Runnable{
		&heartbeat.Scheduler{Targets: bots, Watchers: watchers, Starter: bots, Tick: cfg.HeartbeatTick.D(), Log: log},
		bot.Tracker{Service: bots, Kagent: kc, Interval: cfg.TrackInterval.D(), RunFinished: runFinished},
	}, func() { _ = k.Close() }, nil
}
