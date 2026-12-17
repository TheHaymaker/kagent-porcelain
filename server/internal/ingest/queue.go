package ingest

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Publisher puts work on the queue. Receivers answer the source only after
// Publish returns, so a failure makes the source retry.
type Publisher interface {
	Publish(ctx context.Context, w WorkItem) error
}

// Handler processes one item from the queue. An error means "deliver it
// again later"; nil acknowledges it.
type Handler func(ctx context.Context, w WorkItem) error

// Subscriber delivers queued work to a handler until ctx ends.
type Subscriber interface {
	Subscribe(ctx context.Context, h Handler) error
}

// Memory is an in-process queue for development and tests. It loses its
// contents on restart, so production uses Pub/Sub.
type Memory struct {
	// Retry is the delay before an item whose handler failed is delivered
	// again; 0 means one second.
	Retry time.Duration
	// MaxDeliveries drops an item after this many failed deliveries; 0
	// means 20.
	MaxDeliveries int
	Log           *slog.Logger

	once sync.Once
	ch   chan delivery
}

type delivery struct {
	item WorkItem
	n    int
}

// NewMemory returns an empty in-memory queue.
func NewMemory() *Memory { return &Memory{} }

func (m *Memory) init() { m.once.Do(func() { m.ch = make(chan delivery, 1024) }) }

// Publish implements Publisher.
func (m *Memory) Publish(ctx context.Context, w WorkItem) error {
	m.init()
	select {
	case m.ch <- delivery{item: w}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		return errors.New("ingest: in-memory queue is full")
	}
}

// Subscribe implements Subscriber.
func (m *Memory) Subscribe(ctx context.Context, h Handler) error {
	m.init()
	retry, limit := m.Retry, m.MaxDeliveries
	if retry == 0 {
		retry = time.Second
	}
	if limit == 0 {
		limit = 20
	}
	log := m.Log
	if log == nil {
		log = slog.Default()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case d := <-m.ch:
			if err := h(ctx, d.item); err != nil {
				d.n++
				if d.n >= limit {
					log.ErrorContext(ctx, "work item dropped after repeated failures", "dedupe", d.item.DedupeKey, "error", err)
					continue
				}
				log.WarnContext(ctx, "work item will be retried", "dedupe", d.item.DedupeKey, "error", err)
				time.AfterFunc(retry, func() {
					select {
					case m.ch <- d:
					default:
						log.ErrorContext(ctx, "work item dropped: queue full", "dedupe", d.item.DedupeKey)
					}
				})
			}
		}
	}
}
