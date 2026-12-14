package ingest

import (
	"context"
	"fmt"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// DefaultMaxSessions is how many bot sessions may work on one integration's
// items at a time when starts are queued: bulk starts and imported issues
// (ADR 0021 decision 11).
const DefaultMaxSessions = 5

func (c *Consumer) maxSessions() int {
	if c.MaxSessions > 0 {
		return c.MaxSessions
	}
	return DefaultMaxSessions
}

func (c *Consumer) kicks() chan struct{} {
	c.kickOnce.Do(func() { c.kick = make(chan struct{}, 1) })
	return c.kick
}

// Kick asks the dispatcher to look at the start queue now rather than at its
// next tick. It never blocks; on a replica that is not the leader nobody
// listens, and the leader's tick picks the work up.
func (c *Consumer) Kick() {
	select {
	case c.kicks() <- struct{}{}:
	default:
	}
}

// enqueue makes a routed item wait for a start slot.
func (c *Consumer) enqueue(ctx context.Context, rec store.WorkItem, by string) (store.WorkItem, error) {
	rec, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkRouted, CrewID: rec.CrewID, Bot: rec.Bot,
		DirectedBy: by, Queue: true})
	if err != nil {
		return rec, err
	}
	c.record(ctx, store.AuditEvent{Type: ItemQueued, ActorID: identity.SystemPrincipal, Surface: rec.Source,
		Summary: fmt.Sprintf("%s %s waits for a free slot", rec.Source, rec.ExternalID), Detail: c.detail(rec, nil)})
	c.Kick()
	return rec, nil
}

// Dispatch starts queued items while their integration has a free slot: at
// most MaxSessions bot sessions work on one integration's items at a time,
// and a session holds its slot until its bot run finishes (the bots
// tracker records that). It returns how many items it started. Calls are
// serialised, so two passes never hand out the same slot.
func (c *Consumer) Dispatch(ctx context.Context) (int, error) {
	c.dispatchMu.Lock()
	defer c.dispatchMu.Unlock()
	integrations, err := c.Store.QueuedStartIntegrations(ctx)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, ig := range integrations {
		for {
			active, err := c.Store.ActiveIntegrationSessions(ctx, ig)
			if err != nil {
				return started, err
			}
			free := c.maxSessions() - active
			if free <= 0 {
				break
			}
			batch, err := c.Store.ClaimQueuedStarts(ctx, ig, free)
			if err != nil {
				return started, err
			}
			if len(batch) == 0 {
				break
			}
			retryLater := false
			for _, rec := range batch {
				if retryLater {
					// Back in the queue for the next pass.
					if _, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: rec.Status, CrewID: rec.CrewID,
						Bot: rec.Bot, Queue: true, LastError: rec.LastError}); err != nil {
						return started, err
					}
					continue
				}
				got, err := c.start(ctx, rec, RuleManual, false)
				switch {
				case err != nil && got.Status == store.WorkRouted:
					// Not final (the pool may be waking): it waits again, and
					// this integration waits for the next pass.
					c.log().WarnContext(ctx, "queued start will be retried", "item", rec.ID, "bot", rec.Bot, "error", err)
					if _, err := c.Store.DirectWorkItem(ctx, rec.ID, store.WorkItemDirection{Status: store.WorkRouted, CrewID: got.CrewID,
						Bot: got.Bot, Queue: true, LastError: got.LastError}); err != nil {
						return started, err
					}
					retryLater = true
				case err != nil:
					return started, err
				case got.SessionID != "":
					started++
				}
				// A start that failed for good is on the item (failed,
				// last_error); it holds no slot.
			}
			if retryLater {
				break
			}
		}
	}
	return started, nil
}

// Dispatcher runs Dispatch on a tick and whenever Kick is called.
type Dispatcher struct {
	Consumer *Consumer
	// Interval between passes; default 15 seconds. A slot frees when the
	// bots tracker finishes a run, which it checks every minute.
	Interval time.Duration
}

// Start implements controller-runtime's Runnable.
func (d Dispatcher) Start(ctx context.Context) error {
	iv := d.Interval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	tick := time.NewTicker(iv)
	defer tick.Stop()
	kick := d.Consumer.kicks()
	for {
		if _, err := d.Consumer.Dispatch(ctx); err != nil && ctx.Err() == nil {
			d.Consumer.log().ErrorContext(ctx, "dispatch queued starts", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-kick:
		}
	}
}

// NeedLeaderElection keeps one dispatcher across replicas, so slots are
// counted in one place.
func (Dispatcher) NeedLeaderElection() bool { return true }
