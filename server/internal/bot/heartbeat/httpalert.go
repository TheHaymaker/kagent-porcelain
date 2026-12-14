package heartbeat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// AlertWatcher polls an alert endpoint (a Cloud Monitoring or Grafana status
// URL, or any health endpoint) and reports when its status changes. Without
// Field the status is the HTTP outcome ("ok" for 2xx, else "http 503");
// with Field it is that dotted path in the JSON body ("state",
// "incident.state"). An unreachable endpoint is a status too.
type AlertWatcher struct {
	HTTP  HTTPDoer
	URL   string
	Field string
}

type alertState struct {
	Status string `json:"status"`
}

// Check implements Watcher.
func (w AlertWatcher) Check(ctx context.Context, state json.RawMessage) (bool, json.RawMessage, string, error) {
	status, err := w.status(ctx)
	if err != nil {
		return false, state, "", err
	}
	now := alertState{Status: status}
	prev, had := decode[alertState](state)
	if !had || prev == now {
		return false, encode(now), "", nil
	}
	return true, encode(now), fmt.Sprintf("Alert endpoint %s changed from %q to %q.", w.URL, prev.Status, now.Status), nil
}

func (w AlertWatcher) status(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := w.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "unreachable", nil
	}
	defer resp.Body.Close()
	if w.Field == "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode/100 == 2 {
			return "ok", nil
		}
		return fmt.Sprintf("http %d", resp.StatusCode), nil
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Sprintf("http %d", resp.StatusCode), nil
	}
	var body any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "unreadable", nil
	}
	v := body
	for _, part := range strings.Split(w.Field, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return "missing", nil
		}
		v = m[part]
	}
	if v == nil {
		return "missing", nil
	}
	return fmt.Sprint(v), nil
}
