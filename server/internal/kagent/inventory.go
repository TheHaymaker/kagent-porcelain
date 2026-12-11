package kagent

import (
	"context"
	"strings"

	kagentv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// AgentState is what Workbench needs to know about a kagent Agent.
type AgentState struct {
	Found bool
	// Ready is the Agent's Ready condition.
	Ready bool
	// Reason is the Ready condition's message or reason when it is not
	// ready, as kagent wrote it.
	Reason string
}

// ToolServerRef is a tool server kagent knows, such as a RemoteMCPServer.
type ToolServerRef struct {
	Namespace string
	Name      string
	// GroupKind is kagent's, such as RemoteMCPServer.kagent.dev.
	GroupKind string
}

func (l *Loopback) readCreds(as string) grpc.CallOption {
	return grpc.PerRPCCredentials(bearer{l.minter.Mint(as, "", "read-inventory")})
}

// Agent reads an Agent's state as asPrincipal. A missing Agent is not an
// error: Found is false.
func (l *Loopback) Agent(ctx context.Context, as, namespace, name string) (AgentState, error) {
	resp, err := kagentv1.NewAgentServiceClient(l.conn).GetAgent(ctx,
		&kagentv1.GetAgentRequest{Ref: &kagentv1.ResourceReference{Namespace: namespace, Name: name}}, l.readCreds(as))
	if status.Code(err) == codes.NotFound {
		return AgentState{}, nil
	}
	if err != nil {
		return AgentState{}, err
	}
	return agentState(resp.GetAgent().GetResource().GetValue().AsMap()), nil
}

// agentState reads the Ready condition from an Agent CR.
func agentState(obj map[string]any) AgentState {
	st := AgentState{Found: true, Reason: "kagent has not reported it ready yet"}
	s, _ := obj["status"].(map[string]any)
	conds, _ := s["conditions"].([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] != "Ready" {
			continue
		}
		if m["status"] == "True" {
			return AgentState{Found: true, Ready: true}
		}
		if msg, _ := m["message"].(string); strings.TrimSpace(msg) != "" {
			st.Reason = msg
		} else if r, _ := m["reason"].(string); r != "" {
			st.Reason = r
		}
	}
	return st
}

// Harnesses lists the names of the Harnesses in a namespace, as asPrincipal.
func (l *Loopback) Harnesses(ctx context.Context, as, namespace string) ([]string, error) {
	resp, err := kagentv1.NewHarnessServiceClient(l.conn).ListHarnesses(ctx, &kagentv1.ListHarnessesRequest{Namespace: namespace}, l.readCreds(as))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, h := range resp.GetHarnesses() {
		if ns := h.GetRef().GetNamespace(); ns == "" || ns == namespace {
			out = append(out, h.GetRef().GetName())
		}
	}
	return out, nil
}

// ToolServers lists the tool servers kagent has discovered and asPrincipal
// may see.
func (l *Loopback) ToolServers(ctx context.Context, as string) ([]ToolServerRef, error) {
	resp, err := kagentv1.NewToolServiceClient(l.conn).ListToolServers(ctx, &kagentv1.ListToolServersRequest{}, l.readCreds(as))
	if err != nil {
		return nil, err
	}
	out := make([]ToolServerRef, 0, len(resp.GetToolServers()))
	for _, s := range resp.GetToolServers() {
		ns, name, ok := strings.Cut(s.GetRef(), "/")
		if !ok {
			continue
		}
		out = append(out, ToolServerRef{Namespace: ns, Name: name, GroupKind: s.GetGroupKind()})
	}
	return out, nil
}
