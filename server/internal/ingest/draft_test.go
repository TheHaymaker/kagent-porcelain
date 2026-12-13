package ingest

import (
	"testing"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A merge request event records whether the merge request is a draft, from
// GitLab's draft flag or, on older GitLab, work_in_progress; with neither
// nothing is recorded and the Inbox reads the title (P1.21).
func TestMergeRequestDraft(t *testing.T) {
	event := func(attrs string) string {
		return `{"object_kind":"merge_request","project":{"id":7,"path_with_namespace":"g/s"},"object_attributes":{"iid":3,"action":"update"` + attrs + `}}`
	}
	for name, c := range map[string]struct {
		attrs string
		want  string
		set   bool
	}{
		"draft":        {`,"draft":true,"work_in_progress":true`, "true", true},
		"ready":        {`,"draft":false,"work_in_progress":false`, "false", true},
		"older GitLab": {`,"work_in_progress":true`, "true", true},
		"neither":      {``, "", false},
	} {
		items, err := parseGitLabMergeRequest([]byte(event(c.attrs)), time.Now())
		if err != nil || len(items) != 1 {
			t.Fatalf("%s: %v %v", name, items, err)
		}
		got, set := items[0].ReplyTo[store.ReplyDraft]
		if got != c.want || set != c.set {
			t.Errorf("%s: draft %q (set %v), want %q", name, got, set, c.want)
		}
	}
}
