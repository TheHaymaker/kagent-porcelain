package ingest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// JiraSearcher runs a JQL search, one page at a time. The real one is
// JiraREST; tests use a fake.
type JiraSearcher interface {
	SearchIssues(ctx context.Context, jql, pageToken string) (issues []JiraIssue, next string, err error)
}

// JiraREST searches Jira Cloud through REST API v3 (/search/jql) with basic
// authentication: an account's email address and API token.
type JiraREST struct {
	BaseURL string
	Email   string
	Token   func() (string, error)
	Client  *http.Client
}

const jiraFields = "summary,description,labels,components,project,reporter,updated,status,issuetype"

// SearchIssues implements JiraSearcher.
func (j JiraREST) SearchIssues(ctx context.Context, jql, pageToken string) ([]JiraIssue, string, error) {
	q := url.Values{"jql": {jql}, "fields": {jiraFields}, "maxResults": {"100"}}
	if pageToken != "" {
		q.Set("nextPageToken", pageToken)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(j.BaseURL, "/")+"/rest/api/3/search/jql?"+q.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	tok, err := j.Token()
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(j.Email+":"+tok)))
	req.Header.Set("Accept", "application/json")
	c := j.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("jira search: %s: %s", resp.Status, truncate(string(b), 300))
	}
	var out struct {
		Issues        []JiraIssue `json:"issues"`
		NextPageToken string      `json:"nextPageToken"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, "", err
	}
	return out.Issues, out.NextPageToken, nil
}

// JiraPoller is the backstop for missed Jira webhooks: every Interval it
// searches for issues matching JQL updated since its last poll, and
// publishes them as if a webhook had arrived. The dedupe key (issue and
// update time) makes the overlap with webhooks harmless.
type JiraPoller struct {
	Search    JiraSearcher
	JQL       string
	Publisher Publisher
	// IntegrationID and IntegrationGeneration, when set, mark what the poll
	// publishes as an integration's (ADR 0017).
	IntegrationID         string
	IntegrationGeneration int
	// Interval between polls; default 5 minutes.
	Interval time.Duration
	// Overlap widens each window, for clock skew and Jira's indexing lag;
	// default 2 minutes. The first poll after a start looks back Interval
	// plus Overlap.
	Overlap time.Duration
	Log     *slog.Logger

	now  func() time.Time
	last time.Time
}

// Start polls until ctx ends. It is a controller-runtime Runnable.
func (p *JiraPoller) Start(ctx context.Context) error {
	t := time.NewTicker(p.interval())
	defer t.Stop()
	for {
		if err := p.Poll(ctx); err != nil && ctx.Err() == nil {
			p.log().WarnContext(ctx, "jira poll", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// NeedLeaderElection keeps one poller across replicas.
func (*JiraPoller) NeedLeaderElection() bool { return true }

func (p *JiraPoller) interval() time.Duration {
	if p.Interval <= 0 {
		return 5 * time.Minute
	}
	return p.Interval
}

func (p *JiraPoller) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

// Poll runs one search and publishes what it finds. The window is written
// as a relative JQL date ("updated >= -12m"), which Jira evaluates in its
// own clock and time zone, so ours never has to agree with the account's.
func (p *JiraPoller) Poll(ctx context.Context) error {
	now := time.Now
	if p.now != nil {
		now = p.now
	}
	start := now()
	overlap := p.Overlap
	if overlap <= 0 {
		overlap = 2 * time.Minute
	}
	since := p.last
	if since.IsZero() {
		since = start.Add(-p.interval())
	}
	minutes := int(math.Ceil(start.Sub(since.Add(-overlap)).Minutes()))
	jql := fmt.Sprintf("(%s) AND updated >= -%dm ORDER BY updated ASC", p.JQL, minutes)
	token, n := "", 0
	for page := 0; page < 50; page++ {
		issues, next, err := p.Search.SearchIssues(ctx, jql, token)
		if err != nil {
			return err
		}
		for _, is := range issues {
			if is.Key == "" || is.Fields.Updated == "" {
				continue
			}
			w := is.workItem("polled", start)
			w.IntegrationID, w.IntegrationGeneration = p.IntegrationID, p.IntegrationGeneration
			w.Raw, _ = json.Marshal(is)
			if err := p.Publisher.Publish(ctx, w); err != nil {
				return err
			}
			n++
		}
		if next == "" {
			break
		}
		token = next
	}
	p.last = start
	p.log().DebugContext(ctx, "jira poll", "issues", n, "window", minutes)
	return nil
}
