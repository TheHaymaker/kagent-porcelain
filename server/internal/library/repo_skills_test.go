package library

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"google.golang.org/adk/v2/tool/skilltoolset/skill"
)

// The platform agents load their skills from agents/skills/skills, built
// into the skills image (deploy/agents/*.yaml.tmpl, up.sh skills_image,
// P2.26), through the same ADK skill source
// kagent's default harness uses. A skill that source cannot read, or a
// template that names a skill folder that is missing or under another name,
// would fail only when the agent starts, so check both here.
func TestRepoSkillsLoad(t *testing.T) {
	root := "../../../agents/skills/skills"
	if _, err := os.Stat(root); err != nil {
		t.Skip("repository skills not found")
	}
	ctx := context.Background()
	src := skill.NewFileSystemSource(os.DirFS(root))
	fms, err := src.ListFrontmatters(ctx)
	if err != nil {
		t.Fatalf("list skills: %v", err)
	}
	if len(fms) == 0 {
		t.Fatal("no skills found")
	}
	loaded := map[string]bool{}
	for _, fm := range fms {
		if _, err := src.LoadInstructions(ctx, fm.Name); err != nil {
			t.Errorf("skill %s: %v", fm.Name, err)
		}
		loaded[fm.Name] = true
	}

	templates, _ := filepath.Glob("../../../deploy/agents/*.yaml.tmpl")
	entry := regexp.MustCompile(`(?m)^\s*- name: (\S+)\n\s*source:\n\s*oci: "\$\{SKILLS_IMAGE\}"\n\s*path: skills/(\S+)$`)
	gitSource := regexp.MustCompile(`(?m)^\s*(git|bucket):`)
	found := 0
	for _, f := range templates {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// A Git or bucket source is fetched during the agent's golden build,
		// which may reach only kagent itself, so the agent crashes there.
		if gitSource.Match(data) {
			t.Errorf("%s: loads a skill from Git; use the skills image (oci: \"${SKILLS_IMAGE}\")", filepath.Base(f))
		}
		for _, m := range entry.FindAllStringSubmatch(string(data), -1) {
			found++
			name, dir := m[1], m[2]
			if name != dir {
				t.Errorf("%s: skill %q loads from folder %q; kagent needs the same name", filepath.Base(f), name, dir)
			}
			if !loaded[dir] {
				t.Errorf("%s: skill %q has no readable agents/skills/skills/%s (skills/%s in the image)", filepath.Base(f), name, dir, dir)
			}
		}
	}
	if found == 0 {
		t.Error("no deployed agent template loads a skill from agents/skills/skills")
	}
}
