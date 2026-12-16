package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// fakeSkills is a Library with a few published skills, by entry.
type fakeSkills struct {
	bodies  map[string]string
	digests map[string]string
	// refuse names entries the Library refuses, with why.
	refuse map[string]error
	calls  int
}

func (f *fakeSkills) PinnedSkill(_ context.Context, crewID string, pin store.SkillPin) (store.SkillPin, string, error) {
	f.calls++
	if err := f.refuse[pin.Entry]; err != nil {
		return pin, "", err
	}
	body, ok := f.bodies[pin.Entry]
	if !ok {
		return pin, "", store.ErrNotFound
	}
	if pin.Digest != "" && pin.Digest != f.digests[pin.Entry] {
		return pin, "", errors.New("not the version that was pinned")
	}
	pin.Name, pin.Digest = strings.TrimPrefix(pin.Entry, "lib_"), f.digests[pin.Entry]
	return pin, body, nil
}

func digest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func newFakeSkills() *fakeSkills {
	return &fakeSkills{
		bodies: map[string]string{
			"lib_triaging-ci":  "---\nname: triaging-ci\ndescription: How to classify a failed pipeline.\n---\n\n# Triaging CI\n\nRead the failing job's log first.\n",
			"lib_release-note": "# Release notes\n\nOne line per change.\n",
		},
		digests: map[string]string{"lib_triaging-ci": digest("a"), "lib_release-note": digest("b")},
		refuse:  map[string]error{},
	}
}

func TestStripFrontMatter(t *testing.T) {
	for in, want := range map[string]string{
		"---\nname: x\ndescription: y\n---\n# Body\n": "# Body\n",
		"\uFEFF---\nname: x\n---\nBody":               "Body",
		"# No front matter\n":                         "# No front matter\n",
		"---\nunterminated\n":                         "---\nunterminated\n",
	} {
		if got := stripFrontMatter(in); got != want {
			t.Errorf("stripFrontMatter(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSkillPinsAreValidated(t *testing.T) {
	b := store.Bot{Name: "release-notes", AgentRef: "crew-x/release-notes", Goal: "Write release notes", MemoryScope: MemoryBot,
		Skills: []store.SkillPin{{Entry: "lib_a", Version: "1.0"}, {Entry: "lib_a", Version: "1.0.0", Digest: "sha256:abc"}, {Version: "2.0.0"}}}
	got := strings.Join(problemsOf(b), "\n")
	for _, want := range []string{
		`spec.skills[0].version: "1.0" must be the skill's published version`,
		"spec.skills[1].entry: every skill needs the ID of its own Library entry",
		`spec.skills[1].digest: "sha256:abc" must be a sha256 digest`,
		"spec.skills[2].entry:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	b.Skills = nil
	for i := 0; i <= MaxSkills; i++ {
		b.Skills = append(b.Skills, store.SkillPin{Entry: "lib_" + string(rune('a'+i)), Version: "1.0.0"})
	}
	if !strings.Contains(strings.Join(problemsOf(b), "\n"), "spec.skills: at most 8 skills") {
		t.Errorf("too many skills: %v", problemsOf(b))
	}
}

// A pack bot's prompt is moved inline with its skills appended, so the
// shared prompts ConfigMap the crew's other bots read is unchanged; a bot
// with an inline prompt gets them appended.
func TestWithSkills(t *testing.T) {
	p, err := BotPack()
	if err != nil {
		t.Fatal(err)
	}
	skills := []Skill{{SkillPin: store.SkillPin{Entry: "lib_t", Name: "triaging-ci", Version: "1.2.0", Digest: digest("a")}, Text: "# Triaging CI\n\nRead the log first."}}

	seed := store.Bot{ID: "bot_1", Name: "ci-watcher", AgentRef: "crew-x/ci-watcher"}
	o := RenderAgent(p, seed, "crew-x", "", "kagent-default")
	shared := nested(o.Prompts, "data", "ci-watcher.md")
	if shared == "" {
		t.Fatal("no pack prompt for ci-watcher")
	}
	if err := WithSkills(&o, skills); err != nil {
		t.Fatal(err)
	}
	spec := o.Template["spec"].(map[string]any)
	if _, ok := spec["systemPromptFrom"]; ok {
		t.Error("the template still reads the shared prompt")
	}
	prompt, _ := spec["systemPrompt"].(string)
	if !strings.HasPrefix(prompt, strings.TrimRight(shared, "\n")) || !strings.Contains(prompt, "### triaging-ci (version 1.2.0)\n\n# Triaging CI") ||
		!strings.Contains(prompt, "A skill is guidance: it gives you no tool") {
		t.Errorf("prompt:\n%s", prompt)
	}
	if nested(o.Prompts, "data", "ci-watcher.md") != shared {
		t.Error("the shared ConfigMap changed")
	}

	inline := store.Bot{ID: "bot_2", Name: "release-notes", Goal: "Write release notes", AgentRef: "crew-x/release-notes"}
	o = RenderAgent(p, inline, "crew-x", "", "kagent-default")
	if err := WithSkills(&o, skills); err != nil {
		t.Fatal(err)
	}
	if prompt := nested(o.Template, "spec", "systemPrompt"); !strings.Contains(prompt, "Your goal: Write release notes") || !strings.Contains(prompt, "## Skills") {
		t.Errorf("inline prompt:\n%s", prompt)
	}

	// No skills, no change: TestAgentMatchesUpSh holds for bots without any.
	o = RenderAgent(p, seed, "crew-x", "", "kagent-default")
	if err := WithSkills(&o, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Template["spec"].(map[string]any)["systemPromptFrom"]; !ok {
		t.Error("a bot without skills lost its shared prompt")
	}

	// A prompt in some other ConfigMap cannot take skills.
	o = RenderAgent(p, seed, "crew-x", "", "kagent-default")
	o.Template["spec"].(map[string]any)["systemPromptFrom"] = map[string]any{"name": "someone-elses", "key": "x.md"}
	if err := WithSkills(&o, skills); !errors.Is(err, errSkillPrompt) {
		t.Errorf("other ConfigMap: %v", err)
	}
}

// Pinning resolves each skill through the Library and stores the digest
// that was checked; a refused skill, or a server without the Library,
// refuses the bot.
func TestPinningSkills(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	lib := newFakeSkills()
	e.svc.Skills = lib
	d := Definition{APIVersion: APIVersion, Kind: KindBot, Metadata: Metadata{Name: "release-notes"},
		Spec: Spec{Goal: "Write release notes", Agent: "crew-x/release-notes", Skills: []store.SkillPin{{Entry: "lib_triaging-ci", Version: "1.0.0"}}}}
	b, err := e.svc.Create(ctx, alice, "payments", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Skills) != 1 || b.Skills[0].Digest != digest("a") || b.Skills[0].Name != "triaging-ci" {
		t.Fatalf("stored pins %+v", b.Skills)
	}
	if got := DefinitionOf(b).Spec.Skills; len(got) != 1 || got[0].Digest != digest("a") {
		t.Fatalf("export %+v", got)
	}

	// A change that adds a skill the Library refuses is refused whole.
	lib.refuse["lib_release-note"] = errors.New("skill release-note 1.0.0 is retired")
	pins := append(b.Skills, store.SkillPin{Entry: "lib_release-note", Version: "1.0.0"})
	if _, err := e.svc.Update(ctx, alice, b.ID, b.Version, Change{Skills: &pins}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("refused skill: %v", err)
	}
	// A pin whose digest is not the version's is refused.
	wrong := []store.SkillPin{{Entry: "lib_triaging-ci", Version: "1.0.0", Digest: digest("c")}}
	if _, err := e.svc.Update(ctx, alice, b.ID, b.Version, Change{Skills: &wrong}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong digest: %v", err)
	}
	// Skills are a person's call: a bot cannot ask for them.
	if contains(botRequestable, "skills") {
		t.Fatal("bots may request skills")
	}

	// Skills past MaxSkillText are refused.
	lib.bodies["lib_big"], lib.digests["lib_big"] = strings.Repeat("x", MaxSkillText+1), digest("d")
	big := []store.SkillPin{{Entry: "lib_big", Version: "1.0.0"}}
	if _, err := e.svc.Update(ctx, alice, b.ID, b.Version, Change{Skills: &big}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "at most 24 KB") {
		t.Fatalf("too much text: %v", err)
	}

	// Without the Library, a bot with skills is refused.
	e.svc.Skills = nil
	d.Metadata.Name = "release-notes-two"
	d.Spec.Agent = "crew-x/release-notes-two"
	if _, err := e.svc.Create(ctx, alice, "payments", d); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no Library: %v", err)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Applying a bot's Agent checks each pin again and puts its skills in the
// prompt; a skill the Library has since refused keeps the old Agent and is
// recorded as the bot's agent error.
func TestAppliedAgentCarriesSkills(t *testing.T) {
	e := newAgentEnv(t)
	ctx := context.Background()
	ns := e.crew.Namespace
	lib := newFakeSkills()
	e.svc.Skills = lib
	b := importSeed(t, e, "implementer")
	pins := []store.SkillPin{{Entry: "lib_triaging-ci", Version: "1.0.0"}}
	b, err := e.svc.Update(ctx, alice, b.ID, b.Version, Change{Skills: &pins})
	if err != nil {
		t.Fatal(err)
	}
	if b.AgentError != "" {
		t.Fatalf("agent error %q", b.AgentError)
	}
	tpl, _ := e.kube.Object(AgentTemplateGVK, ns, "implementer")
	prompt, _ := tpl.Spec["systemPrompt"].(string)
	if !strings.Contains(prompt, "Implementer") || !strings.Contains(prompt, "### triaging-ci (version 1.0.0)") || strings.Contains(prompt, "description: How to classify") {
		t.Fatalf("prompt:\n%s", prompt)
	}
	if _, ok := tpl.Spec["systemPromptFrom"]; ok {
		t.Fatal("still reads the shared prompt")
	}

	// The Library now refuses the skill (changed since review, say): the
	// Agent is not reapplied without it, and the bot says why.
	lib.refuse["lib_triaging-ci"] = errors.New("skill triaging-ci 1.0.0 has changed since it was reviewed")
	got := e.svc.syncAgent(ctx, b)
	if !strings.Contains(got.AgentError, "changed since it was reviewed") {
		t.Fatalf("agent error %q", got.AgentError)
	}
	tpl, _ = e.kube.Object(AgentTemplateGVK, ns, "implementer")
	if p, _ := tpl.Spec["systemPrompt"].(string); p != prompt {
		t.Fatal("the template changed")
	}
}
