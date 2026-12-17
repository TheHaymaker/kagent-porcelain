package library

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// SkillsFromPlugin reads an Agent Plugins package laid out as agents/skills
// is (plugin.json, skills/<name>/SKILL.md and its files) and returns one
// organisation-scope skill draft per skill, at the package's version. This
// is how the existing skills are imported into the Library; see
// docs/adr/0012-library.md and server/cmd/library-seed.
func SkillsFromPlugin(fsys fs.FS, ownerID string) ([]Draft, error) {
	version := "0.1.0"
	if b, err := fs.ReadFile(fsys, "plugin.json"); err == nil {
		var p struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(b, &p); err != nil {
			return nil, fmt.Errorf("plugin.json: %w", err)
		}
		if semverRE.MatchString(p.Version) {
			version = p.Version
		}
	}
	dirs, err := fs.ReadDir(fsys, "skills")
	if err != nil {
		return nil, err
	}
	var out []Draft
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		files := map[string]string{}
		root := path.Join("skills", name)
		err := fs.WalkDir(fsys, root, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return err
			}
			if !de.Type().IsRegular() {
				return fmt.Errorf("%s: only regular files can be packaged", p)
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			files[strings.TrimPrefix(p, root+"/")] = string(b)
			return nil
		})
		if err != nil {
			return nil, err
		}
		var m SkillManifest
		if err := validateSkill(name, &m, files); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		manifest, _ := json.Marshal(m)
		out = append(out, Draft{Kind: KindSkill, Name: name, Description: m.Description, Scope: ScopeOrganisation,
			OwnerID: ownerID, AuthorID: ownerID, Semver: version, Manifest: manifest, Files: files})
	}
	slices.SortFunc(out, func(a, b Draft) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
