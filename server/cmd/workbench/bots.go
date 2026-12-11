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
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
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

// botRunnables gives the bot service its kagent connection and returns the
// leader-elected workers that run bots: the heartbeat scheduler and the run
// tracker. With no bots configuration nothing runs, and bots can only be
// defined.
func botRunnables(_ context.Context, cfg *config.BotsConfig, bots *bot.Service, kagentAddr string, minter kagent.Minter,
	kc kagent.Client, log *slog.Logger) ([]manager.Runnable, func(), error) {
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
		bot.Tracker{Service: bots, Kagent: kc, Interval: cfg.TrackInterval.D()},
	}, func() { _ = k.Close() }, nil
}
