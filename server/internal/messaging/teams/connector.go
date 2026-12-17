package teams

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2/clientcredentials"
)

// Connector posts activities through the Bot Connector service.
type Connector interface {
	// Send adds an activity to a conversation and returns its id.
	Send(ctx context.Context, serviceURL, conversationID string, activity json.RawMessage) (string, error)
	// Update replaces an activity posted earlier.
	Update(ctx context.Context, serviceURL, conversationID, activityID string, activity json.RawMessage) error
}

// DefaultServiceHosts are the hosts the Bot Connector serves Teams from. A
// reply never goes anywhere else, so a stored or forged service URL cannot
// make the bot hand its token to another host.
var DefaultServiceHosts = []string{"smba.trafficmanager.net", ".botframework.com", ".teams.microsoft.com"}

// RESTConnector is the Bot Connector REST API. Client must add the bot's
// access token (see TokenClient).
type RESTConnector struct {
	Client *http.Client
	// ServiceHosts are allowed service URL hosts; an entry starting with a
	// dot allows subdomains. Empty means DefaultServiceHosts.
	ServiceHosts []string
}

// TokenClient returns an HTTP client that authenticates as the bot with the
// OAuth 2.0 client-credentials grant. tenant is the bot's home tenant for a
// single-tenant app, or "botframework.com" for a multi-tenant one.
func TokenClient(ctx context.Context, appID, secret, tenant string) *http.Client {
	if tenant == "" {
		tenant = "botframework.com"
	}
	cfg := clientcredentials.Config{ClientID: appID, ClientSecret: secret,
		TokenURL: "https://login.microsoftonline.com/" + url.PathEscape(tenant) + "/oauth2/v2.0/token",
		Scopes:   []string{"https://api.botframework.com/.default"}}
	c := cfg.Client(ctx)
	c.Timeout = 30 * time.Second
	return c
}

func (r *RESTConnector) endpoint(serviceURL, conversationID, activityID string) (string, error) {
	u, err := url.Parse(serviceURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("bot connector: service URL must be https")
	}
	hosts := r.ServiceHosts
	if len(hosts) == 0 {
		hosts = DefaultServiceHosts
	}
	host := strings.ToLower(u.Hostname())
	allowed := false
	for _, h := range hosts {
		if h == host || (strings.HasPrefix(h, ".") && strings.HasSuffix(host, h)) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("bot connector: service host %q is not allowed", host)
	}
	p := strings.TrimRight(u.String(), "/") + "/v3/conversations/" + url.PathEscape(conversationID) + "/activities"
	if activityID != "" {
		p += "/" + url.PathEscape(activityID)
	}
	return p, nil
}

func (r *RESTConnector) do(ctx context.Context, method, endpoint string, body json.RawMessage) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("bot connector: %s", resp.Status)
	}
	return out, nil
}

// Send implements Connector.
func (r *RESTConnector) Send(ctx context.Context, serviceURL, conversationID string, activity json.RawMessage) (string, error) {
	ep, err := r.endpoint(serviceURL, conversationID, "")
	if err != nil {
		return "", err
	}
	out, err := r.do(ctx, http.MethodPost, ep, activity)
	if err != nil {
		return "", err
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(out, &res)
	return res.ID, nil
}

// Update implements Connector.
func (r *RESTConnector) Update(ctx context.Context, serviceURL, conversationID, activityID string, activity json.RawMessage) error {
	ep, err := r.endpoint(serviceURL, conversationID, activityID)
	if err != nil {
		return err
	}
	_, err = r.do(ctx, http.MethodPut, ep, activity)
	return err
}

// FakeConnector records activities, for tests.
type FakeConnector struct {
	mu   sync.Mutex
	Sent []SentActivity
}

// SentActivity is one recorded call.
type SentActivity struct {
	ServiceURL     string
	ConversationID string
	ActivityID     string
	Activity       json.RawMessage
	Update         bool
}

// Send implements Connector.
func (f *FakeConnector) Send(_ context.Context, serviceURL, conversationID string, activity json.RawMessage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("activity-%d", len(f.Sent)+1)
	f.Sent = append(f.Sent, SentActivity{ServiceURL: serviceURL, ConversationID: conversationID, ActivityID: id, Activity: activity})
	return id, nil
}

// Update implements Connector.
func (f *FakeConnector) Update(_ context.Context, serviceURL, conversationID, activityID string, activity json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Sent = append(f.Sent, SentActivity{ServiceURL: serviceURL, ConversationID: conversationID, ActivityID: activityID, Activity: activity, Update: true})
	return nil
}

// Activities returns what was recorded.
func (f *FakeConnector) Activities() []SentActivity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SentActivity(nil), f.Sent...)
}
