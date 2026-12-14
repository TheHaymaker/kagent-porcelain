package ledger

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The Review panel (P1.19): on request, two reviewers on different model
// families review the same merge request independently, as two tasks of one
// goal; a third pass on a family that did neither, when the panel has one,
// checks their findings against the diff. Once every review is in,
// Workbench posts one comment on the merge request listing the findings and
// which reviewer raised each. The panel never approves or merges: its bots
// have no tool that could, and the comment is Workbench's.

// The panel's bots, as the bot pack (agents/bots) names them.
const (
	PanelBot    = "review-panel"
	PanelBotOSS = "review-panel-oss"
)

// DefaultPassCostMicros is the rough cost of one review pass before a
// crew's panel has run: about a long review on Gemini 4 Neon.
const DefaultPassCostMicros = 150_000

// Panel configures the Review panel.
type Panel struct {
	// Reviewers are the panel's reviewer bots, by name: at least two, on
	// different model families. Default PanelBot and PanelBotOSS.
	Reviewers []string
	// Checker, when set, is the bot of the third pass, on a family neither
	// reviewer uses (Claude, once its Vertex AI quota is granted). Empty: the
	// comment marks findings only one reviewer raised as disagreements.
	Checker string
	// DefaultModel is the model a bot without spec.model runs on (the crew
	// ModelConfig's alias), so its family can be told.
	DefaultModel string
	// PassCostMicros is the rough cost of a pass with no history yet;
	// default DefaultPassCostMicros.
	PassCostMicros int64
	// Post posts the panel's comment on the merge request as the bot named,
	// and returns where it went. Without it the comment is only recorded.
	Post func(ctx context.Context, item store.WorkItem, bot, requesterID, body string) (string, error)
}

func (p *Panel) reviewers() []string {
	if len(p.Reviewers) > 0 {
		return p.Reviewers
	}
	return []string{PanelBot, PanelBotOSS}
}

func (p *Panel) seats() []string {
	s := slices.Clone(p.reviewers())
	if p.Checker != "" {
		s = append(s, p.Checker)
	}
	return s
}

// PanelSeat is one of a crew's panel bots as a request would run it.
type PanelSeat struct {
	Bot         string
	DisplayName string
	Model       string
	Checker     bool
}

// PanelOffer is whether a crew can run the panel, on which bots, and its
// rough cost.
type PanelOffer struct {
	Seats          []PanelSeat
	EstimateMicros int64
	// Unavailable says why the crew cannot run it; empty when it can.
	Unavailable string
}

// ModelFamily is a gateway model alias's family: gemini-4-neon is gemini,
// gpt-oss-120b gpt-oss, claude-sonnet-5-5 claude.
func ModelFamily(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(m, "gpt-oss") {
		return "gpt-oss"
	}
	head, _, _ := strings.Cut(m, "-")
	return head
}

// ReviewPanelOffer says whether a crew can run the Review panel: each panel
// bot exists there and is active, and no two run on the same model family.
func (c *Conductor) ReviewPanelOffer(ctx context.Context, crewID string) (PanelOffer, error) {
	if c.Panel == nil {
		return PanelOffer{Unavailable: "the Review panel is not set up on this server"}, nil
	}
	if crewID == "" {
		return PanelOffer{Unavailable: "the merge request has no crew yet, so no one can ask the Review panel for it"}, nil
	}
	var o PanelOffer
	families := map[string]string{}
	var missing []string
	for i, name := range c.Panel.seats() {
		b, err := c.Store.FindBot(ctx, crewID, name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			missing = append(missing, name)
			continue
		case err != nil:
			return o, err
		}
		model := cmp.Or(b.Model, c.Panel.DefaultModel)
		o.Seats = append(o.Seats, PanelSeat{Bot: b.Name, DisplayName: cmp.Or(b.DisplayName, b.Name), Model: model, Checker: i >= len(c.Panel.reviewers())})
		if b.Status != store.BotActive && o.Unavailable == "" {
			o.Unavailable = fmt.Sprintf("%s is %s in this crew; resume it to use the Review panel", cmp.Or(b.DisplayName, b.Name), b.Status)
		}
		if f := ModelFamily(model); f != "" {
			if other, ok := families[f]; ok && o.Unavailable == "" {
				o.Unavailable = fmt.Sprintf("%s and %s both run on %s models; the panel needs a different model family for each", other, b.Name, f)
			}
			families[f] = b.Name
		}
		cost, err := c.Store.PanelPassCost(ctx, crewID, b.Name)
		if err != nil {
			return o, err
		}
		if cost <= 0 {
			cost = cmp.Or(c.Panel.PassCostMicros, DefaultPassCostMicros)
		}
		o.EstimateMicros += cost
	}
	if len(missing) > 0 {
		o.Unavailable = fmt.Sprintf("this crew has no %s bot; add it from its template in Bots to use the Review panel", strings.Join(missing, " or "))
	}
	return o, nil
}

// PanelRequest asks the Review panel to review a merge request.
type PanelRequest struct {
	CrewID      string
	RequesterID string
	// Item is the merge request's work item: its ReplyTo names the project
	// and merge request, and the comment goes there.
	Item store.WorkItem
	// RequestItemID is the /review-panel comment's work item, when a
	// comment asked; asking again with it returns the same panel.
	RequestItemID string
	Via           string
}

// ErrPanelRunning: a Review panel is already reviewing the merge request.
var ErrPanelRunning = errors.New("a Review panel is already reviewing this merge request")

// RequestReviewPanel starts the Review panel on a merge request: a goal
// whose tasks are one review per reviewer (and the checker's pass after
// them, when the panel has one), started at once and paid for by the crew.
// The caller has checked that the requester may ask (a crew member).
func (c *Conductor) RequestReviewPanel(ctx context.Context, a Actor, req PanelRequest) (store.ReviewPanel, error) {
	if req.RequestItemID != "" {
		if p, err := c.Store.ReviewPanelForRequest(ctx, req.RequestItemID); err == nil {
			return p, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return p, err
		}
	}
	offer, err := c.ReviewPanelOffer(ctx, req.CrewID)
	if err != nil {
		return store.ReviewPanel{}, err
	}
	if offer.Unavailable != "" {
		return store.ReviewPanel{}, fmt.Errorf("%w: %s", ErrInvalid, offer.Unavailable)
	}
	if req.RequesterID == "" {
		return store.ReviewPanel{}, fmt.Errorf("%w: a Review panel needs the person who asked", ErrInvalid)
	}
	mr := mergeRequestRef(req.Item)
	if mr == "" || req.Item.ThreadKey == "" {
		return store.ReviewPanel{}, fmt.Errorf("%w: the Review panel reviews merge requests, and %s is not one", ErrInvalid, req.Item.ID)
	}
	p := store.ReviewPanel{CrewID: req.CrewID, WorkItemID: req.Item.ID, ThreadKey: req.Item.ThreadKey, RequestItemID: req.RequestItemID,
		RequestedBy: req.RequesterID, Via: cmp.Or(req.Via, store.PanelViaWorkbench), Checker: c.Panel.Checker,
		Reviewers: slices.Clone(c.Panel.reviewers()), EstimateMicros: offer.EstimateMicros}
	p, err = c.Store.CreateReviewPanel(ctx, p)
	if errors.Is(err, store.ErrConflict) {
		if req.RequestItemID != "" {
			if again, err := c.Store.ReviewPanelForRequest(ctx, req.RequestItemID); err == nil {
				return again, nil
			}
		}
		return p, ErrPanelRunning
	}
	if err != nil {
		return p, err
	}
	brief := panelBrief(req.Item, mr)
	var specs []TaskSpec
	var keys []string
	for i, seat := range offer.Seats {
		if seat.Checker {
			continue
		}
		key := panelKey(i)
		keys = append(keys, key)
		specs = append(specs, TaskSpec{Key: key, Title: fmt.Sprintf("Review %s (%s)", mr, seat.DisplayName), AssigneeKind: store.AssigneeBot,
			Assignee: seat.Bot, MaxAttempts: 2, VerificationKind: store.VerifyNone,
			Instructions: brief + "\nYou are reviewer " + key + " of the Review panel. Review it on your own, and report your findings with work_report as your prompt says. Do not comment on the merge request: Workbench posts the panel's comment."})
	}
	if c.Panel.Checker != "" {
		specs = append(specs, TaskSpec{Key: "check", Title: fmt.Sprintf("Check the panel's findings on %s", mr), AssigneeKind: store.AssigneeBot,
			Assignee: c.Panel.Checker, MaxAttempts: 2, VerificationKind: store.VerifyNone, DependsOn: keys,
			Instructions: brief + "\nYou are the panel's checker. The reviewers' findings follow; check each against the diff as your prompt says."})
	}
	title := truncateTitle(fmt.Sprintf("Review panel: %s %s", mr, req.Item.Title))
	_, _, err = c.CreateGoal(ctx, a, GoalSpec{ID: p.GoalID, Title: title, CrewID: req.CrewID, RequesterID: req.RequesterID,
		SourceWorkItemID: req.Item.ID, AutoStart: true, Tasks: specs,
		Description: fmt.Sprintf("Asked by %s via %s. Workbench posts one comment on %s once every review is in.", req.RequesterID, p.Via, mr)})
	if err != nil {
		if _, ferr := c.Store.FinishReviewPanel(ctx, p.ID, store.PanelFailed, "Could not start: "+err.Error(), "", ""); ferr != nil {
			c.log().WarnContext(ctx, "review panel: record failure", "panel", p.ID, "error", ferr)
		}
		return p, err
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.ReviewPanelRequested, ActorID: a.ID, OnBehalfOfID: req.RequesterID, SessionID: a.SessionID,
		Summary: fmt.Sprintf("Review panel asked for on %s via %s, about $%.2f", mr, p.Via, float64(offer.EstimateMicros)/1e6),
		Detail: map[string]any{"panelId": p.ID, "goalId": p.GoalID, "crewId": p.CrewID, "workItemId": p.WorkItemID, "requestItemId": p.RequestItemID,
			"reviewers": p.Reviewers, "checker": p.Checker, "estimateMicros": p.EstimateMicros}})
	if again, err := c.Store.ReviewPanelForGoal(ctx, p.GoalID); err == nil {
		p = again
	}
	return p, nil
}

func panelKey(i int) string { return string(rune('A' + i)) }

func truncateTitle(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:199]) + "…"
	}
	return s
}

// mergeRequestRef is how the panel names a merge request: "group/app!12".
func mergeRequestRef(item store.WorkItem) string {
	iid := item.ReplyTo["mergeRequest"]
	if iid == "" {
		return ""
	}
	return cmp.Or(item.Project, item.ReplyTo["project"]) + "!" + iid
}

func panelBrief(item store.WorkItem, mr string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Merge request %s", mr)
	if item.Title != "" {
		fmt.Fprintf(&b, ": %s", item.Title)
	}
	fmt.Fprintf(&b, "\nGitLab project ID %s, merge request IID %s.\n", item.ReplyTo["project"], item.ReplyTo["mergeRequest"])
	for _, l := range item.Links {
		fmt.Fprintf(&b, "Link: %s\n", l)
	}
	return b.String()
}

// panelFor is the panel a goal runs, if it is one.
func (c *Conductor) panelFor(ctx context.Context, goalID string) (store.ReviewPanel, bool) {
	if c.Panel == nil {
		return store.ReviewPanel{}, false
	}
	p, err := c.Store.ReviewPanelForGoal(ctx, goalID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			c.log().WarnContext(ctx, "review panel: read", "goal", goalID, "error", err)
		}
		return p, false
	}
	return p, true
}

// panelReported finishes a panel task once it has reported: a review is
// its own product, so no one signs it off. One that ended without
// work_report's findings failed, and is tried again.
func (c *Conductor) panelReported(ctx context.Context, g store.WorkGoal, t store.WorkTask) (bool, error) {
	if _, ok := c.panelFor(ctx, g.ID); !ok || t.VerifiesTaskID != "" {
		return false, nil
	}
	check := store.Check{Kind: store.VerifyNone, Passed: true, RecordedBy: System.ID, At: c.clock().UTC(),
		Summary: "The Review panel takes a review as its reviewer reported it"}
	if t.Report["outcome"] != "done" {
		check.Passed, check.Summary = false, "The review ended without reporting its findings with work_report"
	}
	_, err := c.recordCheck(ctx, Actor{ID: System.ID, Platform: true}, t.ID, check)
	return true, err
}

// panelContext gives the checker the reviewers' findings.
func (c *Conductor) panelContext(ctx context.Context, g store.WorkGoal, t store.WorkTask) string {
	p, ok := c.panelFor(ctx, g.ID)
	if !ok || t.Assignee != p.Checker || t.AssigneeKind != store.AssigneeBot {
		return ""
	}
	tasks, err := c.Store.ListTasks(ctx, g.ID)
	if err != nil {
		return ""
	}
	reviews := panelReviews(p, tasks)
	var all []panelFinding
	for _, r := range reviews {
		all = append(all, r.findings...)
	}
	b, _ := json.MarshalIndent(all, "", "  ")
	return "\nThe reviewers' findings (each with its id):\n" + string(b) + "\n"
}

// panelSettled posts the panel's comment once its goal is done, or records
// why it failed.
func (c *Conductor) panelSettled(ctx context.Context, g store.WorkGoal, status string, tasks []store.WorkTask) {
	p, ok := c.panelFor(ctx, g.ID)
	if !ok || p.Status != store.PanelRunning {
		return
	}
	if status != store.GoalDone {
		why := "the panel's goal was " + status
		for _, t := range tasks {
			if t.Status == store.TaskFailed {
				why = fmt.Sprintf("%q failed: %s", t.Title, t.LastError)
			}
		}
		if _, err := c.Store.FinishReviewPanel(ctx, p.ID, store.PanelFailed, why, "", ""); err != nil && !errors.Is(err, store.ErrConflict) {
			c.log().WarnContext(ctx, "review panel: record failure", "panel", p.ID, "error", err)
		}
		c.Audit.Record(ctx, store.AuditEvent{Type: audit.ReviewPanelFinished, ActorID: System.ID, OnBehalfOfID: p.RequestedBy,
			Summary: "Review panel did not finish: " + why, Detail: map[string]any{"panelId": p.ID, "goalId": g.ID, "status": store.PanelFailed}})
		return
	}
	item, err := c.Store.GetWorkItem(ctx, p.WorkItemID)
	if err != nil {
		c.log().WarnContext(ctx, "review panel: read merge request", "panel", p.ID, "error", err)
		return
	}
	item.CrewID = p.CrewID
	body := c.panelComment(ctx, p, item, tasks)
	// Claimed before posting, so a second settle posts nothing.
	if _, err := c.Store.FinishReviewPanel(ctx, p.ID, store.PanelPosted, "", body, ""); err != nil {
		if !errors.Is(err, store.ErrConflict) {
			c.log().WarnContext(ctx, "review panel: record comment", "panel", p.ID, "error", err)
		}
		return
	}
	ref, state, detail := "", store.PanelPosted, ""
	if c.Panel.Post != nil {
		if ref, err = c.Panel.Post(ctx, item, p.Reviewers[0], p.RequestedBy, body); err != nil {
			state, detail = store.PanelFailed, "The comment could not be posted: "+err.Error()
		}
		if err := c.Store.SetReviewPanelPost(ctx, p.ID, state, detail, ref); err != nil {
			c.log().WarnContext(ctx, "review panel: record comment", "panel", p.ID, "error", err)
		}
	}
	c.Audit.Record(ctx, store.AuditEvent{Type: audit.ReviewPanelFinished, ActorID: System.ID, OnBehalfOfID: p.RequestedBy,
		Summary: fmt.Sprintf("Review panel on %s: %s", mergeRequestRef(item), cmp.Or(detail, "comment posted")),
		Detail:  map[string]any{"panelId": p.ID, "goalId": g.ID, "status": state, "commentRef": ref}})
}

// panelFinding is one reviewer's finding, as work_report's details carry it.
type panelFinding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Title    string `json:"title"`
	Evidence string `json:"evidence,omitempty"`
	Fix      string `json:"fix,omitempty"`
	reviewer string
}

type panelReview struct {
	key, bot string
	findings []panelFinding
	summary  string
}

// panelReviews reads each reviewer's findings from its task's report, in
// the panel's reviewer order.
func panelReviews(p store.ReviewPanel, tasks []store.WorkTask) []panelReview {
	var out []panelReview
	for i, bot := range p.Reviewers {
		r := panelReview{key: panelKey(i), bot: bot}
		for _, t := range tasks {
			if t.AssigneeKind != store.AssigneeBot || t.Assignee != bot {
				continue
			}
			r.summary, _ = t.Report["summary"].(string)
			details, _ := t.Report["details"].(map[string]any)
			raw, _ := json.Marshal(details["findings"])
			var fs []panelFinding
			_ = json.Unmarshal(raw, &fs)
			for n, f := range fs {
				if strings.TrimSpace(f.Title) == "" {
					continue
				}
				f.ID, f.reviewer = r.key+strconv.Itoa(n+1), bot
				f.File = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(f.File), "./"), "/")
				if f.Severity != "must-fix" {
					f.Severity = "suggestion"
				}
				r.findings = append(r.findings, f)
			}
		}
		out = append(out, r)
	}
	return out
}

// panelGroup is findings by different reviewers about the same place: the
// same file, within three lines.
type panelGroup struct {
	findings  []panelFinding
	reviewers []string
}

func groupFindings(reviews []panelReview) []*panelGroup {
	var groups []*panelGroup
	for _, r := range reviews {
		for _, f := range r.findings {
			var into *panelGroup
			for _, g := range groups {
				if slices.Contains(g.reviewers, f.reviewer) {
					continue
				}
				h := g.findings[0]
				if h.File != "" && h.File == f.File && (h.Line == 0 || f.Line == 0 || abs(h.Line-f.Line) <= 3) {
					into = g
					break
				}
			}
			if into == nil {
				into = &panelGroup{}
				groups = append(groups, into)
			}
			into.findings = append(into.findings, f)
			into.reviewers = append(into.reviewers, f.reviewer)
		}
	}
	return groups
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// panelComment is the one comment the panel posts.
func (c *Conductor) panelComment(ctx context.Context, p store.ReviewPanel, item store.WorkItem, tasks []store.WorkTask) string {
	names := map[string]string{}
	var seats []string
	for _, bot := range append(slices.Clone(p.Reviewers), p.Checker) {
		if bot == "" {
			continue
		}
		name, model := bot, ""
		if b, err := c.Store.FindBot(ctx, p.CrewID, bot); err == nil {
			name, model = cmp.Or(b.DisplayName, b.Name), cmp.Or(b.Model, c.Panel.DefaultModel)
		}
		names[bot] = name
		if model != "" {
			seats = append(seats, fmt.Sprintf("%s on %s", name, model))
		} else {
			seats = append(seats, name)
		}
	}
	reviews := panelReviews(p, tasks)
	groups := groupFindings(reviews)
	// With a checker, a group stands when the checker confirmed any of its
	// findings; without one, when every reviewer raised it.
	var confirmed, dropped map[string]bool
	why := map[string]string{}
	if p.Checker != "" {
		confirmed, dropped = map[string]bool{}, map[string]bool{}
		for _, t := range tasks {
			if t.Assignee != p.Checker {
				continue
			}
			details, _ := t.Report["details"].(map[string]any)
			ids, _ := details["confirmed"].([]any)
			for _, id := range ids {
				if s, ok := id.(string); ok {
					confirmed[s] = true
				}
			}
			ds, _ := details["dropped"].([]any)
			for _, d := range ds {
				m, _ := d.(map[string]any)
				if s, ok := m["id"].(string); ok {
					dropped[s] = true
					why[s], _ = m["why"].(string)
				}
			}
		}
	}
	var agreed, single, gone []*panelGroup
	for _, g := range groups {
		ok := len(g.reviewers) == len(p.Reviewers)
		if confirmed != nil {
			ok = slices.ContainsFunc(g.findings, func(f panelFinding) bool { return confirmed[f.ID] })
			if !ok {
				gone = append(gone, g)
				continue
			}
		}
		if ok && len(g.reviewers) == len(p.Reviewers) {
			agreed = append(agreed, g)
		} else {
			single = append(single, g)
		}
	}
	var b strings.Builder
	mr := mergeRequestRef(item)
	fmt.Fprintf(&b, "**Review panel** on %s: ", mr)
	switch {
	case len(groups) == 0:
		b.WriteString("no findings from any reviewer.\n")
	case p.Checker != "":
		fmt.Fprintf(&b, "%d confirmed findings, %d dropped by the checker.\n", len(agreed)+len(single), len(gone))
	default:
		fmt.Fprintf(&b, "%d findings every reviewer raised, %d raised by one.\n", len(agreed), len(single))
	}
	fmt.Fprintf(&b, "Reviewers: %s. Each reviewed on its own.\n", strings.Join(seats, ", "))
	who := func(g *panelGroup) string {
		var n []string
		for _, r := range g.reviewers {
			n = append(n, names[r])
		}
		return strings.Join(n, ", ")
	}
	list := func(gs []*panelGroup, suffix func(*panelGroup) string) {
		slices.SortStableFunc(gs, func(x, y *panelGroup) int { return severityRank(x) - severityRank(y) })
		for _, g := range gs {
			f := g.findings[0]
			where := f.File
			if f.Line > 0 {
				where += ":" + strconv.Itoa(f.Line)
			}
			fmt.Fprintf(&b, "- **%s** `%s`: %s", groupSeverity(g), where, oneLine(f.Title))
			if f.Fix != "" {
				fmt.Fprintf(&b, " → %s", oneLine(f.Fix))
			}
			fmt.Fprintf(&b, " (%s)\n", suffix(g))
		}
	}
	if p.Checker != "" {
		if len(agreed)+len(single) > 0 {
			b.WriteString("\n### Confirmed by the checker\n")
			list(append(agreed, single...), who)
		}
		if len(gone) > 0 {
			b.WriteString("\n### Disagreements: dropped by the checker\n")
			list(gone, func(g *panelGroup) string {
				for _, f := range g.findings {
					if why[f.ID] != "" {
						return who(g) + "; " + oneLine(why[f.ID])
					}
				}
				return who(g)
			})
		}
	} else {
		if len(agreed) > 0 {
			b.WriteString("\n### Raised by every reviewer\n")
			list(agreed, who)
		}
		if len(single) > 0 {
			b.WriteString("\n### Disagreements: raised by one reviewer\n")
			b.WriteString("No third model family checked these yet; read each against the diff.\n")
			list(single, func(g *panelGroup) string { return who(g) + " only" })
		}
	}
	b.WriteString("\nThe panel never approves or merges: a person decides.")
	return b.String()
}

func groupSeverity(g *panelGroup) string {
	for _, f := range g.findings {
		if f.Severity == "must-fix" {
			return "must-fix"
		}
	}
	return "suggestion"
}

func severityRank(g *panelGroup) int {
	if groupSeverity(g) == "must-fix" {
		return 0
	}
	return 1
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 300 {
		return string(r[:299]) + "…"
	}
	return s
}
