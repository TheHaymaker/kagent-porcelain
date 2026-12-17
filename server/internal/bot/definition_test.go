package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A definition with several mistakes reports all of them in one answer,
// each naming the field as the document spells it.
func TestImportReportsEveryProblemAtOnce(t *testing.T) {
	doc := `apiVersion: workbench.dev/v2
kind: Robot
metadata:
  name: X
  colour: blue
spec:
  agent: ticket-triager
  schedules:
    - name: daily
      cron: "0 9 * *"
      timeZone: Mars/Olympus
  toolGrants:
    - server: gitlab
      tools: [gitlab_merge_request_merge]
  memoryScope: everything
  heartbeat:
    interval: 1m
    watcher: gitlab
    config: {}
    wobble: true
`
	_, err := (&Service{}).Import(context.Background(), Person{ID: "bob"}, "crew_a", []byte(doc))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want a ValidationError, got %T", err)
	}
	want := []string{
		"apiVersion: must be workbench.dev/v1",
		"kind: must be Bot",
		"metadata.colour: unknown field",
		"spec.heartbeat.wobble: unknown field",
		`metadata.name: "X" must be 3-40`,
		"spec.goal: required",
		`spec.agent: "ticket-triager" must be a kagent Agent as namespace/name`,
		"spec.schedules[0].cron:",
		"spec.schedules[0].timeZone:",
		"spec.schedules[0].prompt: required",
		"spec.memoryScope:",
		"spec.toolGrants[0].tools: bots may not hold gitlab_merge_request_merge",
	}
	for _, w := range want {
		if !hasPrefix(ve.Problems, w) {
			t.Errorf("missing %q in:\n%s", w, err)
		}
	}
	if !strings.HasPrefix(err.Error(), "the bot definition has ") || !strings.Contains(err.Error(), "\n- spec.goal") {
		t.Errorf("message should list the problems one per line:\n%s", err)
	}
}

func hasPrefix(l []string, p string) bool {
	for _, s := range l {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func TestParseDefinitionProblems(t *testing.T) {
	for name, tc := range map[string]struct{ doc, want string }{
		"empty":      {"", "the document is empty"},
		"not yaml":   {"spec: [unclosed", "not valid YAML or JSON"},
		"a list":     {"- a\n- b\n", "must be a mapping"},
		"wrong type": {"apiVersion: workbench.dev/v1\nkind: Bot\nmetadata: {name: abc}\nspec:\n  triggers: gitlab\n", "spec.triggers: expected a list of text, not string"},
		"misspelt":   {"apiVersion: workbench.dev/v1\nkind: Bot\nmetadata: {name: abc}\nspec: {gaol: x}\n", "spec.gaol: unknown field (fields here: goal,"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseDefinition([]byte(tc.doc))
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}

	// The example the import dialog shows is a valid definition.
	d, err := ParseDefinition([]byte(`apiVersion: workbench.dev/v1
kind: Bot
metadata:
  name: ticket-triager
  displayName: Ticket triager
spec:
  goal: Triage new tickets and suggest an owner.
  agent: crew-pilot/ticket-triager
  memoryScope: bot
`))
	if err != nil {
		t.Fatal(err)
	}
	var b store.Bot
	d.apply(&b)
	if err := validate(b); err != nil {
		t.Fatalf("example: %v", err)
	}
}
