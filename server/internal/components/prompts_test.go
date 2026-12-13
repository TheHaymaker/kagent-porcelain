package components

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Every workbench_show example in a deployed prompt (the builder and its
// helpers, and the bot pack) validates against the catalogue, so no agent is
// taught a component or property the server would refuse.
func TestPromptExamplesValidate(t *testing.T) {
	v, err := NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, glob := range []string{"../../../deploy/agents/*.md", "../../../agents/bots/prompts/*.md"} {
		f, _ := filepath.Glob(glob)
		files = append(files, f...)
	}
	if len(files) == 0 {
		t.Skip("repository prompts not found")
	}
	block := regexp.MustCompile("(?s)```json\n(.*?)```")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range block.FindAllSubmatch(data, -1) {
			var in struct {
				Messages []map[string]any `json:"messages"`
			}
			if err := json.Unmarshal(m[1], &in); err != nil || len(in.Messages) == 0 {
				continue // not a workbench_show call
			}
			if _, err := v.Validate(in.Messages); err != nil {
				t.Errorf("%s: %v", filepath.Base(f), err)
			}
		}
	}
}
