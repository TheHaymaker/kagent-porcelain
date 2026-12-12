package api

import (
	"testing"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
)

// TestEveryKindHasAProtoKind keeps the wire in step with the policy: an
// approval of a kind without a mapping would reach clients as unspecified.
func TestEveryKindHasAProtoKind(t *testing.T) {
	kinds := []policy.Kind{policy.Ordinary, policy.LibraryPublish}
	for _, k := range policy.Default("approvers").Kinds {
		kinds = append(kinds, k.Kind)
	}
	seen := map[wb.ActionKind]policy.Kind{}
	for _, k := range kinds {
		pk, ok := kindToProto[k]
		if !ok || pk == wb.ActionKind_ACTION_KIND_UNSPECIFIED {
			t.Errorf("kind %s has no ActionKind", k)
		}
		if other, dup := seen[pk]; dup && other != k {
			t.Errorf("kinds %s and %s share %s", k, other, pk)
		}
		seen[pk] = k
	}
}
