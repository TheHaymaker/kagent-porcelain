package bot

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot/templates"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Templates are the bots a new bot starts from (ADR 0020 section 4): the
// seeds in agents/bots/seeds, built into the server, by name. Each names
// its kagent Agent as crew-pilot/<name>, the bot pack's placeholder
// namespace; a bot made from it runs as the Agent the pack deploys into its
// crew's namespace.
func Templates() ([]Definition, error) {
	loadTemplates.Do(func() { templateDefs, templateErr = readTemplates(templates.FS) })
	return slices.Clone(templateDefs), templateErr
}

var (
	loadTemplates sync.Once
	templateDefs  []Definition
	templateErr   error
)

func readTemplates(fsys fs.FS) ([]Definition, error) {
	files, err := fs.Glob(fsys, "*.bot.yaml")
	if err != nil {
		return nil, err
	}
	out := make([]Definition, 0, len(files))
	for _, f := range files {
		raw, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		d, err := ParseDefinition(raw)
		if err != nil {
			return nil, fmt.Errorf("template %s: %w", f, err)
		}
		if want := strings.TrimSuffix(f, ".bot.yaml"); d.Metadata.Name != want {
			return nil, fmt.Errorf("template %s: metadata.name is %q, want %q", f, d.Metadata.Name, want)
		}
		out = append(out, d)
	}
	return out, nil
}

// ToolAutonomy lists the tools that need an autonomy level above suggest,
// with that level: what a form needs to offer only the tools a level may
// hold. Definitions refuse the rest.
func ToolAutonomy() map[string]string {
	out := map[string]string{}
	for _, t := range draftTools {
		out[t] = store.AutonomyDraft
	}
	for _, t := range readyTools {
		out[t] = store.AutonomyReady
	}
	return out
}

// Record is the bot a definition describes, with no crew, owner or status:
// what a template shows before anyone makes a bot from it.
func (d Definition) Record() store.Bot {
	var b store.Bot
	d.apply(&b)
	return b
}

// Template returns the template of that name; false when there is none.
func Template(name string) (Definition, bool) {
	defs, err := Templates()
	if err != nil {
		return Definition{}, false
	}
	for _, d := range defs {
		if d.Metadata.Name == name {
			return d, true
		}
	}
	return Definition{}, false
}

// HasTemplate reports whether a template of that name exists.
func HasTemplate(name string) bool {
	_, ok := Template(name)
	return ok
}

// AtMost lowers the definition's autonomy to level when it is above it,
// and drops the tools the lower level may not hold, so the bot stays valid
// (a bot created for a crew starts at or below the crew's ceiling, P1.24).
// It reports the tools it dropped. A definition at or below level is
// returned as it is.
func (d Definition) AtMost(level string) (Definition, []string) {
	have := d.Spec.Autonomy
	if have == "" {
		have = store.AutonomySuggest
	}
	if store.AutonomyRank(level) == 0 || store.AutonomyRank(have) <= store.AutonomyRank(level) {
		return d, nil
	}
	need := ToolAutonomy()
	var dropped []string
	grants := make([]store.ToolGrant, 0, len(d.Spec.ToolGrants))
	for _, g := range d.Spec.ToolGrants {
		kept := store.ToolGrant{Server: g.Server}
		for _, t := range g.Tools {
			if lv, ok := need[t]; ok && store.AutonomyRank(lv) > store.AutonomyRank(level) {
				dropped = append(dropped, g.Server+"/"+t)
				continue
			}
			kept.Tools = append(kept.Tools, t)
		}
		if len(kept.Tools) > 0 {
			grants = append(grants, kept)
		}
	}
	d.Spec.ToolGrants = grants
	d.Spec.Autonomy = level
	return d, dropped
}
