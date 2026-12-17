package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleConfigLoads(t *testing.T) {
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Policy().Kinds) != 9 || c.Production.Deployer != "cloudrun" || c.Bots == nil || !c.Bots.Run {
		t.Fatalf("%+v", c)
	}
}

func TestRejectsUnknownFieldsAndGaps(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	_ = os.WriteFile(p, []byte("publicUrl: x\nmystery: 1\n"), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("unknown field accepted")
	}
	_ = os.WriteFile(p, []byte("publicUrl: x\n"), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("empty config accepted")
	}
}

func TestLessonsConfig(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil || c.Lessons.Gateway == nil || c.Lessons.PromoteAfter != 3 {
		t.Fatalf("example lessons: %v %+v", err, c.Lessons)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	without := strings.Split(string(b), "\nlessons:")[0]
	_ = os.WriteFile(p, []byte(without), 0o600)
	if c, err = Load(p); err != nil || c.Lessons.Gateway != nil || c.Lessons.ConsolidateInterval.D().Hours() != 1 {
		t.Fatalf("lessons are optional: %v %+v", err, c.Lessons)
	}
	_ = os.WriteFile(p, []byte(without+"\nlessons:\n  gateway: {url: model-gateway}\n"), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "lessons.gateway") {
		t.Fatalf("bad gateway accepted: %v", err)
	}
}

func TestPublicExposureRefusesTestIssuers(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	test := "publicExposure: true\n" + strings.Replace(string(b), "issuers:\n", "issuers:\n    - {kind: company, url: https://smoke.workbench.test, audiences: [workbench], jwksFile: /keys.json}\n", 1)
	_ = os.WriteFile(p, []byte(test), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "smoke.workbench.test") {
		t.Fatalf("test issuer accepted on a public cluster: %v", err)
	}
	_ = os.WriteFile(p, []byte("publicExposure: true\n"+string(b)), 0o600)
	if _, err := Load(p); err != nil {
		t.Fatalf("real issuers refused: %v", err)
	}
}

func TestCrewsConfig(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "  kubernetes: true\n", "", 1)), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "crews.kubernetes") {
		t.Fatalf("GCP and LiteLLM provisioning need Kubernetes: %v", err)
	}
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil || !c.Crews.Kubernetes || c.Crews.LiteLLM == nil || c.Crews.LiteLLM.AgentModel == "" || c.Crews.DefaultMonthlyBudgetCents != 2000 {
		t.Fatalf("%v %+v", err, c.Crews)
	}
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "defaultMonthlyBudgetCents: 2000", "defaultMonthlyBudgetCents: -1", 1)), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "defaultMonthlyBudgetCents") {
		t.Fatalf("a negative default budget: %v", err)
	}
	if b := c.Crews.BotPrerequisites; b == nil || b.From != "kagent" {
		t.Fatalf("bot prerequisites: %+v", b)
	}
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "    from: kagent\n", "    from: crew-pilot\n", 1)), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "botPrerequisites.from") {
		t.Fatalf("copying from a crew's namespace: %v", err)
	}
}

func TestMessagingTeamsNeedsLinkedIssuerPerTenant(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil || c.Messaging.Teams == nil || c.Messaging.BindAddress != ":8091" || c.Messaging.StreamInterval.D().Seconds() != 3 {
		t.Fatalf("%+v %v", c.Messaging, err)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	other := strings.Replace(string(b), `tenants: ["00000000-0000-0000-0000-000000000000"]`, `tenants: ["99999999-0000-0000-0000-000000000000"]`, 1)
	_ = os.WriteFile(p, []byte(other), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "needs a linked issuer") {
		t.Fatalf("a tenant nobody can link from was accepted: %v", err)
	}
	both := strings.Replace(string(b), "notifications:\n", "notifications:\n  teams: {url: http://bot, secretFile: /s}\n", 1)
	_ = os.WriteFile(p, []byte(both), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "Remove one") {
		t.Fatalf("two Teams notification paths accepted: %v", err)
	}
}

func TestLibraryConfig(t *testing.T) {
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Library == nil || c.Library.GitOps.GitLab == nil || c.Library.Repository == "" {
		t.Fatalf("example library: %+v", c.Library)
	}
	b, _ := os.ReadFile("../../../deploy/workbench.example.yaml")
	p := filepath.Join(t.TempDir(), "c.yaml")
	bad := strings.Replace(string(b), "repository: europe-docker.pkg.dev/acme-platform/workbench-library", "repository: https://x", 1)
	_ = os.WriteFile(p, []byte(bad), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "library.repository") {
		t.Fatalf("bad repository accepted: %v", err)
	}
}

func TestImagesConfig(t *testing.T) {
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.Images == nil || c.Images.Model != "gemini-nano-banana-3" || len(c.Images.Agents) != 2 {
		t.Fatalf("example images: %+v", c.Images)
	}
	b, _ := os.ReadFile("../../../deploy/workbench.example.yaml")
	p := filepath.Join(t.TempDir(), "c.yaml")
	gw := "  gateway: http://model-gateway.workbench-system.svc.cluster.local:4000/v1\n"
	for _, c := range []struct{ old, repl, want string }{
		{"  priceUsd: 0.034\n", "", "images.priceUsd"},
		{"  model: gemini-nano-banana-3\n", "", "images needs"},
		{"  agents: [kagent/workbench-designer, kagent/workbench-concierge]", "  agents: [designer]", "images.agents"},
		{gw, "  gateway: model-gateway\n", "images.gateway"},
	} {
		_ = os.WriteFile(p, []byte(strings.Replace(string(b), c.old, c.repl, 1)), 0o600)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v", c.old, err)
		}
	}
}

func TestIntegrationsConfig(t *testing.T) {
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil || c.Integrations == nil || c.Ingest.IntegrationKeyFile == "" || c.Integrations.PublicURL != "https://workbench.example.com" {
		t.Fatalf("example integrations: %v %+v", err, c.Integrations)
	}
	b, _ := os.ReadFile("../../../deploy/workbench.example.yaml")
	p := filepath.Join(t.TempDir(), "c.yaml")
	for name, tc := range map[string]struct{ old, new, want string }{
		"no integration key": {"  integrationKeyFile: /var/run/secrets/workbench-ingest/integration-key\n", "", "ingest.integrationKeyFile"},
		"no credential key":  {"  credentialKeyFile: /var/run/secrets/workbench/integration-credential-key\n", "", "integrations.credentialKeyFile"},
		"http public url":    {"  publicUrl: https://workbench.example.com\n  # Encrypts", "  publicUrl: http://workbench.example.com\n  # Encrypts", "integrations.publicUrl"},
		"bad host glob":      {`allowedHosts: ["*.atlassian.net", "gitlab.com"]`, `allowedHosts: ["https://gitlab.com"]`, "integrations.allowedHosts"},
		"insecure in public": {"integrations:\n", "publicExposure: true\nintegrations:\n  allowInsecure: true\n", "allowInsecure"},
	} {
		_ = os.WriteFile(p, []byte(strings.Replace(string(b), tc.old, tc.new, 1)), 0o600)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The Connect button: GitLab.com unless said otherwise, and both halves of the application.
	connect := strings.Replace(string(b), "  # gitlabConnect:\n  #   baseUrl: https://gitlab.com\n  #   clientId: <application ID>\n  #   clientSecretFile:",
		"  gitlabConnect:\n    clientId: app-1\n    clientSecretFile:", 1)
	_ = os.WriteFile(p, []byte(connect), 0o600)
	if c, err := Load(p); err != nil || c.Integrations.GitLabConnect == nil || c.Integrations.GitLabConnect.BaseURL != "https://gitlab.com" {
		t.Fatalf("gitlabConnect: %v %+v", err, c)
	}
	for name, tc := range map[string]struct{ old, new, want string }{
		"no client id":  {"    clientId: app-1\n", "", "clientId and clientSecretFile"},
		"http base url": {"  gitlabConnect:\n", "  gitlabConnect:\n    baseUrl: http://gitlab.example.com\n", "gitlabConnect.baseUrl"},
		"base url path": {"  gitlabConnect:\n", "  gitlabConnect:\n    baseUrl: https://gitlab.example.com/gitlab/x\n", "gitlabConnect.baseUrl"},
	} {
		_ = os.WriteFile(p, []byte(strings.Replace(connect, tc.old, tc.new, 1)), 0o600)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The guided setup browser: a namespace by default, an image, and
	// sign-in hosts that are names.
	browser := strings.Replace(string(b), "  # setupBrowser:\n  #   namespace: workbench-setup\n  #   image: us-docker.pkg.dev/acme-workbench/workbench/setup-browser@sha256:<digest>\n  #   signInHosts: [\"sso.acme.example\"]",
		"  setupBrowser:\n    image: us-docker.pkg.dev/acme-workbench/workbench/setup-browser:v1\n    signInHosts: [\"sso.acme.example\", \"*.okta.com\"]", 1)
	_ = os.WriteFile(p, []byte(browser), 0o600)
	if c, err := Load(p); err != nil || c.Integrations.SetupBrowserConfig() == nil || c.Integrations.SetupBrowser.Namespace != "workbench-setup" ||
		c.Integrations.SetupBrowser.EgressProxy != "setup-egress.workbench-setup.svc:3128" {
		t.Fatalf("setupBrowser: %v %+v", err, c)
	}
	for name, tc := range map[string]struct{ old, new, want string }{
		"no image":      {"    image: us-docker.pkg.dev/acme-workbench/workbench/setup-browser:v1\n", "", "setupBrowser needs image"},
		"ip sign-in":    {`"sso.acme.example"`, `"10.0.0.1"`, "signInHosts"},
		"url sign-in":   {`"sso.acme.example"`, `"https://sso.acme.example"`, "signInHosts"},
		"bad namespace": {"  setupBrowser:\n", "  setupBrowser:\n    namespace: Setup_NS\n", "setupBrowser.namespace"},
		"no kubernetes": {"crews:\n  kubernetes: true\n", "crews:\n  kubernetes: false\n", "needs crews.kubernetes"},
		"bad proxy":     {"  setupBrowser:\n", "  setupBrowser:\n    egressProxy: setup-egress\n", "egressProxy"},
	} {
		_ = os.WriteFile(p, []byte(strings.Replace(browser, tc.old, tc.new, 1)), 0o600)
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// publicUrl defaults to the web app's.
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "  publicUrl: https://workbench.example.com\n  # Encrypts", "  # Encrypts", 1)), 0o600)
	if c, err := Load(p); err != nil || c.Integrations.PublicURL != "https://workbench.example.com" {
		t.Fatalf("default public URL: %v", err)
	}
	// An unexposed deployment reached through a port-forward may use http.
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "  publicUrl: https://workbench.example.com\n  # Encrypts", "  publicUrl: http://localhost:8080\n  # Encrypts", 1)), 0o600)
	if _, err := Load(p); err != nil {
		t.Fatalf("localhost: %v", err)
	}
	// Without the section, integrations are off and nothing else is needed.
	without := strings.Split(string(b), "\nintegrations:")[0] + "\n# Write-back" + strings.SplitN(strings.Split(string(b), "\nintegrations:")[1], "\n# Write-back", 2)[1]
	_ = os.WriteFile(p, []byte(without), 0o600)
	if c, err := Load(p); err != nil || c.Integrations != nil {
		t.Fatalf("integrations are optional: %v", err)
	}
}

func TestCreatedCrewBudget(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	for _, tc := range []struct {
		setting int64
		env     string
		want    int64
		bad     bool
	}{
		{want: DefaultCreatedCrewBudgetCents},
		{setting: 5000, want: 5000},
		{setting: 5000, env: "1500", want: 1500},
		{env: "twenty", bad: true},
		{env: "0", bad: true},
	} {
		env[CreatedCrewBudgetEnv] = tc.env
		got, err := CrewsConfig{CreatedCrewBudgetCents: tc.setting}.CreatedCrewBudget(get)
		if (err != nil) != tc.bad || (!tc.bad && got != tc.want) {
			t.Errorf("%+v: %d %v", tc, got, err)
		}
	}
	if DefaultCreatedCrewBudgetCents != 2000 {
		t.Fatal("the created-crew budget defaults to $20 a month")
	}
}

func TestEvidenceBucket(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	for bucket, ok := range map[string]bool{"proj-workbench-evidence": true, "gs://x": false, "UPPER": false, "a": false, "x/y": false} {
		_ = os.WriteFile(p, []byte(strings.Replace(string(b), "\nwork:\n", "\nwork:\n  evidenceBucket: \""+bucket+"\"\n", 1)), 0o600)
		c, err := Load(p)
		if ok && (err != nil || c.Work.EvidenceBucket != bucket) {
			t.Fatalf("%s refused: %v", bucket, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "work.evidenceBucket")) {
			t.Fatalf("%s accepted: %v", bucket, err)
		}
	}
}

// The organisation's model list needs the model a bot without one runs on.
func TestCrewsModelList(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/workbench.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load("../../../deploy/workbench.example.yaml")
	if err != nil || len(c.Crews.LiteLLM.Models) == 0 {
		t.Fatalf("the example has a model list: %v %+v", err, c.Crews.LiteLLM)
	}
	p := filepath.Join(t.TempDir(), "c.yaml")
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "    agentModel: gemini-3.8-flash\n", "", 1)), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "crews.liteLLM.models needs") {
		t.Fatalf("a list without a default model: %v", err)
	}
}
