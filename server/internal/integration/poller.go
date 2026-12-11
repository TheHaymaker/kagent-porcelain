package integration

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Pollers looks for missed Jira events for every enabled Jira integration
// with a credential: the same backstop as ADR 0009's, per integration, with
// JQL "project = KEY". What it finds is published like a webhook delivery,
// on the integration's current generation, so the consumer checks and
// routes it the same way. It is a controller-runtime Runnable.
type Pollers struct {
	Service   *Service
	Publisher ingest.Publisher
	// Interval between rounds; default 5 minutes.
	Interval time.Duration
	Log      *slog.Logger

	pollers map[string]*ingest.JiraPoller
}

// Start polls until ctx ends.
func (p *Pollers) Start(ctx context.Context) error {
	t := time.NewTicker(p.interval())
	defer t.Stop()
	for {
		p.Round(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection keeps one set of pollers across replicas.
func (*Pollers) NeedLeaderElection() bool { return true }

func (p *Pollers) interval() time.Duration {
	if p.Interval <= 0 {
		return 5 * time.Minute
	}
	return p.Interval
}

func (p *Pollers) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// Round polls every Jira integration once. Each keeps its own window, so a
// new or re-enabled integration starts from one interval back.
func (p *Pollers) Round(ctx context.Context) {
	s := p.Service
	if p.pollers == nil {
		p.pollers = map[string]*ingest.JiraPoller{}
	}
	var list []store.Integration
	for off := 0; ; off += 200 {
		page, err := s.Store.ListIntegrations(ctx, store.IntegrationFilter{Kind: KindJira, Polled: true}, store.Page{Size: 200, Offset: off})
		if err != nil {
			p.log().WarnContext(ctx, "list Jira integrations to poll", "error", err)
			return
		}
		list = append(list, page...)
		if len(page) < 200 {
			break
		}
	}
	seen := map[string]bool{}
	for _, i := range list {
		seen[i.ID] = true
		c, ok, err := s.credential(i)
		if err != nil || !ok {
			continue
		}
		jp := p.pollers[i.ID]
		if jp == nil {
			jp = &ingest.JiraPoller{Publisher: p.Publisher, Interval: p.interval(), Log: p.Log}
			p.pollers[i.ID] = jp
		}
		jp.JQL, jp.IntegrationID, jp.IntegrationGeneration = ProjectJQL(i.Target), i.ID, i.Generation
		jp.Search = s.jira(i, c)
		err = s.Guard.CheckURL(i.BaseURL)
		if err == nil {
			err = jp.Poll(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			p.log().WarnContext(ctx, "jira poll for an integration", "integration", i.ID, "error", err)
			if i.Status != store.IntegrationNeedsAttention {
				if _, err := s.Store.SetIntegrationStatus(ctx, i.ID, store.IntegrationNeedsAttention, pollFailed+err.Error()); err != nil {
					p.log().WarnContext(ctx, "record a poll failure", "integration", i.ID, "error", err)
				}
			}
		case i.Status == store.IntegrationNeedsAttention && strings.HasPrefix(i.StatusDetail, pollFailed):
			if _, err := s.Store.SetIntegrationStatus(ctx, i.ID, settled(i), ""); err != nil {
				p.log().WarnContext(ctx, "clear a poll failure", "integration", i.ID, "error", err)
			}
		}
	}
	for id := range p.pollers {
		if !seen[id] {
			delete(p.pollers, id)
		}
	}
}
