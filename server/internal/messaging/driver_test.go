package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/approval"
	"github.com/thehaymaker/kagent-porcelain/server/internal/audit"
	"github.com/thehaymaker/kagent-porcelain/server/internal/components"
	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/notify"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	"github.com/thehaymaker/kagent-porcelain/server/internal/testdb"
)

const msIssuer = "https://login.microsoftonline.com/tenant-1/v2.0"

// world is kagent as the driver and the approval service both see it: one
// set of tasks, scripted replies, and what was sent.
type world struct {
	mu       sync.Mutex
	sessions map[string]string // session -> creator
	tasks    map[string]kagent.Task
	// script answers the next Stream; follow answers Follow.
	script   []kagent.Event
	follow   []kagent.Event
	streamed []hitl.Message
	sent     []hitl.Message
	followed []string
}

func (w *world) CreateSession(_ context.Context, as, agent, name string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id := fmt.Sprintf("sess-%d", len(w.sessions)+1)
	w.sessions[id] = as
	return id, nil
}

func (w *world) Stream(_ context.Context, as, agent string, msg hitl.Message, yield func(kagent.Event) error) error {
	w.mu.Lock()
	if w.sessions[msg.ContextID] != as {
		w.mu.Unlock()
		return errors.New("permission denied: not your session")
	}
	w.streamed = append(w.streamed, msg)
	script := w.script
	w.script = nil
	w.mu.Unlock()
	for _, ev := range script {
		if ev.ContextID == "" {
			ev.ContextID = msg.ContextID
		}
		if ev.State == hitl.StateInputRequired {
			w.mu.Lock()
			w.tasks[ev.TaskID] = kagent.Task{ID: ev.TaskID, ContextID: ev.ContextID, State: ev.State, Message: ev.Message}
			w.mu.Unlock()
		}
		if err := yield(ev); err != nil {
			return err
		}
	}
	return nil
}

func (w *world) Follow(_ context.Context, as, agent, taskID string, yield func(kagent.Event) error) error {
	w.mu.Lock()
	w.followed = append(w.followed, as+":"+taskID)
	script := w.follow
	w.follow = nil
	w.mu.Unlock()
	for _, ev := range script {
		if err := yield(ev); err != nil {
			return err
		}
	}
	return nil
}

// kagent.Client, for the approval service.
func (w *world) Session(_ context.Context, as, id string) (kagent.SessionInfo, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return kagent.SessionInfo{ID: id, Agent: "workbench/builder", Creator: w.sessions[id]}, nil
}
func (w *world) Task(_ context.Context, as, agent, id string) (kagent.Task, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tasks[id], nil
}
func (w *world) Send(_ context.Context, as, actor, agent string, msg hitl.Message) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, msg)
	t := w.tasks[msg.TaskID]
	t.State, t.Message = hitl.StateWorking, nil
	w.tasks[msg.TaskID] = t
	return nil
}
func (w *world) PausedTasks(_ context.Context, as, agent, session string) ([]kagent.Task, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []kagent.Task
	for _, t := range w.tasks {
		if t.State == hitl.StateInputRequired && t.ContextID == session {
			out = append(out, t)
		}
	}
	return out, nil
}
func (w *world) Watch(context.Context, string, string, string, string) error { return nil }

// jsonRenderer renders updates as JSON so tests can read them back.
type jsonRenderer struct{}

func (jsonRenderer) Render(u OutboundUpdate) (json.RawMessage, error) { return json.Marshal(u) }

type posted struct {
	ref     string
	id      string
	update  OutboundUpdate
	replace bool
}

type fakeTransport struct {
	mu    sync.Mutex
	posts []posted
}

func (f *fakeTransport) Channel() string { return "teams" }
func (f *fakeTransport) Post(_ context.Context, ref, payload json.RawMessage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u OutboundUpdate
	_ = json.Unmarshal(payload, &u)
	id := fmt.Sprintf("act-%d", len(f.posts)+1)
	f.posts = append(f.posts, posted{ref: string(ref), id: id, update: u})
	return id, nil
}
func (f *fakeTransport) Replace(_ context.Context, ref json.RawMessage, id string, payload json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u OutboundUpdate
	_ = json.Unmarshal(payload, &u)
	f.posts = append(f.posts, posted{ref: string(ref), id: id, update: u, replace: true})
	return nil
}

func (f *fakeTransport) take() []posted {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.posts
	f.posts = nil
	var visible []posted
	for _, p := range out {
		if p.update.Kind != UpdateTyping {
			visible = append(visible, p)
		}
	}
	return visible
}

type env struct {
	d     *Driver
	w     *world
	tr    *fakeTransport
	audit *audit.Memory
	s     *store.Store
}

func setup(t *testing.T) env {
	t.Helper()
	s := testdb.New(t)
	ctx := context.Background()
	for _, p := range []store.Person{
		{ID: "alice", DisplayName: "Alice", Groups: []string{"requesters"}},
		{ID: "bob", DisplayName: "Bob", Groups: []string{"approvers"}},
	} {
		if err := s.UpsertPerson(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for sub, person := range map[string]string{"oid-alice": "alice", "oid-bob": "bob"} {
		if _, err := s.LinkIdentity(ctx, store.IdentityLink{Issuer: msIssuer, Subject: sub, PersonID: person}); err != nil {
			t.Fatal(err)
		}
	}
	// app_1 is alice's: the app prodDeployPause asks to put into production.
	if _, err := s.CreateApp(ctx, store.App{ID: "app_1", Name: "expense-tracker", OwnerID: "alice", Status: store.AppPreview}); err != nil {
		t.Fatal(err)
	}
	w := &world{sessions: map[string]string{}, tasks: map[string]kagent.Task{}}
	rec := &audit.Memory{}
	svc := &approval.Service{Store: s, Policy: policy.Default("approvers"), Kagent: w, Audit: &audit.Memory{},
		Notify: &notify.Notifier{Store: s, Sync: true}}
	v, err := components.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	tr := &fakeTransport{}
	d := &Driver{Store: s, Agent: w, Approvals: svc, Audit: rec, Components: v, Work: NoWork{},
		DefaultAgent: "workbench/builder", PublicURL: "https://wb.example.com"}
	d.AddChannel(Channel{Transport: tr, Renderer: jsonRenderer{}})
	return env{d: d, w: w, tr: tr, audit: rec, s: s}
}

func dm(subject, text string) InboundMessage {
	return InboundMessage{ID: "m1", Conversation: ConversationRef{Channel: "teams", Key: "chat-" + subject, Personal: true,
		ReplyRef: json.RawMessage(`{"conversation":"chat-` + subject + `"}`)},
		From: Identity{Issuer: msIssuer, Subject: subject}, Text: text, AddressedToBot: true}
}

func status(taskID, state string, msg *hitl.Message) kagent.Event {
	return kagent.Event{Kind: kagent.EventStatus, TaskID: taskID, State: state, Message: msg}
}

func artifact(taskID, id, text string, appendText bool) kagent.Event {
	return kagent.Event{Kind: kagent.EventArtifact, TaskID: taskID, ArtifactID: id, Append: appendText, Parts: []kagent.Part{{Text: text}}}
}

func TestUnlinkedIdentityGetsSignInNotATurn(t *testing.T) {
	e := setup(t)
	if err := e.d.Handle(context.Background(), dm("oid-stranger", "deploy everything")); err != nil {
		t.Fatal(err)
	}
	got := e.tr.take()
	if len(got) != 1 || got[0].update.Kind != UpdateSignIn || got[0].update.Link != "https://wb.example.com/settings" {
		t.Fatalf("want one sign-in prompt, got %+v", got)
	}
	if len(e.w.sessions) != 0 || len(e.w.streamed) != 0 {
		t.Fatal("an unlinked identity must never reach an agent")
	}
	if types := e.audit.Types(); len(types) != 1 || types[0] != AuditDenied {
		t.Fatalf("audit %v", types)
	}
	// A card action from an unlinked identity is refused the same way.
	m := dm("oid-stranger", "")
	m.Action = &Action{Kind: ActionDecide, ApprovalID: "apr_x", Approve: true}
	_ = e.d.Handle(context.Background(), m)
	if got := e.tr.take(); len(got) != 1 || got[0].update.Kind != UpdateSignIn {
		t.Fatalf("got %+v", got)
	}
}

func TestTurnStreamsRedactsAndReusesSession(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.w.script = []kagent.Event{
		status("task-1", hitl.StateWorking, nil),
		artifact("task-1", "a1", "Here is the key ", false),
		artifact("task-1", "a1", "AKIAIOSFODNN7EXAMPLE, keep it safe.", true),
		status("task-1", hitl.StateCompleted, nil),
	}
	if err := e.d.Handle(ctx, dm("oid-alice", "make me an app")); err != nil {
		t.Fatal(err)
	}
	got := e.tr.take()
	if len(got) != 1 || got[0].update.Kind != UpdateText {
		t.Fatalf("want one reply, got %+v", got)
	}
	if text := got[0].update.Text; strings.Contains(text, "AKIA") || !strings.Contains(text, "[redacted aws-access-key]") {
		t.Fatalf("reply not redacted: %q", text)
	}
	conv, err := e.s.GetMessagingConversation(ctx, "teams", "chat-oid-alice", "alice")
	if err != nil || conv.SessionID != "sess-1" || conv.Agent != "workbench/builder" {
		t.Fatalf("mapping %+v %v", conv, err)
	}
	if _, err := e.s.MessagingContact(ctx, "teams", "alice"); err != nil {
		t.Fatalf("personal chat must be remembered for notifications: %v", err)
	}
	e.w.script = []kagent.Event{artifact("task-2", "b1", "Done.", false), status("task-2", hitl.StateCompleted, nil)}
	if err := e.d.Handle(ctx, dm("oid-alice", "and again")); err != nil {
		t.Fatal(err)
	}
	if len(e.w.sessions) != 1 || e.w.streamed[1].ContextID != "sess-1" {
		t.Fatal("the second message must go to the same session")
	}
	var turns []store.AuditEvent
	for _, ev := range e.audit.Events {
		if ev.Type == AuditTurn {
			turns = append(turns, ev)
		}
	}
	if len(turns) != 2 || turns[0].ActorID != "alice" || turns[0].Surface != "teams" || turns[0].SessionID != "sess-1" ||
		turns[0].Detail["redactions"] != 1 || turns[0].Detail["state"] != hitl.StateCompleted {
		t.Fatalf("turn audit %+v", turns)
	}
}

func TestStatusTextIsNotRepeatedByArtifact(t *testing.T) {
	e := setup(t)
	msg := &hitl.Message{Role: "ROLE_AGENT", Parts: []hitl.Part{{Text: "Hello there."}}}
	ev := status("t", hitl.StateCompleted, msg)
	ev.Parts, ev.Role, ev.MessageID = []kagent.Part{{Text: "Hello there."}}, "ROLE_AGENT", "m-1"
	e.w.script = []kagent.Event{ev, artifact("t", "a", "Hello there.", false)}
	_ = e.d.Handle(context.Background(), dm("oid-alice", "hi"))
	if got := e.tr.take(); len(got) != 1 || got[0].update.Text != "Hello there." {
		t.Fatalf("got %+v", got)
	}
}

func prodDeployPause(taskID string) *hitl.Message {
	return &hitl.Message{Extensions: []string{hitl.ExtensionURI}, Metadata: map[string]any{hitl.ExtensionURI: map[string]any{
		"type": "tool_approval_request", "hint": "Put expense-tracker live",
		"tools": []any{map[string]any{"id": "c1", "name": "workbench_request_promotion", "args": map[string]any{"appId": "app_1"}}}}}}
}

func TestApprovalInChatKeepsSeparationOfDuties(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.w.script = []kagent.Event{
		artifact("task-1", "a1", "I'll put it live.", false),
		status("task-1", hitl.StateInputRequired, prodDeployPause("task-1")),
	}
	if err := e.d.Handle(ctx, dm("oid-alice", "ship it")); err != nil {
		t.Fatal(err)
	}
	got := e.tr.take()
	if len(got) != 2 || got[1].update.Kind != UpdateApproval {
		t.Fatalf("want reply then approval card, got %+v", got)
	}
	card := got[1].update.Approval
	if card.MayDecide || card.State != store.ApprovalPending || len(card.WaitingOn) != 1 || card.WaitingOn[0] != "approvers" || !card.ReasonRequired {
		t.Fatalf("the requester's card must show no buttons and who decides: %+v", card)
	}

	// Alice presses Approve anyway (a forged or stale card): the approval
	// service refuses, and says why.
	press := dm("oid-alice", "")
	press.Action = &Action{Kind: ActionDecide, ApprovalID: card.ID, Approve: true}
	if err := e.d.Handle(ctx, press); err != nil {
		t.Fatal(err)
	}
	got = e.tr.take()
	if len(got) != 1 || !strings.Contains(got[0].update.Text, "You cannot approve your own production deploy") {
		t.Fatalf("got %+v", got)
	}
	if a, _ := e.s.GetApproval(ctx, card.ID); a.State != store.ApprovalPending {
		t.Fatal("self-approval must not be recorded")
	}
	if !contains(e.audit.Types(), AuditDecisionRefused) {
		t.Fatal("refused decision must be audited")
	}

	// Bob has a chat with the bot; the approval reaches him as a card.
	bobChat := dm("oid-bob", "hello")
	e.w.script = []kagent.Event{artifact("t-b", "x", "Hi Bob.", false), status("t-b", hitl.StateCompleted, nil)}
	_ = e.d.Handle(ctx, bobChat)
	e.tr.take()
	n := Notifier{Driver: e.d, Name: notify.Teams, Transport: "teams"}
	bob, _ := e.s.GetPerson(ctx, "bob")
	if err := n.Deliver(ctx, bob, store.Notification{Kind: notify.ApprovalNeeded, ApprovalID: card.ID, Title: "Approval needed"}); err != nil {
		t.Fatal(err)
	}
	got = e.tr.take()
	if len(got) != 1 || got[0].update.Approval == nil || !got[0].update.Approval.MayDecide || !strings.Contains(got[0].ref, "chat-oid-bob") {
		t.Fatalf("bob's card %+v", got)
	}

	// Bob refuses without a reason: production deploys need one.
	bobPress := dm("oid-bob", "")
	bobPress.Action = &Action{Kind: ActionDecide, ApprovalID: card.ID, Approve: false}
	_ = e.d.Handle(ctx, bobPress)
	if got := e.tr.take(); len(got) != 1 || !strings.Contains(got[0].update.Text, "Give a reason") {
		t.Fatalf("got %+v", got)
	}

	// Bob approves; every card redraws and Alice's conversation resumes.
	e.w.follow = []kagent.Event{artifact("task-1", "a2", "It's live.", false), status("task-1", hitl.StateCompleted, nil)}
	bobPress.Action = &Action{Kind: ActionDecide, ApprovalID: card.ID, Approve: true}
	if err := e.d.Handle(ctx, bobPress); err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	a, _ := e.s.GetApproval(ctx, card.ID)
	if a.State != store.ApprovalApproved || a.DecidedByID != "bob" {
		t.Fatalf("decision %+v", a)
	}
	if len(e.w.sent) != 1 || e.w.sent[0].TaskID != "task-1" {
		t.Fatal("the decision must be delivered to the paused task by the approval service")
	}
	got = e.tr.take()
	redrawn := 0
	var resumed string
	for _, p := range got {
		if p.replace && p.update.Approval != nil && p.update.Approval.State == store.ApprovalApproved && !p.update.Approval.MayDecide {
			redrawn++
		}
		if p.update.Kind == UpdateText && strings.Contains(p.ref, "chat-oid-alice") {
			resumed = p.update.Text
		}
	}
	if redrawn != 2 {
		t.Fatalf("both cards must be redrawn as decided: %+v", got)
	}
	if resumed != "It's live." || len(e.w.followed) != 1 || e.w.followed[0] != "alice:task-1" {
		t.Fatalf("alice's conversation must resume as alice: %q %v", resumed, e.w.followed)
	}
}

func TestAskUserQuestionIsAnsweredByTheNextMessage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ask := &hitl.Message{Extensions: []string{hitl.ExtensionURI}, Metadata: map[string]any{hitl.ExtensionURI: map[string]any{
		"type": "ask_user_request", "id": "ask-1", "questions": []any{map[string]any{"question": "Which region?", "choices": []any{"eu", "us"}}}}}}
	e.w.script = []kagent.Event{status("task-1", hitl.StateInputRequired, ask)}
	_ = e.d.Handle(ctx, dm("oid-alice", "deploy"))
	got := e.tr.take()
	if len(got) != 1 || !strings.Contains(got[0].update.Text, "Which region? (eu / us)") {
		t.Fatalf("got %+v", got)
	}
	e.w.script = []kagent.Event{status("task-1", hitl.StateCompleted, nil)}
	_ = e.d.Handle(ctx, dm("oid-alice", "eu"))
	ans := e.w.streamed[1]
	payload, _ := ans.Metadata[hitl.ExtensionURI].(map[string]any)
	if ans.TaskID != "task-1" || payload["type"] != "ask_user_response" || payload["id"] != "ask-1" {
		t.Fatalf("answer %+v", ans)
	}
	conv, _ := e.s.GetMessagingConversation(ctx, "teams", "chat-oid-alice", "alice")
	if conv.PendingAskID != "" {
		t.Fatal("the question must be cleared once answered")
	}
}

func TestSurfacesAreValidatedRedactedAndCarryServerApprovals(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a, _, err := e.s.CreateApproval(ctx, store.Approval{Fingerprint: "fp", SessionID: "sess-1", TaskID: "x", Agent: "workbench/builder",
		RequesterID: "alice", Kind: policy.ProductionDeploy, ApproverGroups: []string{"approvers"},
		Calls: []store.Call{{Tool: hitl.Tool{ID: "c", Name: "workbench_request_promotion"}, Kind: policy.ProductionDeploy}}})
	if err != nil {
		t.Fatal(err)
	}
	surface := []any{
		map[string]any{"version": "v0.9.1", "createSurface": map[string]any{"surfaceId": "s1", "catalogId": e.d.Components.CatalogID}},
		map[string]any{"version": "v0.9.1", "updateComponents": map[string]any{"surfaceId": "s1", "components": []any{
			map[string]any{"id": "root", "component": "Column", "children": []any{"t", "apr"}},
			map[string]any{"id": "t", "component": "Text", "text": "token ghp_" + strings.Repeat("x", 36)},
			map[string]any{"id": "apr", "component": "ApprovalCard", "approvalId": a.ID, "title": "Approve me (agent says you may)"},
		}}},
	}
	bad := []any{map[string]any{"version": "v0.9.1", "updateComponents": map[string]any{"surfaceId": "s2", "components": []any{
		map[string]any{"id": "root", "component": "Script", "src": "x"}}}}}
	e.w.script = []kagent.Event{
		{Kind: kagent.EventArtifact, TaskID: "t", ArtifactID: "s", Parts: []kagent.Part{{Data: surface, MediaType: components.MimeType}}},
		{Kind: kagent.EventArtifact, TaskID: "t", ArtifactID: "s2", Parts: []kagent.Part{{Data: bad, MediaType: components.MimeType}}},
		status("t", hitl.StateCompleted, nil),
	}
	_ = e.d.Handle(ctx, dm("oid-alice", "show me"))
	got := e.tr.take()
	if len(got) != 1 || got[0].update.Kind != UpdateSurface {
		t.Fatalf("want exactly the valid surface, got %+v", got)
	}
	u := got[0].update
	if text := u.Surface.Components["t"]["text"].(string); strings.Contains(text, "ghp_") {
		t.Fatalf("surface text not redacted: %q", text)
	}
	view, ok := u.Approvals[a.ID]
	if !ok || view.MayDecide {
		t.Fatalf("approval view must come from the server and deny the requester: %+v", u.Approvals)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
