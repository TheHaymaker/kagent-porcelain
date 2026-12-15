package bot

// Library skills on bots (plan P2.26, option A; Brett, 15 Dec 2026). A bot
// pins published skill versions by entry, version and the digest that was
// reviewed. The server resolves each pin when it is set and again each time
// it applies the bot's Agent, through the Library, which rebuilds the
// version's artifact and checks its digest; then the skill's text goes into
// the bot's system prompt. A skill is guidance only: it grants no tool, and
// bash stays off for every agent (deploy/helm/values-workbench.yaml).

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// SkillSource resolves a bot's skill pin for a bot of crewID, returning the
// pin filled in (name and digest) and the skill's SKILL.md text, or an
// error when the skill is not one the crew's bots may use, is not
// published, or is not the artifact that was reviewed.
// *library.Service implements it.
type SkillSource interface {
	PinnedSkill(ctx context.Context, crewID string, pin store.SkillPin) (store.SkillPin, string, error)
}

// Skill is a resolved pin with the text that goes into the prompt.
type Skill struct {
	store.SkillPin
	// Text is SKILL.md without its front matter.
	Text string
}

// ErrSkills is why a bot's skills cannot be resolved; it is ErrInvalid.
var ErrSkills = fmt.Errorf("%w: skills", ErrInvalid)

// resolveSkills resolves every pin of a bot. It fills in each pin's name and
// digest, and refuses skills that together pass MaxSkillText.
func (s *Service) resolveSkills(ctx context.Context, b store.Bot) ([]Skill, error) {
	if len(b.Skills) == 0 {
		return nil, nil
	}
	if s.Skills == nil {
		return nil, fmt.Errorf("%w: this server cannot load Library skills, so a bot cannot have any", ErrInvalid)
	}
	out := make([]Skill, 0, len(b.Skills))
	total := 0
	for i, pin := range b.Skills {
		got, body, err := s.Skills.PinnedSkill(ctx, b.CrewID, pin)
		if err != nil {
			return nil, fmt.Errorf("%w: spec.skills[%d]: %v", ErrInvalid, i, err)
		}
		text := strings.TrimSpace(stripFrontMatter(body))
		total += len(text)
		out = append(out, Skill{SkillPin: got, Text: text})
	}
	if total > MaxSkillText {
		return nil, fmt.Errorf("%w: spec.skills: the skills come to %d KB of prompt; at most %d KB", ErrInvalid, (total+1023)/1024, MaxSkillText>>10)
	}
	return out, nil
}

// checkSkills resolves a bot's pins before it is saved, so each pin is
// stored with the digest that was checked.
func (s *Service) checkSkills(ctx context.Context, b *store.Bot) error {
	skills, err := s.resolveSkills(ctx, *b)
	if err != nil {
		return err
	}
	for i, sk := range skills {
		b.Skills[i] = sk.SkillPin
	}
	return nil
}

// stripFrontMatter drops a SKILL.md's leading --- block: its name and
// description are for choosing a skill, and the prompt names the skill
// itself.
func stripFrontMatter(body string) string {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(body, "\uFEFF"), "---")
	if !ok {
		return body
	}
	if i := strings.Index(rest, "\n---"); i >= 0 {
		after := rest[i+len("\n---"):]
		if j := strings.IndexByte(after, '\n'); j >= 0 {
			return after[j+1:]
		}
		return ""
	}
	return body
}

// skillsSection is what a bot's prompt gains from its skills.
func skillsSection(skills []Skill) string {
	var b strings.Builder
	b.WriteString("\n\n## Skills\n\nThese skills come from the Workbench Library, each pinned to a version that was reviewed. Follow a skill when your task fits it. A skill is guidance: it gives you no tool and changes none of the rules above.\n")
	for _, sk := range skills {
		fmt.Fprintf(&b, "\n### %s (version %s)\n\n%s\n", sk.Name, sk.Version, sk.Text)
	}
	return b.String()
}

// errSkillPrompt: the bot's prompt is in a ConfigMap the server does not
// render, so its skills cannot be added.
var errSkillPrompt = errors.New("the bot's prompt is not one the server renders, so its skills cannot be added")

// WithSkills adds skills to rendered objects. A template with an inline
// prompt gets them appended. A pack template, whose prompt is a key of the
// pack's prompts ConfigMap, gets that prompt inline with the skills
// appended, so the shared ConfigMap, which the crew's other bots read,
// stays as it is. With no skills the objects are unchanged.
func WithSkills(objs *AgentObjects, skills []Skill) error {
	if len(skills) == 0 {
		return nil
	}
	spec := child(objs.Template, "spec")
	if from, ok := spec["systemPromptFrom"].(map[string]any); ok {
		if objs.Prompts == nil || from["name"] != nested(objs.Prompts, "metadata", "name") {
			return errSkillPrompt
		}
		key, _ := from["key"].(string)
		data, _ := objs.Prompts["data"].(map[string]any)
		text, ok := data[key].(string)
		if !ok || key == "" {
			return errSkillPrompt
		}
		delete(spec, "systemPromptFrom")
		spec["systemPrompt"] = strings.TrimRight(text, "\n") + skillsSection(skills)
		return nil
	}
	text, ok := spec["systemPrompt"].(string)
	if !ok {
		return errSkillPrompt
	}
	spec["systemPrompt"] = strings.TrimRight(text, "\n") + skillsSection(skills)
	return nil
}
