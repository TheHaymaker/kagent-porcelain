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
