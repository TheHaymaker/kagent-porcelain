package kagent

import "testing"

func TestAgentState(t *testing.T) {
	ready := map[string]any{"status": map[string]any{"conditions": []any{
		map[string]any{"type": "Accepted", "status": "True"}, map[string]any{"type": "Ready", "status": "True"}}}}
	if st := agentState(ready); !st.Found || !st.Ready {
		t.Fatal(st)
	}
	notReady := map[string]any{"status": map[string]any{"conditions": []any{
		map[string]any{"type": "Ready", "status": "False", "reason": "ReconcileFailed", "message": "ModelConfig workbench-gemini not found"}}}}
	if st := agentState(notReady); st.Ready || st.Reason != "ModelConfig workbench-gemini not found" {
		t.Fatal(st)
	}
	if st := agentState(map[string]any{}); !st.Found || st.Ready || st.Reason == "" {
		t.Fatal(st)
	}
}
