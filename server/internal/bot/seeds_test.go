package bot

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const pack = "../../../agents/bots"

type manifest struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		HarnessRef struct {
			Name string `json:"name"`
		} `json:"harnessRef"`
		SystemPromptFrom struct {
			Key string `json:"key"`
		} `json:"systemPromptFrom"`
		Tools []struct {
			MCP *struct {
				Server struct {
					Name string `json:"name"`
				} `json:"server"`
				Tools           []string `json:"tools"`
				RequireApproval bool     `json:"requireApproval"`
			} `json:"mcp"`
			SubAgent any `json:"subAgent"`
		} `json:"tools"`
	} `json:"spec"`
}

func manifests(t *testing.T, file string) map[string]manifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pack, file))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]manifest{}
	for _, doc := range strings.Split(string(b), "\n---") {
		var m manifest
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if m.Kind != "" {
			out[m.Metadata.Name] = m
		}
	}
	return out
}

// The seeds are valid bot records, and each bot's kagent template binds
// exactly the tools its record grants, one by one, on a harness that
// enforces the selection. None of them may merge, approve or deploy.
func TestSeedsMatchTheirAgents(t *testing.T) {
	templates := manifests(t, "agenttemplates.yaml")
	agents := manifests(t, "agents.yaml")
	seeds, _ := filepath.Glob(filepath.Join(pack, "seeds", "*.bot.yaml"))
	if len(seeds) != 5 {
		t.Fatalf("want the five first bots, got %v", seeds)
	}
	for _, path := range seeds {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		d, err := ParseDefinition(raw)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var b store.Bot
		d.apply(&b)
		if err := validate(b); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		name := d.Metadata.Name
		if d.Spec.Agent != "crew-pilot/"+name {
			t.Errorf("%s: agent %s", name, d.Spec.Agent)
		}
		tpl, ok := templates[name]
		if !ok {
			t.Fatalf("%s: no AgentTemplate", name)
		}
		if a := agents[name]; a.Spec.HarnessRef.Name != "kagent-default" {
			t.Errorf("%s: harness %q does not enforce tool selection", name, a.Spec.HarnessRef.Name)
		}
		bound := map[string][]string{}
		for _, tool := range tpl.Spec.Tools {
			if tool.SubAgent != nil || tool.MCP == nil {
				t.Errorf("%s: only MCP bindings", name)
				continue
			}
			if len(tool.MCP.Tools) == 0 {
				t.Errorf("%s: %s bound as a whole server", name, tool.MCP.Server.Name)
			}
			for _, x := range tool.MCP.Tools {
				if Forbidden(x) {
					t.Errorf("%s: forbidden tool %s", name, x)
				}
			}
			bound[tool.MCP.Server.Name] = append(bound[tool.MCP.Server.Name], tool.MCP.Tools...)
		}
		granted := map[string][]string{}
		for _, g := range d.Spec.ToolGrants {
			granted[g.Server] = g.Tools
		}
		if len(bound) != len(granted) {
			t.Errorf("%s: template binds %v, record grants %v", name, bound, granted)
		}
		for server, tools := range granted {
			a, b := slices.Sorted(slices.Values(tools)), slices.Sorted(slices.Values(bound[server]))
			if !slices.Equal(a, b) {
				t.Errorf("%s/%s: record grants %v, template binds %v", name, server, a, b)
			}
		}
		prompt, err := os.ReadFile(filepath.Join(pack, "prompts", tpl.Spec.SystemPromptFrom.Key))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p := strings.ToLower(string(prompt))
		if !strings.Contains(p, "never") || !strings.Contains(p, "deploy") || !strings.Contains(p, "bot_request_change") {
			t.Errorf("%s: the prompt must say it never deploys and how to ask for changes", name)
		}
	}
}
