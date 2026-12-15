package bot

import (
	"os"
	"testing"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	kconfig "github.com/kagent-dev/kagent/go/core/pkg/config"
	"sigs.k8s.io/yaml"
)

// A crew's tool grant is the whole list of what its bots may call, so
// kagent's built-in shell and file search stay off for every agent the
// controller runs. kagent's ADK runtime adds them whatever an AgentTemplate
// lists; the 15 Dec 2026 walkthrough saw a triage bot run bash. These are
// the two places Workbench's controller configuration comes from.
func TestBuiltinShellIsOff(t *testing.T) {
	for _, c := range []struct {
		file string
		path []string
	}{
		{"../../../deploy/helm/values-workbench.yaml", []string{"config", "runtimeDefaults", "builtinTools"}},
		{"../../../deploy/controller.example.yaml", []string{"runtimeDefaults", "builtinTools"}},
	} {
		raw, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		var cur any = doc
		for _, f := range c.path {
			m, _ := cur.(map[string]any)
			cur = m[f]
		}
		tools, _ := cur.(map[string]any)
		for _, k := range []string{"disableBash", "disableFileSearch"} {
			if tools[k] != true {
				t.Errorf("%s: %v.%s is %v, want true", c.file, c.path, k, tools[k])
			}
		}
	}
}

// kagent's own loader, which rejects unknown fields, reads the settings.
func TestBuiltinShellIsOffAsKagentReadsIt(t *testing.T) {
	cfg := &configv1.ControllerConfig{}
	if err := kconfig.Load("../../../deploy/controller.example.yaml", cfg); err != nil {
		t.Fatal(err)
	}
	tools := cfg.GetRuntimeDefaults().GetBuiltinTools()
	if !tools.GetDisableBash() || !tools.GetDisableFileSearch() {
		t.Errorf("runtimeDefaults.builtinTools = %v, want bash and file search off", tools)
	}
}
