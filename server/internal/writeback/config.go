package writeback

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Config enables write-back per source. Each is optional; a source without
// one refuses replies with ErrNoTarget. Teams needs no configuration here:
// it goes through the messaging layer's transport.
type Config struct {
	GitLab *struct {
		BaseURL   string `json:"baseUrl"`
		TokenFile string `json:"tokenFile"`
	} `json:"gitlab,omitempty"`
	Jira *struct {
		BaseURL   string `json:"baseUrl"`
		Email     string `json:"email"`
		TokenFile string `json:"tokenFile"`
	} `json:"jira,omitempty"`
}

// Validate checks the configuration.
func (c Config) Validate() []string {
	var errs []string
	abs := func(s string) bool {
		u, err := url.Parse(s)
		return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
	}
	if g := c.GitLab; g != nil && (!abs(g.BaseURL) || g.TokenFile == "") {
		errs = append(errs, "writeBack.gitlab: baseUrl (absolute) and tokenFile are required")
	}
	if j := c.Jira; j != nil && (!abs(j.BaseURL) || j.Email == "" || j.TokenFile == "") {
		errs = append(errs, "writeBack.jira: baseUrl (absolute), email and tokenFile are required")
	}
	return errs
}

// New builds a Writer for the configured sources. teams may be nil until
// the messaging layer provides a transport.
func New(c Config, client *http.Client, teams TeamsReplier, rec audit.Recorder) *Writer {
	w := &Writer{Adapters: map[string]Adapter{}, Audit: rec}
	if g := c.GitLab; g != nil {
		w.Adapters["gitlab"] = GitLab{BaseURL: g.BaseURL, Token: FileSecret(g.TokenFile), Client: client}
	}
	if j := c.Jira; j != nil {
		w.Adapters["jira"] = Jira{BaseURL: j.BaseURL, Email: j.Email, Token: FileSecret(j.TokenFile), Client: client}
	}
	if teams != nil {
		w.Adapters["teams"] = Teams{Replier: teams}
	}
	return w
}

// ForWorkItem addresses a reply to the source of a work item, attributed to
// the bot it was routed to and the person who directed it (if any).
// personName is how to show that person; pass "" to show their ID.
func ForWorkItem(item store.WorkItem, body, personName string) Message {
	trigger := strings.TrimSpace(fmt.Sprintf("%s %s %s %s", item.Source, strings.ReplaceAll(item.Kind, "_", " "), item.ExternalID, item.State))
	return Message{
		Target:        Target{Source: item.Source, Ref: item.ReplyTo},
		Body:          body,
		By:            Attribution{Bot: item.Bot, Crew: item.CrewID, PersonID: item.DirectedBy, PersonName: personName, Trigger: trigger},
		WorkItemID:    item.ID,
		SessionID:     item.SessionID,
		IntegrationID: item.IntegrationID,
	}
}
