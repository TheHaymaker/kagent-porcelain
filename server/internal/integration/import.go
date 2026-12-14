package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// EventImported records an import of a project's open issues.
const EventImported = "integration.imported"

// ImportLimit is the most new work items one import queues; importing
// again queues the next ones, since those already there are skipped.
const ImportLimit = 500

// ImportScanLimit is the most open issues one import lists (oldest first).
const ImportScanLimit = 5000

// ImportResult is what an import found and did.
type ImportResult struct {
	// Found is how many open issues GitLab listed (at most ImportScanLimit).
	Found int
	// Queued were published as new work (at most ImportLimit).
	Queued int
	// Remaining are new issues left for the next import by ImportLimit.
	Remaining int
	// AlreadyPresent already had a work item (from the webhook, a test
	// delivery or an earlier import) and were left alone.
	AlreadyPresent int
	// Skipped are confidential issues: the webhook Workbench adds does not
	// send them either.
	Skipped int
	// Capped says not everything was imported: Remaining issues wait for
	// the next import, or the project has more open issues than
	// ImportScanLimit and only the oldest were listed.
	Capped bool
	// Anonymous says no token is stored and the project was read as a
	// public project.
	Anonymous bool
	// Warning says why the new items will wait for a person instead of
	// going to a bot: the integration has no crew, no default bot, or a
	// default bot that is not active (ADR 0020 section 1). Empty otherwise.
	Warning string
}

// importItems turns the listed issues into the work items the webhook
// would have delivered when each was opened, stamped with the integration.
// Confidential issues are left out.
func importItems(p GitLabProject, issues []GitLabIssue, integrationID string, generation int, now time.Time) (items []ingest.WorkItem, skipped int) {
	for _, is := range issues {
		if is.Confidential {
			skipped++
			continue
		}
		e := ingest.OpenedGitLabIssue(p.ID, p.PathWithNamespace, p.WebURL, is.IID, is.Title, is.Description, is.WebURL, is.UpdatedAt,
			is.Author.Username, is.Author.Name, is.Labels)
		e.WorkbenchImport = true
		w, err := e.WorkItem(now)
		if err != nil {
			skipped++
			continue
		}
		w.Raw, _ = json.Marshal(e)
		w.IntegrationID, w.IntegrationGeneration, w.Imported = integrationID, generation, true
		items = append(items, w)
	}
	return items, skipped
}

// ImportOpenIssues brings a GitLab project's open issues in as work items,
// because a webhook only delivers what happens after it is added. Each goes
// onto the ingest queue as the webhook delivery of its opening would, so
// routing rules, the default bot and the integration's crew treat it the
// same way, and its dedupe key is the one that delivery would have: a later
// delivery, or importing again, adds nothing. Issues that already have a
// work item are not queued. Without a token, a public project is read
// anonymously. Managers only; audited.
func (s *Service) ImportOpenIssues(ctx context.Context, a Actor, id string) (ImportResult, View, error) {
	i, roles, err := s.load(ctx, a, id, true)
	if err != nil {
		return ImportResult{}, View{}, err
	}
	if i.Kind != KindGitLab {
		return ImportResult{}, View{}, invalid("importing open issues is for GitLab integrations")
	}
	if !i.Enabled {
		return ImportResult{}, View{}, invalid("the integration is turned off, so its work is refused: turn it on first")
	}
	if s.Publisher == nil {
		return ImportResult{}, View{}, fmt.Errorf("%w: this deployment has no work queue to import through", ErrUnavailable)
	}
	c, _, err := s.credential(i)
	if err != nil {
		return ImportResult{}, View{}, invalid("the stored credential cannot be read: replace it")
	}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return ImportResult{}, View{}, invalid("%v", err)
	}
	r := ImportResult{Anonymous: c.Token == ""}
	g := s.gitlab(i, c)
	p, err := g.Project(ctx, i.Target)
	var issues []GitLabIssue
	if err == nil {
		issues, r.Capped, err = g.OpenIssues(ctx, i.Target, ImportScanLimit)
	}
	if err != nil {
		return ImportResult{}, View{}, s.importError(ctx, i.Target, r, err)
	}
	r.Found = len(issues)
	if err := s.publishImport(ctx, i.ID, i.Generation, p, issues, &r); err != nil {
		return ImportResult{}, View{}, err
	}
	if r.Queued > 0 {
		if r.Warning, err = s.waitWarning(ctx, i, r.Queued); err != nil {
			return ImportResult{}, View{}, err
		}
	}
	summary := fmt.Sprintf("Open issues of integration %s imported: %d found, %d new, %d already there, %d skipped", i.Name, r.Found, r.Queued,
		r.AlreadyPresent, r.Skipped)
	if r.Remaining > 0 {
		summary += fmt.Sprintf(", %d left for the next import", r.Remaining)
	}
	if r.Capped && r.Remaining == 0 {
		summary += fmt.Sprintf(" (only the oldest %d listed)", ImportScanLimit)
	}
	s.record(ctx, a, EventImported, i, summary, map[string]any{"found": r.Found, "queued": r.Queued, "alreadyPresent": r.AlreadyPresent,
		"skipped": r.Skipped, "remaining": r.Remaining, "capped": r.Capped, "anonymous": r.Anonymous, "generation": i.Generation,
		"waits": r.Warning != ""})
	return r, s.view(i, a, roles), nil
}

func (s *Service) publishImport(ctx context.Context, integrationID string, generation int, p GitLabProject, issues []GitLabIssue, r *ImportResult) error {
	items, skipped := importItems(p, issues, integrationID, generation, time.Now())
	r.Skipped = skipped
	keys := make([]string, 0, len(items))
	for _, w := range items {
		keys = append(keys, w.ThreadKey)
	}
	have, err := s.Store.ThreadsWithWork(ctx, keys)
	if err != nil {
		return err
	}
	for _, w := range items {
		if have[w.ThreadKey] {
			r.AlreadyPresent++
			continue
		}
		if r.Queued == ImportLimit {
			r.Remaining++
			r.Capped = true
			continue
		}
		if err := s.Publisher.Publish(ctx, w); err != nil {
			s.log().ErrorContext(ctx, "publish an imported issue", "integration", integrationID, "issue", w.ExternalID, "error", err)
			return fmt.Errorf("%w: the work queue took %d of the new issues; import again for the rest (none is added twice)",
				ErrUnavailable, r.Queued)
		}
		r.Queued++
	}
	return nil
}

// waitWarning says why n new items from i will wait for a person, or ""
// when its default bot takes them.
func (s *Service) waitWarning(ctx context.Context, i store.Integration, n int) (string, error) {
	these := fmt.Sprintf("These %d issues", n)
	if n == 1 {
		these = "This issue"
	}
	switch {
	case i.CrewID == "":
		return these + " will wait on Work items, unless a routing rule claims them: the integration has no crew, so no bot takes its work.", nil
	case i.DefaultBot == "":
		return these + " will wait on Work items until you choose a default bot or start them by hand.", nil
	}
	b, err := s.Store.FindBot(ctx, i.CrewID, i.DefaultBot)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Sprintf("%s will wait on Work items: the default bot %s no longer exists. Choose another, or start them by hand.", these, i.DefaultBot), nil
	case err != nil:
		return "", err
	case b.Status != store.BotActive:
		return fmt.Sprintf("%s will wait on Work items: the default bot %s is %s. Activate it, then start the waiting items, or start them by hand.",
			these, b.Name, b.Status), nil
	}
	return "", nil
}

// importError says why GitLab did not list the issues, for a person.
func (s *Service) importError(ctx context.Context, project string, r ImportResult, err error) error {
	var se *SourceError
	if errors.As(err, &se) {
		switch {
		case r.Anonymous && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden || se.Status == http.StatusNotFound):
			return invalid("GitLab does not show project %s without a token (it is private or internal): add a token with the read_api "+
				"scope (a personal, project or group access token) under Access, then import again", project)
		case se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden || se.Status == http.StatusNotFound:
			return invalid("GitLab did not let the stored token list project %s's issues (%v): it needs the read_api or api scope and "+
				"membership of the project (Guest is enough)", project, se)
		}
		return fmt.Errorf("%w: GitLab could not list project %s's issues: %v", ErrUnavailable, project, se)
	}
	s.log().WarnContext(ctx, "import open issues", "project", project, "error", err)
	return fmt.Errorf("%w: GitLab could not be reached to list project %s's issues: %v", ErrUnavailable, project, err)
}
