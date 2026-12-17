package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	botpack "github.com/thehaymaker/kagent-porcelain/server/internal/bot/pack"
	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// The pack built into the server is agents/bots, byte for byte: every
// file the kustomization uses has a copy, and no copy is stale.
func TestPackIsTheBotPack(t *testing.T) {
	want := []string{"agenttemplates.yaml", "agents.yaml", "kustomization.yaml"}
	prompts, _ := filepath.Glob(filepath.Join(pack, "prompts", "*.md"))
	for _, p := range prompts {
		want = append(want, "prompts/"+filepath.Base(p))
	}
	var got []string
	_ = fs.WalkDir(botpack.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			got = append(got, p)
		}
		return nil
	})
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		t.Errorf("server/internal/bot/pack has %v, want %v", got, want)
	}
	for _, f := range want {
		a, err := os.ReadFile(filepath.Join(pack, f))
		if err != nil {
			t.Fatal(err)
		}
		b, err := fs.ReadFile(botpack.FS, f)
		if err != nil || !bytes.Equal(a, b) {
			t.Errorf("server/internal/bot/pack/%s differs from agents/bots/%s: copy it again", f, f)
		}
	}
}

func normal(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func docs(t *testing.T, raw []byte) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, doc := range splitYAML(raw) {
		var obj map[string]any
		if err := yaml.Unmarshal(doc, &obj); err != nil {
			t.Fatal(err)
		}
		if obj != nil {
			out[obj["kind"].(string)+"/"+nested(obj, "metadata", "name")] = normal(t, obj)
		}
	}
	return out
}

// renderedPack is agents/bots as kubectl kustomize renders it. With
// kustomize (or kubectl) on PATH it is kustomize's own output, which must
// also equal ReadPack's; without, ReadPack's reading of the same files.
func renderedPack(t *testing.T) []byte {
	t.Helper()
	p, err := ReadPack(os.DirFS(pack))
	if err != nil {
		t.Fatal(err)
	}
	var objs []any
	objs = append(objs, p.Prompts)
	for _, m := range []map[string]map[string]any{p.Templates, p.Agents} {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			objs = append(objs, m[k])
		}
	}
	var buf bytes.Buffer
	for _, o := range objs {
		b, err := yaml.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		buf.WriteString("---\n")
		buf.Write(b)
	}
	var cmd *exec.Cmd
	if k, err := exec.LookPath("kustomize"); err == nil {
		cmd = exec.Command(k, "build", pack)
	} else if k, err := exec.LookPath("kubectl"); err == nil {
		cmd = exec.Command(k, "kustomize", pack)
	} else {
		t.Log("no kustomize or kubectl on PATH: using ReadPack's rendering of agents/bots")
		return buf.Bytes()
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %v", cmd.Args, err)
	}
	if want, got := docs(t, out), docs(t, buf.Bytes()); !reflect.DeepEqual(want, got) {
		t.Fatalf("ReadPack does not render agents/bots as kustomize does")
	}
	return out
}

// upShRender runs deploy/gcp/up.sh's own bot_pack_py render on the pack,
// for namespace ns with every prerequisite present, and returns what
// apply_bot_pack would kubectl apply, by kind/name.
func upShRender(t *testing.T, ns string, managed ...string) (map[string]map[string]any, string) {
	t.Helper()
	if err := exec.Command("python3", "-c", "import yaml").Run(); err != nil {
		t.Skip("python3 with PyYAML is needed to run up.sh's render")
	}
	upsh, err := os.ReadFile("../../../deploy/gcp/up.sh")
	if err != nil {
		t.Fatal(err)
	}
	fn := regexp.MustCompile(`(?ms)^bot_pack_py\(\) \{\n.*?\n\}\n`).Find(upsh)
	if fn == nil {
		t.Fatal("no bot_pack_py in up.sh")
	}
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	script := write("bot_pack.sh", append(fn, []byte("bot_pack_py \"$@\"\n")...))
	packFile := write("pack.yaml", renderedPack(t))
	needs, err := exec.Command("bash", script, "needs", packFile).Output()
	if err != nil {
		t.Fatal(err)
	}
	var present []string
	for _, l := range strings.Split(strings.TrimSpace(string(needs)), "\n") {
		if f := strings.Fields(l); len(f) == 3 {
			present = append(present, f[1]+" "+f[2])
		}
	}
	presentFile := write("present", []byte(strings.Join(present, "\n")+"\n"))
	out := filepath.Join(dir, "out.yaml")
	args := []string{script, "render", packFile, ns, presentFile, out}
	if managed != nil {
		args = append(args, write("managed", []byte(strings.Join(managed, "\n")+"\n")))
	}
	report, err := exec.Command("bash", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("render: %v\n%s", err, report)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return docs(t, raw), string(report)
}

func seedBot(t *testing.T, name, ns string) store.Bot {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pack, "seeds", name+".bot.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseDefinition(raw)
	if err != nil {
		t.Fatal(err)
	}
	b := d.Record()
	b.ID, b.CrewID = "bot_"+name, "crew_golden"
	b.AgentRef, _ = AgentInCrew(b.AgentRef, ns)
	return b
}

// withoutServerLabels drops the labels only the server sets.
func withoutServerLabels(obj map[string]any) map[string]any {
	obj = maps.Clone(obj)
	md := maps.Clone(obj["metadata"].(map[string]any))
	labels := maps.Clone(md["labels"].(map[string]any))
	delete(labels, LabelManagedBy)
	delete(labels, LabelBotID)
	md["labels"] = labels
	obj["metadata"] = md
	return obj
}

// The golden test: for every seed, the objects the server applies are the
// ones up.sh bots applies for that bot (its own bot_pack_py render of the
// kustomized pack, moved into the crew's namespace), apart from the two
// labels that mark the server's.
func TestAgentMatchesUpSh(t *testing.T) {
	const ns = "crew-golden"
	want, _ := upShRender(t, ns)
	p, err := BotPack()
	if err != nil {
		t.Fatal(err)
	}
	seeds, _ := filepath.Glob(filepath.Join(pack, "seeds", "*.bot.yaml"))
	if len(seeds) == 0 {
		t.Fatal("no seeds")
	}
	for _, path := range seeds {
		name := strings.TrimSuffix(filepath.Base(path), ".bot.yaml")
		objs := RenderAgent(p, seedBot(t, name, ns), ns, "", crew.DefaultBotHarness)
		if objs.Prompts == nil {
			t.Fatalf("%s: no prompts ConfigMap", name)
		}
		for _, c := range []struct {
			key string
			got map[string]any
		}{
			{"AgentTemplate/" + name, withoutServerLabels(objs.Template)},
			{"Agent/" + name, withoutServerLabels(objs.Agent)},
			{"ConfigMap/workbench-bot-prompts", objs.Prompts},
		} {
			w, ok := want[c.key]
			if !ok {
				t.Fatalf("up.sh renders no %s", c.key)
			}
			if got := normal(t, c.got); !reflect.DeepEqual(w, got) {
				a, _ := yaml.Marshal(w)
				b, _ := yaml.Marshal(got)
				t.Errorf("%s: the server renders\n%s\nup.sh renders\n%s", c.key, b, a)
			}
		}
		for _, l := range []string{LabelManagedBy, LabelBotID} {
			if labelsOf(objs.Agent)[l] == "" || labelsOf(objs.Template)[l] == "" {
				t.Errorf("%s: no %s label", name, l)
			}
		}
	}
}

// up.sh bots leaves a bot whose Agent the server applies to the server.
func TestUpShLeavesServerAgents(t *testing.T) {
	got, report := upShRender(t, "crew-golden", "implementer")
	if _, ok := got["Agent/implementer"]; ok {
		t.Errorf("up.sh would apply the server's Agent: %s", report)
	}
	if _, ok := got["AgentTemplate/implementer"]; ok {
		t.Errorf("up.sh would apply the server's AgentTemplate")
	}
	if _, ok := got["Agent/triage"]; !ok {
		t.Errorf("up.sh no longer applies the other bots")
	}
	if !strings.Contains(report, "implementer: the Workbench server applies its Agent") {
		t.Errorf("report: %s", report)
	}
}

// A bot with no template in the pack gets an Agent of its own, with its
// goal as its prompt, on the default harness.
func TestRenderAgentWithoutTemplate(t *testing.T) {
	p, err := BotPack()
	if err != nil {
		t.Fatal(err)
	}
	b := store.Bot{ID: "bot_1", Name: "release-notes", Goal: "Write the\nrelease notes", AgentRef: "crew-x/release-notes",
		ToolGrants: []store.ToolGrant{{Server: "gitlab-mcp", Tools: []string{"gitlab_get_file"}}}}
	o := RenderAgent(p, b, "crew-x", "", "kagent-default")
	if o.Prompts != nil {
		t.Error("an inline prompt needs no ConfigMap")
	}
	if !strings.Contains(nested(o.Template, "spec", "systemPrompt"), "Your goal: Write the release notes") {
		t.Errorf("prompt %q", nested(o.Template, "spec", "systemPrompt"))
	}
	if nested(o.Agent, "spec", "harnessRef", "name") != "kagent-default" || nested(o.Agent, "spec", "template", "ref", "name") != "release-notes" {
		t.Errorf("agent %v", o.Agent)
	}
	if !slices.Equal(o.Needs, []string{"Harness kagent-default", "ModelConfig workbench-gemini", "RemoteMCPServer gitlab-mcp"}) {
		t.Errorf("needs %v", o.Needs)
	}
}

// agentEnv is a bot service with a provisioned crew whose namespace holds
// the pack's prerequisites, on a fake cluster.
type agentEnv struct {
	env
	kube *crew.FakeKube
	crew store.Crew
}

func newAgentEnv(t *testing.T) agentEnv {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	c, err := e.store.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "alice"},
		[]store.CrewMember{{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMaint, AddedBy: "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	if c, err = e.store.SetCrewProvisioning(ctx, c.ID, store.CrewReady, "", "", ""); err != nil {
		t.Fatal(err)
	}
	k := &crew.FakeKube{}
	_ = k.EnsureNamespace(ctx, c.Namespace, nil)
	prerequisites(k, c.Namespace)
	e.svc.Agents = &Agents{Kube: k}
	return agentEnv{env: e, kube: k, crew: c}
}

func prerequisites(k *crew.FakeKube, ns string) {
	for _, n := range []string{"workbench-api", "gitlab-mcp", "build-mcp", "cloudrun-mcp", "jira-mcp"} {
		k.PutObject(crew.RemoteMCPServerGVK, ns, n, crew.Object{Spec: map[string]any{"url": "http://" + n}})
	}
	k.PutObject(crew.HarnessGVK, ns, "kagent-default", crew.Object{Spec: map[string]any{}})
	k.PutObject(crew.ModelConfigGVK, ns, "workbench-gemini", crew.Object{Spec: map[string]any{"model": "m"}})
}

func importSeed(t *testing.T, e agentEnv, name string) store.Bot {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pack, "seeds", name+".bot.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.Import(context.Background(), alice, e.crew.ID, raw)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func boundTools(o crew.Object) map[string][]string {
	out := map[string][]string{}
	tools, _ := o.Spec["tools"].([]any)
	for _, x := range tools {
		mcp := x.(map[string]any)["mcp"].(map[string]any)
		server := mcp["server"].(map[string]any)["name"].(string)
		for _, n := range mcp["tools"].([]any) {
			out[server] = append(out[server], n.(string))
		}
	}
	return out
}

// Creating a bot applies its prompts, AgentTemplate and Agent in its
// crew's namespace, labelled as the server's for that bot; editing its
// tools or model updates them; pausing keeps them, as up.sh does; retiring
// deletes the server's.
func TestBotLifecycleAppliesItsAgent(t *testing.T) {
	e := newAgentEnv(t)
	ctx := context.Background()
	ns := e.crew.Namespace
	b := importSeed(t, e, "implementer")
	if b.AgentError != "" {
		t.Fatalf("agent error %q", b.AgentError)
	}
	agent, ok := e.kube.Object(AgentGVK, ns, "implementer")
	if !ok || agent.Labels[LabelManagedBy] != ManagedByServer || agent.Labels[LabelBotID] != b.ID || agent.Labels[LabelBot] != "implementer" {
		t.Fatalf("agent %v %v", ok, agent.Labels)
	}
	tpl, ok := e.kube.Object(AgentTemplateGVK, ns, "implementer")
	if !ok || !slices.Contains(boundTools(tpl)["gitlab-mcp"], "gitlab_create_branch") {
		t.Fatalf("template %v", tpl)
	}
	if cm, ok := e.kube.ConfigMaps[ns+"/workbench-bot-prompts"]; !ok || !strings.Contains(cm.Data["implementer.md"], "Implementer") {
		t.Fatalf("prompts %v", ok)
	}

	// An edit to its tools reaches the AgentTemplate.
	suggest := store.AutonomySuggest
	grants := []store.ToolGrant{{Server: "workbench-api", Tools: []string{"bot_milestone"}}, {Server: "gitlab-mcp", Tools: []string{"gitlab_get_file"}}}
	b, err := e.svc.Update(ctx, alice, b.ID, b.Version, Change{Autonomy: &suggest, ToolGrants: &grants})
	if err != nil {
		t.Fatal(err)
	}
	tpl, _ = e.kube.Object(AgentTemplateGVK, ns, "implementer")
	if got := boundTools(tpl); !reflect.DeepEqual(got, map[string][]string{"workbench-api": {"bot_milestone"}, "gitlab-mcp": {"gitlab_get_file"}}) {
		t.Fatalf("after the edit the template binds %v", got)
	}
	if _, ok := e.kube.Object(crew.RemoteMCPServerGVK, ns, "build-mcp"); !ok {
		t.Fatal("prerequisites changed")
	}

	// A model of its own runs on a ModelConfig for it.
	e.svc.Agents.Models = fakeModels{e.kube}
	model := "claude-x"
	if b, err = e.svc.Update(ctx, alice, b.ID, b.Version, Change{Model: &model}); err != nil {
		t.Fatal(err)
	}
	tpl, _ = e.kube.Object(AgentTemplateGVK, ns, "implementer")
	if nested(tpl.Spec, "modelConfig", "name") != "workbench-model-claude-x" {
		t.Fatalf("model config %v", tpl.Spec["modelConfig"])
	}

	// Pausing keeps the Agent, as up.sh keeps every pack Agent; resuming
	// finds it there.
	b = activate(t, e.env, b)
	if b, err = e.svc.SetStatus(ctx, alice, b.ID, store.BotPaused, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.kube.Object(AgentGVK, ns, "implementer"); !ok {
		t.Fatal("pausing removed the Agent")
	}
	if b, err = e.svc.SetStatus(ctx, alice, b.ID, store.BotActive, ""); err != nil || b.AgentError != "" {
		t.Fatalf("%v %q", err, b.AgentError)
	}

	// Retiring deletes the server's Agent and AgentTemplate; the shared
	// prompts stay.
	if _, err = e.svc.SetStatus(ctx, alice, b.ID, store.BotRetired, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.kube.Object(AgentGVK, ns, "implementer"); ok {
		t.Fatal("the retired bot's Agent is still there")
	}
	if _, ok := e.kube.Object(AgentTemplateGVK, ns, "implementer"); ok {
		t.Fatal("the retired bot's AgentTemplate is still there")
	}
	if _, ok := e.kube.ConfigMaps[ns+"/workbench-bot-prompts"]; !ok {
		t.Fatal("the prompts went with it")
	}
}

type fakeModels struct{ kube *crew.FakeKube }

func (f fakeModels) ModelConfigFor(_ context.Context, ns, alias string) (string, error) {
	name := crew.ModelConfigName(alias)
	f.kube.PutObject(crew.ModelConfigGVK, ns, name, crew.Object{Spec: map[string]any{"model": alias}})
	return name, nil
}

// The server never changes or deletes an Agent or AgentTemplate without
// Workbench's labels; it takes over one up.sh applied from the pack.
func TestAgentsWithoutWorkbenchLabelsAreUntouched(t *testing.T) {
	e := newAgentEnv(t)
	ctx := context.Background()
	ns := e.crew.Namespace
	handMade := crew.Object{Spec: map[string]any{"template": map[string]any{"ref": map[string]any{"name": "mine"}}}, Labels: map[string]string{"team": "payments"}}
	e.kube.PutObject(AgentGVK, ns, "triage", handMade)
	// up.sh's: the pack's labels only.
	e.kube.PutObject(AgentGVK, ns, "docs-writer", crew.Object{Spec: map[string]any{"old": true},
		Labels: map[string]string{LabelPartOf: PartOfWorkbench, LabelBot: "docs-writer"}})

	tr := importSeed(t, e, "triage")
	if got, _ := e.kube.Object(AgentGVK, ns, "triage"); !reflect.DeepEqual(got, handMade) {
		t.Fatalf("the hand-made Agent changed: %v", got)
	}
	if _, ok := e.kube.Object(AgentTemplateGVK, ns, "triage"); ok {
		t.Fatal("a template was applied for a hand-made Agent")
	}
	if tr.AgentError != "" {
		t.Fatalf("a hand-made Agent is not an error: %q", tr.AgentError)
	}
	if _, err := e.svc.SetStatus(ctx, alice, tr.ID, store.BotRetired, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.kube.Object(AgentGVK, ns, "triage"); !ok {
		t.Fatal("retiring deleted a hand-made Agent")
	}

	dw := importSeed(t, e, "docs-writer")
	got, _ := e.kube.Object(AgentGVK, ns, "docs-writer")
	if got.Spec["old"] != nil || got.Labels[LabelBotID] != dw.ID {
		t.Fatalf("up.sh's Agent was not taken over: %v", got)
	}

	// A hand-made AgentTemplate under the bot's name stops it, with why.
	e.kube.PutObject(AgentTemplateGVK, ns, "mr-reviewer", crew.Object{Spec: map[string]any{}, Labels: map[string]string{}})
	mr := importSeed(t, e, "mr-reviewer")
	if !strings.Contains(mr.AgentError, "made by hand") {
		t.Fatalf("agent error %q", mr.AgentError)
	}
	if _, ok := e.kube.Object(AgentGVK, ns, "mr-reviewer"); ok {
		t.Fatal("an Agent was applied over a hand-made template")
	}
}

// A Kubernetes failure or a missing prerequisite keeps the bot, records
// why, and the reconciler applies the Agent once it can.
func TestAgentFailureIsRecordedAndRetried(t *testing.T) {
	e := newAgentEnv(t)
	ctx := context.Background()
	ns := e.crew.Namespace
	e.kube.Fail = errors.New("the API server is away")
	b := importSeed(t, e, "ci-watcher")
	if b.ID == "" || !strings.Contains(b.AgentError, "the API server is away") {
		t.Fatalf("%q %q", b.ID, b.AgentError)
	}
	if got, err := e.store.GetBot(ctx, b.ID); err != nil || got.AgentError != b.AgentError {
		t.Fatalf("not recorded: %v %q", err, got.AgentError)
	}
	if !slices.ContainsFunc(e.audit.Events, func(ev store.AuditEvent) bool { return ev.Type == AuditAgentFailed }) {
		t.Error("not audited")
	}
	e.kube.Fail = nil
	_ = e.kube.DeleteObject(ctx, crew.RemoteMCPServerGVK, ns, "build-mcp")
	if n := e.svc.SyncAgents(ctx); n != 1 {
		t.Fatalf("%d failing", n)
	}
	got, _ := e.store.GetBot(ctx, b.ID)
	if !strings.Contains(got.AgentError, "RemoteMCPServer build-mcp") {
		t.Fatalf("agent error %q", got.AgentError)
	}
	if _, ok := e.kube.Object(AgentGVK, ns, "ci-watcher"); ok {
		t.Fatal("applied without its prerequisites")
	}
	prerequisites(e.kube, ns)
	if n := e.svc.SyncAgents(ctx); n != 0 {
		t.Fatalf("%d failing", n)
	}
	if got, _ = e.store.GetBot(ctx, b.ID); got.AgentError != "" {
		t.Fatalf("agent error %q", got.AgentError)
	}
	if _, ok := e.kube.Object(AgentGVK, ns, "ci-watcher"); !ok {
		t.Fatal("the reconciler did not apply it")
	}
}
