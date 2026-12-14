package heartbeat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Issue is one issue in a JQL result.
type Issue struct {
	Key     string
	Summary string
	Updated string
}

// Jira is the part of Jira's API the watcher reads.
type Jira interface {
	Search(ctx context.Context, jql string, max int) ([]Issue, error)
}

// JQLWatcher reports when a JQL query's result set changes: an issue
// enters, leaves, or is updated.
type JQLWatcher struct {
	Jira Jira
	JQL  string
}

type jqlState struct {
	Issues map[string]string `json:"issues"` // key -> updated
}

// maxIssues bounds a watched result set. A query broader than this is a
// query to narrow, not a heartbeat.
const maxIssues = 200

// Check implements Watcher.
func (w JQLWatcher) Check(ctx context.Context, state json.RawMessage) (bool, json.RawMessage, string, error) {
	issues, err := w.Jira.Search(ctx, w.JQL, maxIssues)
	if err != nil {
		return false, state, "", err
	}
	now := jqlState{Issues: map[string]string{}}
	titles := map[string]string{}
	for _, i := range issues {
		now.Issues[i.Key] = i.Updated
		titles[i.Key] = i.Summary
	}
	prev, had := decode[jqlState](state)
	if !had {
		return false, encode(now), "", nil
	}
	var lines []string
	for _, k := range sortedKeys(now.Issues) {
		old, seen := prev.Issues[k]
		switch {
		case !seen:
			lines = append(lines, fmt.Sprintf("%s new: %s", k, titles[k]))
		case old != now.Issues[k]:
			lines = append(lines, fmt.Sprintf("%s updated: %s", k, titles[k]))
		}
	}
	for _, k := range sortedKeys(prev.Issues) {
		if _, still := now.Issues[k]; !still {
			lines = append(lines, k+" no longer matches")
		}
	}
	if len(lines) == 0 {
		return false, encode(now), "", nil
	}
	return true, encode(now), "Jira query " + w.JQL + ":\n" + strings.Join(lines, "\n"), nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// JiraClient reads Jira Cloud's REST API with an API token the server holds.
type JiraClient struct {
	BaseURL string // https://example.atlassian.net
	Email   string
	Token   string
	HTTP    HTTPDoer
}

// Search implements Jira.
func (c JiraClient) Search(ctx context.Context, jql string, max int) ([]Issue, error) {
	q := url.Values{"jql": {jql}, "fields": {"summary,updated"}, "maxResults": {fmt.Sprint(max)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/rest/api/3/search/jql?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.Email, c.Token)
	req.Header.Set("Accept", "application/json")
	doer := c.HTTP
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("jira search: %s", resp.Status)
	}
	var body struct {
		Issues []struct {
			Key    string `json:"key"`
			Fields struct {
				Summary string `json:"summary"`
				Updated string `json:"updated"`
			} `json:"fields"`
		} `json:"issues"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, err
	}
	out := make([]Issue, 0, len(body.Issues))
	for _, i := range body.Issues {
		out = append(out, Issue{Key: i.Key, Summary: i.Fields.Summary, Updated: i.Fields.Updated})
	}
	return out, nil
}
