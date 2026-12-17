package store

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ReplyDraft is the work item ReplyTo key holding whether a merge request
// event's merge request was a draft ("true" or "false"), as GitLab sent it
// (object_attributes.draft). It is not a write-back target.
const ReplyDraft = "draft"

// The ReplyTo keys ingestion records a bot's own branch and a merge
// request's state under; package ingest documents them.
const (
	ReplyBranchBot         = "branchBot"
	ReplyMergeRequestState = "mergeRequestState"
)

// MergeRequestFacts is what the Inbox shows about the merge request a work
// item is about, or the one a bot opened for an issue (P1.21): the newest
// that Workbench heard of it.
type MergeRequestFacts struct {
	// ThreadKey is the merge request's thread (gitlab:mr:<project>:<iid>).
	ThreadKey string
	URL       string
	// Reference is project!iid.
	Reference string
	IID       int64
	// Title is the merge request's own title, from a merge request event;
	// empty when only pipelines or comments arrived.
	Title string
	Draft bool
	// State is GitLab's: opened, closed, merged or locked; empty when
	// unknown.
	State string
	// BranchBot is the bot whose own branch the merge request is on.
	BranchBot string
	// Runs counts the runs of bots with a run limit per merge request.
	Runs []MergeRequestRuns
}

// MergeRequestRuns is how many of its runs on one merge request a bot with
// a run limit there (the CI watcher) has used.
type MergeRequestRuns struct {
	Bot            string
	BotDisplayName string
	Used           int
	Limit          int
	Running        bool
}

// draftTitle is GitLab's rule for a draft merge request's title, for events
// from before Workbench recorded the draft flag.
var draftTitle = regexp.MustCompile(`(?i)^\s*(\[draft\]|\(draft\)|draft:|draft\s+-|\[wip\]|wip:)`)

// mergeRequestThread returns the merge request thread an item is on, or
// "" when it is on none.
func mergeRequestThread(w WorkItem) string {
	if strings.HasPrefix(w.ThreadKey, "gitlab:mr:") {
		return w.ThreadKey
	}
	return ""
}

// MergeRequestsFor returns, by work item ID, the merge request each item is
// about: its own for a merge request, pipeline or comment on one, and for a
// GitLab issue the newest merge request on a bot's branch for that issue
// (bot/<bot>/<issue>-…) in the issue's crew. Items with neither are left
// out. crewIDs, when
// not nil, limits what is read to the work of those crews, so an item
// never shows a merge request its reader may not see.
func (s *Store) MergeRequestsFor(ctx context.Context, items []WorkItem, crewIDs []string) (map[string]MergeRequestFacts, error) {
	out := map[string]MergeRequestFacts{}
	threadOf := map[string]string{}
	var projects, issues, crews []string
	issueItems := map[[3]string][]string{}
	for _, w := range items {
		if t := mergeRequestThread(w); t != "" {
			threadOf[w.ID] = t
			continue
		}
		if w.Source == "gitlab" && w.Kind == "issue" && w.CrewID != "" && w.ReplyTo["project"] != "" && w.ReplyTo["issue"] != "" {
			k := [3]string{w.ReplyTo["project"], w.ReplyTo["issue"], w.CrewID}
			if _, seen := issueItems[k]; !seen {
				projects, issues, crews = append(projects, k[0]), append(issues, k[1]), append(crews, k[2])
			}
			issueItems[k] = append(issueItems[k], w.ID)
		}
	}
	if len(projects) > 0 {
		// The newest merge request thread on a bot's branch for each issue,
		// in the issue's crew: bot-branch routing keeps them together.
		rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (k.project, k.issue, k.crew) k.project, k.issue, k.crew, w.thread_key
			FROM unnest($1::text[], $2::text[], $3::text[]) AS k(project, issue, crew)
			JOIN work_item w ON w.reply_to->>'project' = k.project AND w.reply_to->>'originIssue' = k.issue AND w.crew_id = k.crew
			WHERE w.reply_to ? 'originIssue' AND w.source = 'gitlab' AND starts_with(w.thread_key, 'gitlab:mr:')
			  AND ($4::text[] IS NULL OR w.crew_id = ANY($4))
			ORDER BY k.project, k.issue, k.crew, w.received_at DESC, w.id DESC`, projects, issues, crews, crewIDs)
		if err != nil {
			return nil, err
		}
		var p, i, c, t string
		_, err = pgx.ForEachRow(rows, []any{&p, &i, &c, &t}, func() error {
			for _, id := range issueItems[[3]string{p, i, c}] {
				threadOf[id] = t
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(threadOf) == 0 {
		return out, nil
	}
	var threads []string
	seen := map[string]bool{}
	for _, t := range threadOf {
		if !seen[t] {
			seen[t] = true
			threads = append(threads, t)
		}
	}
	facts, err := s.mergeRequestFacts(ctx, threads, crewIDs)
	if err != nil {
		return nil, err
	}
	for id, t := range threadOf {
		if f, ok := facts[t]; ok {
			out[id] = f
		}
	}
	return out, nil
}

// mergeRequestFacts reads each merge request thread's newest event, its
// newest merge request event, and the runs of bots with a run limit on it.
func (s *Store) mergeRequestFacts(ctx context.Context, threads, crewIDs []string) (map[string]MergeRequestFacts, error) {
	out := map[string]MergeRequestFacts{}
	// The newest merge request event of each thread first, else the newest
	// pipeline or comment on it: only merge request events carry the title,
	// draft flag and state.
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (thread_key) thread_key, kind, title, links, project, reply_to
		FROM work_item WHERE thread_key = ANY($1) AND ($2::text[] IS NULL OR crew_id = ANY($2))
		ORDER BY thread_key, (kind = 'merge_request') DESC, received_at DESC, id DESC`, threads, crewIDs)
	if err != nil {
		return nil, err
	}
	var thread, kind, title, project string
	var links []string
	var reply map[string]string
	_, err = pgx.ForEachRow(rows, []any{&thread, &kind, &title, &links, &project, &reply}, func() error {
		f := MergeRequestFacts{ThreadKey: thread, BranchBot: reply[ReplyBranchBot]}
		f.IID, _ = strconv.ParseInt(reply["mergeRequest"], 10, 64)
		if f.IID > 0 && project != "" {
			f.Reference = fmt.Sprintf("%s!%d", project, f.IID)
		}
		switch kind {
		case "merge_request":
			f.Title, f.State = title, reply[ReplyMergeRequestState]
			if len(links) > 0 {
				f.URL = links[0]
			}
			if d, ok := reply[ReplyDraft]; ok {
				f.Draft = d == "true"
			} else {
				f.Draft = draftTitle.MatchString(title)
			}
		default:
			// A pipeline's or comment's last link is the merge request's
			// page.
			if len(links) > 1 {
				f.URL = links[len(links)-1]
			}
		}
		out[thread] = f
		return nil
	})
	if err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `SELECT r.trigger_ref, b.name, b.display_name, b.max_runs_per_merge_request,
			count(*)::int, bool_or(r.outcome = 'running')
		FROM bot b JOIN bot_run r ON r.bot_id = b.id AND r.trigger = $3 AND r.trigger_ref = ANY($1)
		WHERE b.max_runs_per_merge_request > 0 AND ($2::text[] IS NULL OR b.crew_id = ANY($2))
		  AND NOT (r.outcome = 'failed' AND starts_with(r.summary, $4))
		GROUP BY r.trigger_ref, b.id, b.name, b.display_name, b.max_runs_per_merge_request
		ORDER BY r.trigger_ref, b.name`, threads, crewIDs, RunWorkItem, RunStartFailed)
	if err != nil {
		return nil, err
	}
	var r MergeRequestRuns
	_, err = pgx.ForEachRow(rows, []any{&thread, &r.Bot, &r.BotDisplayName, &r.Limit, &r.Used, &r.Running}, func() error {
		f, ok := out[thread]
		if !ok {
			return nil
		}
		f.Runs = append(f.Runs, r)
		out[thread] = f
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("merge request runs: %w", err)
	}
	return out, nil
}
