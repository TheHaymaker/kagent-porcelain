package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/validate"
)

// ---- attribution ----

// postedVia is the footer every comment posted through gitlab-mcp ends
// with. It names the bot and crew the call was made for when the caller
// sends them (mcpx.CrewHeader, set by Workbench on each crew's copy of this
// server; mcpx.BotHeader), and the requester when kagent forwards one.
// Workbench's ingestion recognises the footer (server/internal/ingest
// PostedByWorkbench) so that a bot's comment never wakes another bot: keep
// it starting "Posted via Workbench".
func postedVia(call mcpx.Call) string {
	bot, crew := footerValue(call.Bot), footerValue(call.Crew)
	person := ""
	if call.Requester != mcpx.UnknownRequester {
		person = footerValue(call.Requester)
	}
	line := "Posted via Workbench"
	switch {
	case bot != "":
		line += " by " + bot
		if crew != "" {
			line += " for crew " + crew
		}
	case crew != "":
		line += " for crew " + crew
	case person != "":
		return "<sub>" + line + " for " + person + ".</sub>"
	}
	if person != "" && line != "Posted via Workbench" {
		line += ", directed by " + person
	}
	return "<sub>" + line + ".</sub>"
}

// footerValue keeps a caller-asserted name from breaking out of the footer's
// HTML or Markdown.
func footerValue(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '<', '>', '&', '`', '*', '_', '[', ']', '\\':
			return -1
		}
		return r
	}, s)
}

// ---- bot branch names ----

// botBranchShape is how bots name their own branches:
// bot/<bot>/<issue number>-<short-name>. Workbench routes a bot branch's
// merge requests and pipelines to the crew holding that issue
// (server/internal/ingest BotBranch), so a branch outside the shape is lost
// to routing.
var botBranchShape = regexp.MustCompile(`^bot/([a-z0-9][a-z0-9-]*)/([0-9]+)-`)

// checkBotBranch refuses a new branch under bot/ that is not named
// bot/<bot>/<issue>-<short-name>, and, when the caller says which bot it is,
// one named after another bot. Branches outside bot/ are not bots' own and
// are left alone.
func checkBotBranch(field, branch string, call mcpx.Call) error {
	if !strings.HasPrefix(branch, "bot/") {
		return nil
	}
	who := "<bot>"
	if call.Bot != "" {
		who = call.Bot
	}
	m := botBranchShape.FindStringSubmatch(branch)
	if m == nil || strings.TrimLeft(m[2], "0") == "" {
		return validate.Errorf(field, "a bot's branch must be named bot/%s/<issue number>-<short-name>, where the issue is the one the work is for "+
			"(e.g. bot/%s/21-fix-timezone-tests), so Workbench routes its merge requests and pipelines to that issue's crew; got %q", who, cmpOr(call.Bot, "ci-watcher"), branch)
	}
	if call.Bot != "" && m[1] != call.Bot {
		return validate.Errorf(field, "a bot names its own branches after itself: bot/%s/%s-…, not bot/%s/…", call.Bot, m[2], m[1])
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- checks claims ----

// checksClaim matches a comment saying checks passed: "all checks passed",
// "checks pass", "pipeline passed", "CI is green" and the like, in any case.
var checksClaim = regexp.MustCompile(`(?i)\b(?:` +
	`all\s+(?:the\s+)?(?:ci\s+)?(?:checks|tests|jobs)\s+(?:have\s+|are\s+)?(?:passed|pass|passing|green|succeeded)` +
	`|(?:ci\s+)?checks?\s+(?:have\s+|has\s+|are\s+|is\s+)?(?:passed|pass|passing|green|succeeded)` +
	`|pipelines?\s+(?:has\s+|have\s+|is\s+|are\s+)?(?:passed|succeeded|green|passing)` +
	`|ci\s+(?:is\s+|was\s+|has\s+)?(?:green|passed|passing)` +
	`)\b`)

// ClaimsChecksPassed reports whether a comment says checks passed.
func ClaimsChecksPassed(body string) bool { return checksClaim.MatchString(body) }

// pipelineState is the latest GitLab pipeline on a merge request's head
// commit, as a comment about it should report it.
type pipelineState struct {
	SHA        string
	Found      bool
	ID         int
	Status     string
	FailedJobs []string
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// String is the pipeline's real state in one phrase.
func (p pipelineState) String() string {
	on := cmpOr(short(p.SHA), "the head commit")
	if !p.Found {
		return "no GitLab pipeline has run on " + on + " yet"
	}
	s := fmt.Sprintf("GitLab pipeline #%d on %s: %s", p.ID, on, p.Status)
	if len(p.FailedJobs) > 0 {
		s += " (jobs: " + strings.Join(p.FailedJobs, ", ") + ")"
	}
	return s
}

// correctChecksClaims rewrites every claim that checks passed in body when
// the head commit's pipeline did not succeed, keeping the rest of the
// comment: the claim is struck through and followed by the real state.
// lookupErr, when set, means the pipeline could not be read; the claim is
// then marked as unconfirmed. The comment is never dropped.
func correctChecksClaims(body string, p pipelineState, lookupErr error) string {
	if !ClaimsChecksPassed(body) {
		return body
	}
	var note string
	switch {
	case lookupErr != nil:
		note = "Workbench could not read the GitLab pipeline on " + cmpOr(short(p.SHA), "the head commit") + " to confirm this"
	case p.Found && p.Status == "success":
		return body
	default:
		note = "not so: " + p.String()
	}
	return checksClaim.ReplaceAllStringFunc(body, func(m string) string {
		return "~~" + m + "~~ **(" + note + ")**"
	})
}

// withPipelineState is a merge request comment as posted: unless the head
// commit's pipeline succeeded, it ends with that pipeline's real state, so
// no wording can leave a reader thinking the checks passed (L13). The
// phrase matching in correctChecksClaims is only the second line of
// defence: it strikes through the claims it recognises. A comment on a
// merge request whose pipeline succeeded is posted as written.
func withPipelineState(body string, p pipelineState, lookupErr error) string {
	if lookupErr == nil && p.Found && p.Status == "success" {
		return body
	}
	body = strings.TrimRight(correctChecksClaims(body, p, lookupErr), "\n")
	state := p.String()
	if lookupErr != nil {
		state = "Workbench could not read the GitLab pipeline on " + cmpOr(short(p.SHA), "the head commit")
	}
	return body + "\n\n**Checks, as Workbench read them:** " + state + "."
}

// headPipeline reads the latest pipeline on a merge request's head commit:
// its head pipeline when that ran on the head commit, otherwise the newest
// of its pipelines that did, with the names of its failed jobs.
func (c *Client) headPipeline(ctx context.Context, p apiProject, mr apiMergeRequest) (pipelineState, error) {
	st := pipelineState{SHA: mr.SHA}
	var pl *apiPipeline
	if h := mr.HeadPipeline; h != nil && h.ID != 0 && (h.SHA == "" || mr.SHA == "" || h.SHA == mr.SHA) {
		pl = h
	} else {
		var pls []apiPipeline
		q := url.Values{"per_page": {"20"}}
		if _, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/merge_requests/"+strconv.Itoa(mr.IID)+"/pipelines", q, nil, &pls); err != nil {
			return st, err
		}
		for i := range pls {
			if mr.SHA == "" || pls[i].SHA == mr.SHA {
				pl = &pls[i]
				break
			}
		}
	}
	if pl == nil {
		return st, nil
	}
	st.Found, st.ID, st.Status = true, pl.ID, pl.Status
	if st.SHA == "" {
		st.SHA = pl.SHA
	}
	if pl.Status == "success" {
		return st, nil
	}
	var jobs []Job
	q := url.Values{"scope[]": {"failed"}, "per_page": {"20"}}
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+pid(p)+"/pipelines/"+strconv.Itoa(pl.ID)+"/jobs", q, nil, &jobs); err != nil {
		return st, nil // the state stands without the job names
	}
	for _, j := range jobs {
		if j.Status == "failed" || j.Status == "" {
			st.FailedJobs = append(st.FailedJobs, j.Name)
		}
	}
	return st, nil
}
