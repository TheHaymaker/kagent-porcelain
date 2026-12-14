package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/thehaymaker/kagent-porcelain/server/internal/ingest"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A published workflow's routing rule (P6.2). Workbench never writes a
// repository's routing file: it proposes the change as a merge request to
// .workbench/routing.yaml (P5.16), and the rule routes work once people
// merge it and the file is next read. Removing the rule is proposed the
// same way.

// RuleProposal is a proposed change to a repository's routing file.
type RuleProposal struct {
	IntegrationID string
	AppID         string
	Project       string
	// URL is the merge request; empty when the file already says what was
	// asked (Changed is then false).
	URL     string
	Changed bool
}

// ErrNoRepository means the crew has no linked GitLab repository the rule
// could go in.
var ErrNoRepository = errors.New("the crew has no linked GitLab repository for this rule")

// workflowIntegration picks the crew's linked GitLab project a rule is
// for: the one the rule's project names, or the only one.
func (s *Service) workflowIntegration(ctx context.Context, crewID string, rule ingest.Rule) (store.Integration, string, error) {
	if len(rule.Match.Source) > 0 && !slices.Contains(rule.Match.Source, KindGitLab) {
		return store.Integration{}, "", ErrNoRepository
	}
	list, err := s.Store.LinkedIntegrations(ctx)
	if err != nil {
		return store.Integration{}, "", err
	}
	crew, err := s.Store.GetCrew(ctx, crewID)
	if err != nil {
		return store.Integration{}, "", err
	}
	var mine []store.Integration
	for _, i := range list {
		a, err := s.Store.GetApp(ctx, i.AppID)
		if err != nil || a.CrewID != crewID || a.Status == store.AppArchived {
			continue
		}
		if len(rule.Match.Project) > 0 && !slices.ContainsFunc(rule.Match.Project, func(p string) bool {
			ok, _ := path.Match(p, i.Target)
			return ok
		}) {
			continue
		}
		mine = append(mine, i)
	}
	switch len(mine) {
	case 0:
		return store.Integration{}, "", ErrNoRepository
	case 1:
		return mine[0], crew.Slug, nil
	}
	names := make([]string, len(mine))
	for i, m := range mine {
		names[i] = m.Target
	}
	return store.Integration{}, "", invalid("the crew has several linked repositories (%s); set the project on the workflow's source so the rule goes in one", strings.Join(names, ", "))
}

// ProposeWorkflowRule opens a merge request that adds (or brings up to
// date) a rule in the routing file of the crew's linked repository. It is
// ErrNoRepository when the crew has none for the rule.
func (s *Service) ProposeWorkflowRule(ctx context.Context, crewID string, rule ingest.Rule, why string) (RuleProposal, error) {
	i, slug, err := s.workflowIntegration(ctx, crewID, rule)
	if err != nil {
		return RuleProposal{}, err
	}
	return s.proposeRuleChange(ctx, i, slug, rule.Name, &rule, why)
}

// ProposeWorkflowRuleRemoval opens a merge request that takes a rule out
// of the routing file it was proposed for.
func (s *Service) ProposeWorkflowRuleRemoval(ctx context.Context, integrationID, ruleName, why string) (RuleProposal, error) {
	i, err := s.Store.GetIntegration(ctx, integrationID)
	if err != nil {
		return RuleProposal{}, err
	}
	slug, err := s.appCrewSlug(ctx, i.AppID)
	if err != nil {
		return RuleProposal{}, err
	}
	return s.proposeRuleChange(ctx, i, slug, ruleName, nil, why)
}

func (s *Service) proposeRuleChange(ctx context.Context, i store.Integration, slug, name string, rule *ingest.Rule, why string) (RuleProposal, error) {
	out := RuleProposal{IntegrationID: i.ID, AppID: i.AppID, Project: i.Target}
	if err := s.Guard.CheckURL(i.BaseURL); err != nil {
		return out, err
	}
	c, _, err := s.credential(i)
	if err != nil {
		return out, errors.New("the integration's credential could not be opened")
	}
	g := s.gitlab(i, c)
	p, err := g.Project(ctx, i.Target)
	if err != nil {
		return out, err
	}
	if p.DefaultBranch == "" {
		return out, invalid("%s has no default branch yet, so there is nowhere to propose a routing rule", i.Target)
	}
	file, found, err := s.readRepoRules(ctx, i)
	if err != nil {
		return out, err
	}
	next, changed, err := EditRepoRules(file.Content, name, rule)
	if err != nil {
		return out, err
	}
	if !changed {
		return out, nil
	}
	if slug != "" {
		if _, err := ingest.ParseRepoRules(next, slug); err != nil {
			return out, fmt.Errorf("the routing file would not be valid with this rule: %w", err)
		}
	}
	verb, title := "add", "Route work to the workflow "+strings.TrimPrefix(name, "workflow-")
	if rule == nil {
		verb, title = "remove", "Stop routing work to the workflow "+strings.TrimPrefix(name, "workflow-")
	}
	out.Changed = true
	branch := "workbench/" + name + "-" + verb
	if mr, open, err := g.OpenMergeRequestFrom(ctx, i.Target, branch); err != nil {
		return out, err
	} else if open {
		out.URL = mr.WebURL
		return out, nil
	}
	if err := g.CommitFile(ctx, i.Target, branch, p.DefaultBranch, ingest.RepoRulesFile, title, next, !found); err != nil {
		return out, err
	}
	mr, err := g.OpenMergeRequest(ctx, i.Target, branch, p.DefaultBranch, title, why)
	if err != nil {
		return out, err
	}
	out.URL = mr.WebURL
	return out, nil
}

// RuleYAML is a routing rule as it is written in a rules file.
func RuleYAML(rule ingest.Rule, withCrew bool) string {
	n := ruleNode(rule, withCrew)
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	_ = enc.Encode(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{n}})
	_ = enc.Close()
	return b.String()
}

func scalar(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: v} }

func ruleNode(rule ingest.Rule, withCrew bool) *yaml.Node {
	match := &yaml.Node{Kind: yaml.MappingNode}
	for _, f := range []struct {
		key  string
		vals ingest.Values
	}{{"source", rule.Match.Source}, {"kind", rule.Match.Kind}, {"state", rule.Match.State}, {"label", rule.Match.Label},
		{"component", rule.Match.Component}, {"pipeline", rule.Match.Pipeline}, {"alertName", rule.Match.AlertName}, {"project", rule.Match.Project}} {
		switch len(f.vals) {
		case 0:
		case 1:
			match.Content = append(match.Content, scalar(f.key), scalar(f.vals[0]))
		default:
			seq := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
			for _, v := range f.vals {
				seq.Content = append(seq.Content, scalar(v))
			}
			match.Content = append(match.Content, scalar(f.key), seq)
		}
	}
	n := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("name"), scalar(rule.Name), scalar("match"), match, scalar("bot"), scalar(rule.Bot)}}
	if withCrew && rule.Crew != "" {
		n.Content = append(n.Content, scalar("crew"), scalar(rule.Crew))
	}
	return n
}

// EditRepoRules returns a routing file with the rule called name set to
// rule, or removed when rule is nil, and whether that changed anything.
// The rest of the file, comments included, is kept. A new rule goes first,
// so an earlier, broader rule does not take its work. content may be empty
// (no file yet).
func EditRepoRules(content []byte, name string, rule *ingest.Rule) ([]byte, bool, error) {
	var doc yaml.Node
	if len(bytes.TrimSpace(content)) > 0 {
		if err := yaml.Unmarshal(content, &doc); err != nil {
			return nil, false, fmt.Errorf("%s does not parse: %w", ingest.RepoRulesFile, err)
		}
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, false, fmt.Errorf("%s is not a mapping with rules", ingest.RepoRulesFile)
	}
	var rules *yaml.Node
	for k := 0; k+1 < len(root.Content); k += 2 {
		if root.Content[k].Value == "rules" {
			rules = root.Content[k+1]
		}
	}
	if rules == nil || rules.Kind != yaml.SequenceNode {
		if rule == nil {
			return content, false, nil
		}
		if rules == nil {
			rules = &yaml.Node{Kind: yaml.SequenceNode}
			root.Content = append(root.Content, scalar("rules"), rules)
		} else {
			// "rules:" with nothing under it.
			*rules = yaml.Node{Kind: yaml.SequenceNode}
		}
	}
	at := slices.IndexFunc(rules.Content, func(n *yaml.Node) bool {
		for k := 0; n.Kind == yaml.MappingNode && k+1 < len(n.Content); k += 2 {
			if n.Content[k].Value == "name" {
				return n.Content[k+1].Value == name
			}
		}
		return false
	})
	switch {
	case rule == nil && at < 0:
		return content, false, nil
	case rule == nil:
		rules.Content = slices.Delete(rules.Content, at, at+1)
	case at >= 0:
		fresh := ruleNode(*rule, false)
		old, oerr := yaml.Marshal(rules.Content[at])
		if b, err := yaml.Marshal(fresh); err == nil && oerr == nil && string(b) == string(old) {
			return content, false, nil
		}
		rules.Content[at] = fresh
	default:
		rules.Content = append([]*yaml.Node{ruleNode(*rule, false)}, rules.Content...)
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, false, err
	}
	_ = enc.Close()
	return b.Bytes(), true, nil
}
