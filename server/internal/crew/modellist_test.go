package crew

import (
	"context"
	"os"
	"slices"
	"testing"

	"sigs.k8s.io/yaml"
)

// Every crew gets a ModelConfig for each model on the organisation's list,
// calling the gateway with the crew's key (plan P0.10).
func TestModelListProvisioned(t *testing.T) {
	r := newRig(t)
	r.svc.Provisioner.Model = &GatewayModel{Name: "workbench-gemini", BaseURL: "http://gw/v1", Model: "gemini-3.8-flash"}
	r.svc.Provisioner.Models = []string{"gemini-3.8-flash", "gemini-4-neon", "gpt-oss-120b"}
	r.create(t)
	for name, model := range map[string]string{
		"workbench-gemini":                 "gemini-3.8-flash",
		"workbench-model-gemini-4-neon":    "gemini-4-neon",
		"workbench-model-gpt-oss-120b":     "gpt-oss-120b",
		"workbench-model-gemini-3.8-flash": "",
	} {
		mc := r.kube.ModelConfigs["crew-payments/"+name]
		if model == "" {
			if mc != nil {
				t.Errorf("%s: the default model has the crew's own ModelConfig, not a second one", name)
			}
			continue
		}
		if mc["model"] != model || mc["provider"] != "OpenAI" || mc["apiKeySecret"] != KeySecret {
			t.Errorf("%s: %+v", name, mc)
		}
	}
	// The reconciler writes them for crews made before the list.
	delete(r.kube.ModelConfigs, "crew-payments/workbench-model-gemini-4-neon")
	if failed := r.svc.SyncGateways(context.Background()); failed != 0 {
		t.Fatal(failed)
	}
	if r.kube.ModelConfigs["crew-payments/workbench-model-gemini-4-neon"] == nil {
		t.Fatal("the reconciler did not write the list's ModelConfig back")
	}
}

// The organisation's model list (deploy/model/models.yaml) names only
// aliases the gateway serves with a price, so a key's budget stops each
// (plan P0.10); the example configuration offers only models on it.
func TestModelListIsServedAndPriced(t *testing.T) {
	var list struct {
		Models []struct{ Name, Family, Use string }
	}
	readYAML(t, "../../../deploy/model/models.yaml", &list)
	var gw struct {
		ModelList []struct {
			ModelName string         `json:"model_name"`
			ModelInfo map[string]any `json:"model_info"`
		} `json:"model_list"`
	}
	readYAML(t, "../../../agents/model-gateway/litellm-config.yaml", &gw)
	priced := map[string]bool{}
	for _, m := range gw.ModelList {
		in, _ := m.ModelInfo["input_cost_per_token"].(float64)
		out, _ := m.ModelInfo["output_cost_per_token"].(float64)
		priced[m.ModelName] = in > 0 && out > 0
	}
	if len(list.Models) == 0 {
		t.Fatal("no models on the list")
	}
	var names []string
	for _, m := range list.Models {
		names = append(names, m.Name)
		is, served := priced[m.Name]
		switch {
		case !served:
			t.Errorf("%s is on the model list but agents/model-gateway/litellm-config.yaml does not serve it", m.Name)
		case !is:
			t.Errorf("%s is on the model list without input and output prices in litellm-config.yaml's model_info", m.Name)
		}
		if m.Family != ModelFamily(m.Name) {
			t.Errorf("%s: family %q, but the bot form shows %q", m.Name, m.Family, ModelFamily(m.Name))
		}
		if m.Use == "" {
			t.Errorf("%s: say what it is for", m.Name)
		}
	}
	var ex struct {
		Crews struct {
			LiteLLM struct {
				AgentModel string   `json:"agentModel"`
				Models     []string `json:"models"`
			} `json:"liteLLM"`
		} `json:"crews"`
	}
	readYAML(t, "../../../deploy/workbench.example.yaml", &ex)
	for _, m := range append(ex.Crews.LiteLLM.Models, ex.Crews.LiteLLM.AgentModel) {
		if !slices.Contains(names, m) {
			t.Errorf("deploy/workbench.example.yaml names %s, which is not on the model list", m)
		}
	}
}

func readYAML(t *testing.T, path string, into any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
