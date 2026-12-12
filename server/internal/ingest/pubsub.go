package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// PubSubConfig names the topic receivers publish to and the subscription
// the consumer pulls from. The subscription's retry policy and dead-letter
// topic are set where it is created (deploy/gcp), not here.
type PubSubConfig struct {
	Project      string `json:"project"`
	Topic        string `json:"topic"`
	Subscription string `json:"subscription"`
	// Endpoint defaults to https://pubsub.googleapis.com.
	Endpoint string `json:"endpoint,omitempty"`
}

// PubSub is a small Pub/Sub client over the REST API: publish, pull,
// acknowledge, and a delayed redelivery for failures. Its HTTP client must
// add Google credentials.
type PubSub struct {
	Config PubSubConfig
	Client *http.Client
	// NackDelay is how long a failed message waits before Pub/Sub delivers
	// it again: long enough for a paused node pool to start. Default 30s.
	NackDelay time.Duration
	// Idle is the wait after an empty pull. Default one second.
	Idle time.Duration
	Log  *slog.Logger
}

func (p *PubSub) url(path string) string {
	ep := p.Config.Endpoint
	if ep == "" {
		ep = "https://pubsub.googleapis.com"
	}
	return strings.TrimRight(ep, "/") + "/v1/projects/" + p.Config.Project + "/" + path
}

func (p *PubSub) call(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(path), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := p.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("pubsub %s: %s: %s", path, resp.Status, truncate(string(b), 300))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

type pubsubMessage struct {
	Data        []byte            `json:"data"`
	Attributes  map[string]string `json:"attributes,omitempty"`
	MessageID   string            `json:"messageId,omitempty"`
	OrderingKey string            `json:"orderingKey,omitempty"`
}

// Publish implements Publisher.
func (p *PubSub) Publish(ctx context.Context, w WorkItem) error {
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	in := map[string]any{"messages": []pubsubMessage{{Data: data, Attributes: map[string]string{"source": w.Source, "dedupeKey": w.DedupeKey}}}}
	return p.call(ctx, "topics/"+p.Config.Topic+":publish", in, nil)
}

// Subscribe implements Subscriber: it pulls until ctx ends, acknowledges
// what the handler accepts and delays what it refuses.
func (p *PubSub) Subscribe(ctx context.Context, h Handler) error {
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	idle, nack := p.Idle, p.NackDelay
	if idle == 0 {
		idle = time.Second
	}
	if nack == 0 {
		nack = 30 * time.Second
	}
	sub := "subscriptions/" + p.Config.Subscription
	for ctx.Err() == nil {
		var out struct {
			ReceivedMessages []struct {
				AckID   string        `json:"ackId"`
				Message pubsubMessage `json:"message"`
			} `json:"receivedMessages"`
		}
		if err := p.call(ctx, sub+":pull", map[string]any{"maxMessages": 10}, &out); err != nil {
			if ctx.Err() != nil {
				break
			}
			log.WarnContext(ctx, "pubsub pull", "error", err)
			sleep(ctx, 5*time.Second)
			continue
		}
		if len(out.ReceivedMessages) == 0 {
			sleep(ctx, idle)
			continue
		}
		var ack, retry []string
		for _, m := range out.ReceivedMessages {
			var w WorkItem
			if err := json.Unmarshal(m.Message.Data, &w); err != nil || w.DedupeKey == "" {
				// A message we cannot read never will be: acknowledge it so
				// it does not block the subscription, and say so loudly.
				log.ErrorContext(ctx, "unreadable work item message dropped", "message", m.Message.MessageID, "error", err)
				ack = append(ack, m.AckID)
				continue
			}
			if err := h(ctx, w); err != nil {
				log.WarnContext(ctx, "work item will be redelivered", "dedupe", w.DedupeKey, "error", err)
				retry = append(retry, m.AckID)
				continue
			}
			ack = append(ack, m.AckID)
		}
		// Settle what was handled even if ctx ended meanwhile: an unsent
		// acknowledgement means a needless redelivery.
		settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if len(ack) > 0 {
			if err := p.call(settle, sub+":acknowledge", map[string]any{"ackIds": ack}, nil); err != nil {
				log.WarnContext(ctx, "pubsub acknowledge", "error", err)
			}
		}
		if len(retry) > 0 {
			if err := p.call(settle, sub+":modifyAckDeadline", map[string]any{"ackIds": retry, "ackDeadlineSeconds": int(nack / time.Second)}, nil); err != nil {
				log.WarnContext(ctx, "pubsub delay redelivery", "error", err)
			}
		}
		cancel()
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return ctx.Err()
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
