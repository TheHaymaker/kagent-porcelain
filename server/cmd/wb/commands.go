package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	workbenchv1 "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
)

// The commands below only translate flags into requests and responses into
// tables. Who may see or decide what is the server's business: a refused
// call comes back as PermissionDenied and is reported as such.

func (a *app) approvalsList(ctx context.Context, args []string) error {
	fs := a.flags("approvals list")
	view := fs.String("view", "to-decide", "to-decide, mine (my requests) or decided (by me)")
	limit := fs.Int("limit", 50, "most approvals to list")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	v, ok := map[string]workbenchv1.InboxView{
		"to-decide": workbenchv1.InboxView_INBOX_VIEW_TO_DECIDE,
		"mine":      workbenchv1.InboxView_INBOX_VIEW_MY_REQUESTS,
		"decided":   workbenchv1.InboxView_INBOX_VIEW_DECIDED_BY_ME,
	}[*view]
	if !ok {
		return fmt.Errorf("--view must be to-decide, mine or decided, not %q", *view)
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewApprovalServiceClient(c).ListInbox(ctx, &workbenchv1.ListInboxRequest{
		View: v, Page: &workbenchv1.PageRequest{PageSize: int32(*limit)}})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	if len(resp.GetApprovals()) == 0 {
		fmt.Fprintln(a.stdout, "No approvals.")
		return nil
	}
	rows := make([][]string, 0, len(resp.GetApprovals()))
	for _, ap := range resp.GetApprovals() {
		rows = append(rows, []string{ap.GetId(), enumLabel(ap.GetState().String(), "APPROVAL_STATE_"),
			enumLabel(ap.GetKind().String(), "ACTION_KIND_"), personLabel(ap.GetRequester()), ts(ap.GetCreatedAt()), approvalSummary(ap)})
	}
	return a.table([]string{"ID", "STATE", "KIND", "REQUESTER", "CREATED", "WHAT"}, rows)
}

func approvalSummary(ap *workbenchv1.Approval) string {
	if ap.GetHint() != "" {
		return ap.GetHint()
	}
	names := make([]string, 0, len(ap.GetCalls()))
	for _, c := range ap.GetCalls() {
		names = append(names, c.GetName())
	}
	return strings.Join(names, ", ")
}

func (a *app) approvalsShow(ctx context.Context, args []string) error {
	fs := a.flags("approvals show")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: wb approvals show ID")
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewApprovalServiceClient(c).GetApproval(ctx, &workbenchv1.GetApprovalRequest{Id: pos[0]})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	return a.showApproval(resp.GetApproval())
}

func (a *app) showApproval(ap *workbenchv1.Approval) error {
	approvers := append([]string{}, ap.GetApproverGroups()...)
	for _, p := range ap.GetApprovers() {
		approvers = append(approvers, personLabel(p))
	}
	mayDecide := "no"
	if ap.GetCallerMayDecide() {
		mayDecide = "yes"
	}
	if err := a.kv(
		"Approval", ap.GetId(),
		"State", enumLabel(ap.GetState().String(), "APPROVAL_STATE_"),
		"Kind", enumLabel(ap.GetKind().String(), "ACTION_KIND_"),
		"Hint", ap.GetHint(),
		"Requester", personLabel(ap.GetRequester()),
		"Agent", ap.GetAgent(),
		"Conversation", ap.GetSessionId(),
		"App", ap.GetAppId(),
		"Approvers", strings.Join(approvers, ", "),
		"You may decide", mayDecide,
		"Created", ts(ap.GetCreatedAt()),
		"Decided by", personLabel(ap.GetDecidedBy()),
		"Decided", ts(ap.GetDecidedAt()),
		"Reason", ap.GetReason(),
	); err != nil {
		return err
	}
	for _, call := range ap.GetCalls() {
		args := "{}"
		if call.GetArgs() != nil {
			if b, err := marshalJSON(call.GetArgs(), true); err == nil {
				args = string(b)
			}
		}
		fmt.Fprintf(a.stdout, "\nCall %s: %s\n%s\n", call.GetId(), call.GetName(), indent(args, "  "))
	}
	return nil
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

func (a *app) approvalsApprove(ctx context.Context, args []string) error {
	return a.decide(ctx, "approve", args, true)
}

func (a *app) approvalsRefuse(ctx context.Context, args []string) error {
	return a.decide(ctx, "refuse", args, false)
}

func (a *app) decide(ctx context.Context, verb string, args []string, approved bool) error {
	fs := a.flags("approvals " + verb)
	reason := fs.String("reason", "", "why; required to refuse, and shown to the requester")
	remember := fs.String("remember", "once", "once, conversation or always (always-ask kinds accept only once)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: wb approvals %s ID [--reason TEXT]", verb)
	}
	if !approved && strings.TrimSpace(*reason) == "" {
		return errors.New("a refusal needs --reason, so the requester knows what to change")
	}
	scope, ok := map[string]workbenchv1.RememberScope{
		"once":         workbenchv1.RememberScope_REMEMBER_SCOPE_ONCE,
		"conversation": workbenchv1.RememberScope_REMEMBER_SCOPE_CONVERSATION,
		"always":       workbenchv1.RememberScope_REMEMBER_SCOPE_ALWAYS,
	}[*remember]
	if !ok {
		return fmt.Errorf("--remember must be once, conversation or always, not %q", *remember)
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewApprovalServiceClient(c).Decide(ctx, &workbenchv1.DecideRequest{
		ApprovalId: pos[0], Approved: approved, Reason: *reason, Remember: scope})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	fmt.Fprintf(a.stdout, "Approval %s is now %s.\n", resp.GetApproval().GetId(), enumLabel(resp.GetApproval().GetState().String(), "APPROVAL_STATE_"))
	return nil
}

func (a *app) appsList(ctx context.Context, args []string) error {
	fs := a.flags("apps list")
	mine := fs.Bool("mine", false, "only apps you own")
	statusFlag := fs.String("status", "", "building, preview, live, failed or archived")
	query := fs.String("query", "", "search text")
	limit := fs.Int("limit", 50, "most apps to list")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	var st workbenchv1.AppStatus
	if *statusFlag != "" {
		v, ok := workbenchv1.AppStatus_value["APP_STATUS_"+strings.ToUpper(*statusFlag)]
		if !ok {
			return fmt.Errorf("unknown --status %q", *statusFlag)
		}
		st = workbenchv1.AppStatus(v)
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewAppServiceClient(c).ListApps(ctx, &workbenchv1.ListAppsRequest{
		Mine: *mine, Status: st, Query: *query, Page: &workbenchv1.PageRequest{PageSize: int32(*limit)}})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	if len(resp.GetApps()) == 0 {
		fmt.Fprintln(a.stdout, "No apps.")
		return nil
	}
	rows := make([][]string, 0, len(resp.GetApps()))
	for _, ap := range resp.GetApps() {
		rows = append(rows, []string{ap.GetId(), ap.GetName(), enumLabel(ap.GetStatus().String(), "APP_STATUS_"),
			personLabel(ap.GetOwner()), cents(ap.GetCostCentsMtd()), ts(ap.GetUpdatedAt())})
	}
	return a.table([]string{"ID", "NAME", "STATUS", "OWNER", "COST MTD", "UPDATED"}, rows)
}

func (a *app) appsShow(ctx context.Context, args []string) error {
	pos, err := parse(a.flags("apps show"), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: wb apps show ID")
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewAppServiceClient(c).GetApp(ctx, &workbenchv1.GetAppRequest{Id: pos[0]})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	ap := resp.GetApp()
	if err := a.kv(
		"App", ap.GetId(),
		"Name", ap.GetName(),
		"Description", ap.GetDescription(),
		"Status", enumLabel(ap.GetStatus().String(), "APP_STATUS_"),
		"Owner", personLabel(ap.GetOwner()),
		"Repository", ap.GetRepositoryUrl(),
		"Scaffold", ap.GetScaffold(),
		"Conversation", ap.GetSessionId(),
		"Agent", ap.GetAgent(),
		"Cost this month", cents(ap.GetCostCentsMtd()),
		"Pending approval", ap.GetPendingApprovalId(),
		"Created", ts(ap.GetCreatedAt()),
		"Updated", ts(ap.GetUpdatedAt()),
	); err != nil {
		return err
	}
	if len(ap.GetEnvironments()) == 0 {
		return nil
	}
	fmt.Fprintln(a.stdout)
	rows := make([][]string, 0, len(ap.GetEnvironments()))
	for _, e := range ap.GetEnvironments() {
		rows = append(rows, []string{enumLabel(e.GetName().String(), "ENVIRONMENT_NAME_"), e.GetUrl(), e.GetRevision(), ts(e.GetUpdatedAt())})
	}
	return a.table([]string{"ENVIRONMENT", "URL", "REVISION", "UPDATED"}, rows)
}

func (a *app) auditList(ctx context.Context, args []string) error {
	fs := a.flags("audit list")
	session := fs.String("session", "", "conversation ID")
	appID := fs.String("app", "", "app ID")
	actor := fs.String("actor", "", "actor principal ID")
	typ := fs.String("type", "", "event type prefix, e.g. approval.")
	surface := fs.String("surface", "", "where acts came from: web, mobile, teams, mcp, wb, webhook, schedule, handoff or system; several with commas")
	since := fs.String("since", "", "a duration back (24h, 7d) or an RFC 3339 time")
	until := fs.String("until", "", "a duration back or an RFC 3339 time")
	limit := fs.Int("limit", 50, "most events to list")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	now := a.now()
	s, err := parseTime(*since, now)
	if err != nil {
		return err
	}
	u, err := parseTime(*until, now)
	if err != nil {
		return err
	}
	var surfaces []string
	for _, sf := range strings.Split(*surface, ",") {
		if sf = strings.TrimSpace(sf); sf != "" {
			surfaces = append(surfaces, sf)
		}
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewAuditServiceClient(c).ListAuditEvents(ctx, &workbenchv1.ListAuditEventsRequest{
		SessionId: *session, AppId: *appID, ActorId: *actor, TypePrefix: *typ, Since: s, Until: u, Surfaces: surfaces,
		Page: &workbenchv1.PageRequest{PageSize: int32(*limit)}})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	if len(resp.GetEvents()) == 0 {
		fmt.Fprintln(a.stdout, "No events.")
		return nil
	}
	rows := make([][]string, 0, len(resp.GetEvents()))
	for _, e := range resp.GetEvents() {
		actor := personLabel(e.GetActor())
		if b := e.GetOnBehalfOf(); b != nil {
			actor += " for " + personLabel(b)
		}
		rows = append(rows, []string{ts(e.GetTime()), e.GetType(), actor, e.GetSurface(), e.GetSummary()})
	}
	return a.table([]string{"TIME", "TYPE", "ACTOR", "SURFACE", "SUMMARY"}, rows)
}

func (a *app) usageSummary(ctx context.Context, args []string) error {
	fs := a.flags("usage summary")
	since := fs.String("since", "720h", "a duration back (720h, 30d) or an RFC 3339 time")
	until := fs.String("until", "", "a duration back or an RFC 3339 time")
	by := fs.String("by", "model", "person, app, model or day")
	mine := fs.Bool("mine", false, "only your own usage")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	g, ok := workbenchv1.UsageGroupBy_value["USAGE_GROUP_BY_"+strings.ToUpper(*by)]
	if !ok {
		return fmt.Errorf("--by must be person, app, model or day, not %q", *by)
	}
	now := a.now()
	s, err := parseTime(*since, now)
	if err != nil {
		return err
	}
	u, err := parseTime(*until, now)
	if err != nil {
		return err
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewUsageServiceClient(c).GetUsageSummary(ctx, &workbenchv1.GetUsageSummaryRequest{
		Since: s, Until: u, GroupBy: workbenchv1.UsageGroupBy(g), Mine: *mine})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	rows := make([][]string, 0, len(resp.GetLines())+1)
	for _, l := range resp.GetLines() {
		rows = append(rows, []string{l.GetKey(), strconv.FormatInt(l.GetInputTokens(), 10), strconv.FormatInt(l.GetOutputTokens(), 10), cents(l.GetCostCents())})
	}
	rows = append(rows, []string{"TOTAL", "", "", cents(resp.GetTotalCostCents())})
	return a.table([]string{strings.ToUpper(*by), "INPUT TOKENS", "OUTPUT TOKENS", "COST"}, rows)
}
