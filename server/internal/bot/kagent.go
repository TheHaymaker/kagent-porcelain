package bot

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	kagentv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/thehaymaker/kagent-porcelain/server/internal/hitl"
	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Kagent starts bot sessions and keeps bot schedules through kagent's own
// API on loopback, with delegation tokens for the bot's owner, so every
// call passes kagent's authorization exactly as the owner's would. It
// implements SessionStarter and Schedules.
type Kagent struct {
	base   string
	minter kagent.Minter
	conn   *grpc.ClientConn

	mu      sync.Mutex
	clients map[string]*a2aclient.Client
}

// DialKagent prepares a loopback client. addr is host:port of kagent's API.
func DialKagent(addr string, minter kagent.Minter) (*Kagent, error) {
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &Kagent{base: "http://" + addr, minter: minter, conn: conn, clients: map[string]*a2aclient.Client{}}, nil
}

// Close releases the connection.
func (k *Kagent) Close() error { return k.conn.Close() }

type bearer struct{ token string }

func (b bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + b.token}, nil
}
func (bearer) RequireTransportSecurity() bool { return false }

func (k *Kagent) creds(principal, actor, purpose string) grpc.CallOption {
	return grpc.PerRPCCredentials(bearer{k.minter.Mint(principal, actor, purpose)})
}

func agentRef(agent string) (*kagentv1.ResourceReference, error) {
	ns, name, ok := strings.Cut(agent, "/")
	if !ok || ns == "" || name == "" {
		return nil, fmt.Errorf("agent %q is not namespace/name", agent)
	}
	return &kagentv1.ResourceReference{Namespace: ns, Name: name}, nil
}

type tokenKey struct{}

type interceptor struct {
	a2aclient.PassthroughInterceptor
}

func (interceptor) Before(ctx context.Context, req *a2aclient.Request) (context.Context, any, error) {
	if tok, ok := ctx.Value(tokenKey{}).(string); ok {
		req.ServiceParams.Append("Authorization", "Bearer "+tok)
	}
	req.ServiceParams.Append(hitl.ExtensionHeader, hitl.ExtensionURI)
	return ctx, nil, nil
}

func (k *Kagent) a2a(ctx context.Context, agent string) (*a2aclient.Client, error) {
	ref, err := agentRef(agent)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if c, ok := k.clients[agent]; ok {
		return c, nil
	}
	endpoint := a2a.NewAgentInterface(k.base+"/agents/"+ref.Namespace+"/"+ref.Name, a2a.TransportProtocolJSONRPC)
	endpoint.Tenant = agent
	c, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{endpoint}, a2aclient.WithCallInterceptors(interceptor{}))
	if err != nil {
		return nil, err
	}
	k.clients[agent] = c
	return c, nil
}

// Start implements SessionStarter: it creates a session when the spec has
// none, then sends the prompt into it without waiting for the answer.
func (k *Kagent) Start(ctx context.Context, s StartSpec) (Started, error) {
	ref, err := agentRef(s.Agent)
	if err != nil {
		return Started{}, err
	}
	sessionID := s.SessionID
	if sessionID == "" {
		resp, err := kagentv1.NewSessionServiceClient(k.conn).CreateSession(ctx, &kagentv1.CreateSessionRequest{
			Agent: ref, RequestId: store.NewID("req"), Name: s.Name}, k.creds(s.Principal, s.Actor, "bot-session"))
		if err != nil {
			return Started{}, fmt.Errorf("create session: %w", err)
		}
		sessionID = resp.GetSession().GetId()
	}
	c, err := k.a2a(ctx, s.Agent)
	if err != nil {
		return Started{}, err
	}
	ctx = context.WithValue(ctx, tokenKey{}, k.minter.Mint(s.Principal, s.Actor, "bot-run"))
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(s.Prompt))
	msg.ContextID = sessionID
	msg.Metadata = map[string]any{"workbench.actor": s.Actor}
	res, err := c.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg, Config: &a2a.SendMessageConfig{ReturnImmediately: true}})
	if err != nil {
		return Started{SessionID: sessionID}, fmt.Errorf("send to session: %w", err)
	}
	out := Started{SessionID: sessionID}
	if t, ok := res.(*a2a.Task); ok {
		out.TaskID = string(t.ID)
	}
	return out, nil
}

// Apply implements Schedules.
func (k *Kagent) Apply(ctx context.Context, owner, agent string, sch store.BotSchedule, paused bool) (string, error) {
	svc := kagentv1.NewScheduledRunServiceClient(k.conn)
	creds := k.creds(owner, "", "bot-schedule")
	cfg := &kagentv1.ScheduledRunConfig{Name: sch.Name, Schedule: sch.Cron, TimeZone: sch.TimeZone, Prompt: sch.Prompt, Paused: paused}
	if sch.ScheduledRunID != "" {
		got, err := svc.GetScheduledRun(ctx, &kagentv1.GetScheduledRunRequest{ScheduledRunId: sch.ScheduledRunID}, creds)
		if err == nil {
			_, err = svc.UpdateScheduledRun(ctx, &kagentv1.UpdateScheduledRunRequest{ScheduledRunId: sch.ScheduledRunID,
				Etag: got.GetScheduledRun().GetEtag(), Config: cfg}, creds)
			return sch.ScheduledRunID, err
		}
		if status.Code(err) != codes.NotFound {
			return "", err
		}
	}
	ref, err := agentRef(agent)
	if err != nil {
		return "", err
	}
	resp, err := svc.CreateScheduledRun(ctx, &kagentv1.CreateScheduledRunRequest{Agent: ref, RequestId: store.NewID("req"), Config: cfg}, creds)
	if err != nil {
		return "", err
	}
	return resp.GetScheduledRun().GetId(), nil
}

// Delete implements Schedules. A schedule already gone is not an error.
func (k *Kagent) Delete(ctx context.Context, owner, id string) error {
	_, err := kagentv1.NewScheduledRunServiceClient(k.conn).DeleteScheduledRun(ctx,
		&kagentv1.DeleteScheduledRunRequest{ScheduledRunId: id}, k.creds(owner, "", "bot-schedule"))
	if status.Code(err) == codes.NotFound {
		return nil
	}
	return err
}

var executionOutcome = map[kagentv1.ScheduledRunExecutionState]string{
	kagentv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_PENDING:   store.RunRunning,
	kagentv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_RUNNING:   store.RunRunning,
	kagentv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_SUCCEEDED: store.RunSucceeded,
	kagentv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_FAILED:    store.RunFailed,
	kagentv1.ScheduledRunExecutionState_SCHEDULED_RUN_EXECUTION_STATE_TIMED_OUT: store.RunTimedOut,
}

// Executions implements Schedules: the newest page of a schedule's runs.
func (k *Kagent) Executions(ctx context.Context, owner, id string) ([]Execution, error) {
	resp, err := kagentv1.NewScheduledRunServiceClient(k.conn).ListScheduledRunExecutions(ctx,
		&kagentv1.ListScheduledRunExecutionsRequest{ScheduledRunId: id, Page: &kagentv1.PageRequest{Limit: 50}}, k.creds(owner, "", "bot-schedule"))
	if err != nil {
		return nil, err
	}
	out := make([]Execution, 0, len(resp.GetExecutions()))
	for _, e := range resp.GetExecutions() {
		x := Execution{ID: e.GetId(), SessionID: e.GetSessionId(), TaskID: e.GetTaskId(), Outcome: executionOutcome[e.GetState()],
			StartedAt: e.GetCreatedAt().AsTime()}
		if x.Outcome == "" {
			x.Outcome = store.RunRunning
		}
		if e.GetCompletedAt() != nil {
			at := e.GetCompletedAt().AsTime()
			x.CompletedAt = &at
		}
		out = append(out, x)
	}
	return out, nil
}
