// Package jira implements the jira-mcp tools against the Jira REST API v2
// (Jira Cloud and Jira Data Center both serve it). Bots use it to read
// tickets, search them with JQL, and write results back: comments, duplicate
// links, a few allowlisted fields and workflow transitions. Every issue a
// tool touches must belong to one of the configured projects; nothing is ever
// deleted. The API token is read from a mounted file on every call and only
// ever placed in the Authorization header.
package jira

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/httpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/validate"
)

// Flavor selects the handful of endpoints that differ between Jira Cloud and
// Jira Data Center (search pagination and how a user is named).
type Flavor string

const (
	// Cloud is Jira Cloud (atlassian.net): basic auth with an email and API
	// token, users named by accountId, token-paginated search.
	Cloud Flavor = "cloud"
	// DataCenter is self-hosted Jira: a personal access token as a bearer
	// token, users named by username, offset-paginated search.
	DataCenter Flavor = "datacenter"
)

// Config is the server-side configuration. None of it comes from tool args.
type Config struct {
	// BaseURL of the Jira site, e.g. https://example.atlassian.net.
	BaseURL string
	Flavor  Flavor
	// AllowedProjects are the project keys bots may read and write. Issues
	// in any other project are refused, and every search is confined to them.
	AllowedProjects []string
	// TokenFile is the path of the mounted Secret file holding the API token
	// (Cloud) or personal access token (Data Center).
	TokenFile string
	// User is the bot account's email; required for Cloud basic auth.
	User string
	// BotName is how write-back attributes the bot when the call names none.
	BotName string
	// LinkTypes are the issue link type names jira_link_issues may create.
	LinkTypes []string
	// Transitions, if set, are the only transition names jira_transition_issue
	// may apply (case-insensitive). Empty means any transition the workflow
	// offers, still behind approval.
	Transitions []string
	// AllowAssign lets jira_update_fields change the assignee. Off by default:
	// the bot then posts the suggestion as a comment for a person to act on.
	AllowAssign bool
	// StoryPointsField is the custom field id holding story points, e.g.
	// customfield_10016. Empty disables story points.
	StoryPointsField string
}

var projectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,19}$`)

// Validate checks the configuration and fills defaults.
func (c *Config) Validate() error {
	if c.BaseURL == "" || c.TokenFile == "" || len(c.AllowedProjects) == 0 {
		return errors.New("jira: base URL, token file and at least one allowed project are required")
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("jira: invalid base URL %q", c.BaseURL)
	}
	switch c.Flavor {
	case "":
		c.Flavor = Cloud
	case Cloud, DataCenter:
	default:
		return fmt.Errorf("jira: flavor must be cloud or datacenter, not %q", c.Flavor)
	}
	if c.Flavor == Cloud && c.User == "" {
		return errors.New("jira: cloud needs the bot account's email (user) for basic auth")
	}
	for i, k := range c.AllowedProjects {
		c.AllowedProjects[i] = strings.ToUpper(strings.TrimSpace(k))
		if !projectKey.MatchString(c.AllowedProjects[i]) {
			return fmt.Errorf("jira: invalid project key %q", k)
		}
	}
	if c.BotName == "" {
		c.BotName = "Workbench"
	}
	if len(c.LinkTypes) == 0 {
		c.LinkTypes = []string{"Duplicate", "Relates"}
	}
	if c.StoryPointsField != "" && !customField.MatchString(c.StoryPointsField) {
		return fmt.Errorf("jira: story points field must look like customfield_10016, not %q", c.StoryPointsField)
	}
	return nil
}

var customField = regexp.MustCompile(`^customfield_[0-9]{1,10}$`)

// TokenFunc returns the current API token.
type TokenFunc func() (string, error)

// FileToken reads the token from path on every call so Secret rotation is
// picked up without a restart.
func FileToken(path string) TokenFunc {
	return func() (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("reading Jira token file: %w", err)
		}
		t := strings.TrimSpace(string(b))
		if t == "" {
			return "", errors.New("jira token file is empty")
		}
		return t, nil
	}
}

// Secrets returns every form the token takes on the wire, for the redactor:
// the token itself and, for Cloud, the base64 basic-auth value.
func (c Config) Secrets(tok TokenFunc) []string {
	t, err := tok()
	if err != nil {
		return nil
	}
	out := []string{t}
	if c.Flavor == Cloud {
		out = append(out, basic(c.User, t))
	}
	return out
}

func basic(user, tok string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + tok))
}

// Client is a thin Jira REST v2 client.
type Client struct {
	cfg   Config
	http  httpx.Doer
	token TokenFunc
}

// NewClient builds a client. cfg must have been validated.
func NewClient(cfg Config, d httpx.Doer, token TokenFunc) *Client {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Client{cfg: cfg, http: d, token: token}
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	tok, err := c.token()
	if err != nil {
		return err
	}
	auth := "Bearer " + tok
	if c.cfg.Flavor == Cloud {
		auth = "Basic " + basic(c.cfg.User, tok)
	}
	u := c.cfg.BaseURL + "/rest/api/2" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	_, err = httpx.Do(ctx, c.http, httpx.Request{
		Method: method,
		URL:    u,
		// X-Atlassian-Token disables Jira's XSRF check for API writes.
		Header: http.Header{"Authorization": []string{auth}, "X-Atlassian-Token": []string{"no-check"}},
		Body:   body,
	}, out)
	return err
}

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,19}-[1-9][0-9]{0,9}$`)

// checkKey validates an issue key argument and that its project is allowed.
// The project is re-checked on the fetched issue too, since Jira follows
// moved issues to their new key.
func (c *Client) checkKey(field, v string) (string, error) {
	v = strings.ToUpper(strings.TrimSpace(v))
	if err := validate.Match(field, v, issueKey, "an issue key such as ABC-123"); err != nil {
		return "", err
	}
	proj := v[:strings.LastIndexByte(v, '-')]
	if !slices.Contains(c.cfg.AllowedProjects, proj) {
		return "", validate.Errorf(field, "%s is outside the Jira projects this bot may use (%s)", v, strings.Join(c.cfg.AllowedProjects, ", "))
	}
	return v, nil
}

func (c *Client) allowedProject(key string) bool {
	return slices.Contains(c.cfg.AllowedProjects, strings.ToUpper(key))
}

// attribution is appended to everything the bot writes, so a reader of the
// ticket sees which bot acted and which person directed it: the same pair
// the Workbench audit trail records.
func (c *Client) attribution(bot, person string) string {
	if bot == "" {
		bot = c.cfg.BotName
	}
	return fmt.Sprintf("\n\n----\n_Posted by %s (Workbench bot), directed by %s._", bot, person)
}
