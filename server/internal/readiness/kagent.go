package readiness

import (
	"context"

	"github.com/thehaymaker/kagent-porcelain/server/internal/kagent"
)

// Inventory is the part of kagent the checks read; *kagent.Loopback
// implements it.
type Inventory interface {
	Agent(ctx context.Context, as, namespace, name string) (kagent.AgentState, error)
	Harnesses(ctx context.Context, as, namespace string) ([]string, error)
	ToolServers(ctx context.Context, as string) ([]kagent.ToolServerRef, error)
}

// KagentCluster reads kagent through its own API as one principal: the
// server's system principal, since a check reads objects the person asking
// may not see in kagent but whose absence they need to know about.
type KagentCluster struct {
	Kagent Inventory
	As     string
}

// Agent implements Cluster.
func (k KagentCluster) Agent(ctx context.Context, namespace, name string) (kagent.AgentState, error) {
	return k.Kagent.Agent(ctx, k.As, namespace, name)
}

// Harnesses implements Cluster.
func (k KagentCluster) Harnesses(ctx context.Context, namespace string) ([]string, error) {
	return k.Kagent.Harnesses(ctx, k.As, namespace)
}

// ToolServers implements Cluster.
func (k KagentCluster) ToolServers(ctx context.Context, namespace string) ([]string, error) {
	all, err := k.Kagent.ToolServers(ctx, k.As)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range all {
		if s.Namespace == namespace {
			out = append(out, s.Name)
		}
	}
	return out, nil
}
