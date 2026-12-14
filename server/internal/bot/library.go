package bot

import (
	"encoding/json"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot/heartbeat"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// LibraryDefinition is a bot as the bot library (P1.26) publishes it: its
// definition without what belongs to its own crew. Lessons are the crew's,
// so they stay; the agent is named without the crew's namespace, so a crew
// that uses it runs it in its own; secret-looking heartbeat settings are
// dropped, as in every export.
func LibraryDefinition(b store.Bot) Definition {
	d := DefinitionOf(b)
	d.Spec.Lessons = nil
	if _, name, ok := strings.Cut(d.Spec.Agent, "/"); ok {
		d.Spec.Agent = name
	}
	return d
}

// LibraryManifest checks a bot library version's manifest: a bot definition
// (YAML or JSON) that validates as a bot, names its agent without a
// namespace, refers to no lessons and holds no secret-looking heartbeat
// setting. It returns the definition as canonical JSON. It is the Library's
// ManifestRules.Bot.
func LibraryManifest(raw []byte) (json.RawMessage, error) {
	d, err := ParseDefinition(raw)
	if err != nil {
		return nil, err
	}
	var problems []string
	if strings.Contains(d.Spec.Agent, "/") {
		problems = append(problems, "spec.agent: name the agent without a namespace; a crew that uses the bot runs it in its own")
	}
	if len(d.Spec.Lessons) > 0 {
		problems = append(problems, "spec.lessons: lessons belong to a crew and are not published")
	}
	if h := d.Spec.Heartbeat; h != nil {
		for k := range h.Config {
			if heartbeat.LooksSecret(k) {
				problems = append(problems, "spec.heartbeat.config."+k+": looks like a secret, which is never published")
			}
		}
	}
	var b store.Bot
	d.apply(&b)
	if b.AgentRef != "" && !strings.Contains(b.AgentRef, "/") {
		// validate wants namespace/name; any namespace stands in for the
		// crew's here.
		b.AgentRef = "crew/" + b.AgentRef
	}
	problems = append(problems, problemsOf(b)...)
	if err := invalidDefinition(problems); err != nil {
		return nil, err
	}
	return json.Marshal(d)
}
