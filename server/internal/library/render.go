package library

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/thehaymaker/kagent-porcelain/server/internal/policy"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

const kagentAPI = "api.kagent.dev/v1alpha3"

// workbenchAPI marks records Workbench reads from Git (bots, routing rules,
// app views) rather than Kubernetes objects.
const workbenchAPI = "workbench.dev/v1alpha1"

// Crew is where an install goes.
type Crew struct {
	ID string
	// Namespace is the crew's Kubernetes namespace (crew-<slug>).
	Namespace string
	// GitOpsPath is the crew's directory in the GitOps repository.
	GitOpsPath string
}

// InstallDir is the directory an entry is installed into, under the crew's
// GitOps path.
func InstallDir(c Crew, kind Kind, name string) string {
	return path.Join(c.GitOpsPath, "library", strings.ReplaceAll(string(kind), "_", "-")+"-"+name)
}

// Render produces the files an install commits, keyed by repository path.
// Kubernetes objects are listed in a kustomize Component in the install
// directory, which the crew's kustomization includes; Workbench records
// (bots, routing rules, app views, policy entries) sit beside it for
// Workbench to read from Git. target is what the install attaches to: the
// AgentTemplate a skill joins.
func Render(e store.LibraryEntry, v store.LibraryVersion, c Crew, target string) (map[string]string, error) {
	kind := Kind(e.Kind)
	labels := map[string]any{
		"app.kubernetes.io/part-of":     "workbench",
		"workbench.dev/library-entry":   e.ID,
		"workbench.dev/library-version": tagFor(v.Semver),
	}
	annotations := map[string]any{"workbench.dev/library-ref": v.OCIRef}
	meta := func(name string) map[string]any {
		return map[string]any{"name": name, "namespace": c.Namespace, "labels": labels, "annotations": annotations}
	}
	var resources, records []docFile
	var patches []map[string]any
	switch kind {
	case KindAgent:
		var m AgentManifest
		if err := json.Unmarshal(v.Manifest, &m); err != nil {
			return nil, err
		}
		templateName := m.TemplateRef
		if templateName == "" {
			templateName = e.Name
			spec := map[string]any{"description": m.Description, "modelConfig": map[string]any{"name": m.ModelConfigRef}, "systemPrompt": m.SystemPrompt}
			var tools []any
			for _, t := range m.Tools {
				b := map[string]any{"server": map[string]any{"kind": "RemoteMCPServer", "name": t.Server}, "requireApproval": t.RequireApproval}
				if len(t.Tools) > 0 {
					b["tools"] = t.Tools
				}
				tools = append(tools, map[string]any{"mcp": b})
			}
			if len(tools) > 0 {
				spec["tools"] = tools
			}
			var plugins []any
			for _, p := range m.Skills {
				plugins = append(plugins, map[string]any{"source": map[string]any{"oci": p.OCI}, "skills": p.Skills})
			}
			if len(plugins) > 0 {
				spec["plugins"] = plugins
			}
			resources = append(resources, docFile{"agenttemplate.yaml", map[string]any{"apiVersion": kagentAPI, "kind": "AgentTemplate", "metadata": meta(templateName), "spec": spec}})
		}
		spec := map[string]any{"template": map[string]any{"ref": map[string]any{"name": templateName}}, "harnessRef": map[string]any{"name": m.HarnessRef}}
		if len(m.EgressPolicyRefs) > 0 {
			var refs []any
			for _, r := range m.EgressPolicyRefs {
				refs = append(refs, map[string]any{"name": r})
			}
			spec["egressPolicyRefs"] = refs
		}
		resources = append(resources, docFile{"agent.yaml", map[string]any{"apiVersion": kagentAPI, "kind": "Agent", "metadata": meta(e.Name), "spec": spec}})
	case KindSkill:
		if !isDNSName(target) {
			return nil, invalid("installing a skill needs the AgentTemplate it joins")
		}
		// CRDs have no strategic-merge keys, so the plugin is appended with a
		// JSON patch instead of replacing the template's other plugins.
		patches = append(patches, map[string]any{
			"target": map[string]any{"group": "api.kagent.dev", "version": "v1alpha3", "kind": "AgentTemplate", "name": target},
			"patch": mustYAML([]any{map[string]any{"op": "add", "path": "/spec/plugins/-", "value": map[string]any{
				"source": map[string]any{"oci": v.OCIRef}, "skills": []string{e.Name}}}}),
		})
	case KindMCPServer:
		var m MCPServerManifest
		if err := json.Unmarshal(v.Manifest, &m); err != nil {
			return nil, err
		}
		spec := map[string]any{"description": m.Description, "protocol": m.Protocol, "url": m.URL}
		if len(m.ActorJWTAudiences) > 0 {
			spec["actorJwt"] = map[string]any{"audiences": m.ActorJWTAudiences, "expirationSeconds": 900}
		}
		resources = append(resources, docFile{"remotemcpserver.yaml", map[string]any{"apiVersion": kagentAPI, "kind": "RemoteMCPServer", "metadata": meta(e.Name), "spec": spec}})
		if len(m.Egress) > 0 {
			var dests []any
			for _, eg := range m.Egress {
				d := map[string]any{"origin": eg.Origin}
				if s := eg.SecretRef; s != nil {
					auth := map[string]any{"header": s.Header, "secretKeyRef": map[string]any{"name": s.Name, "key": s.Key}}
					if s.Prefix != "" {
						auth["prefix"] = s.Prefix
					}
					d["authentication"] = auth
				}
				dests = append(dests, d)
			}
			resources = append(resources, docFile{"egresspolicy.yaml", map[string]any{"apiVersion": kagentAPI, "kind": "EgressPolicy", "metadata": meta(e.Name), "spec": map[string]any{"destinations": dests}}})
		}
		// Policy entries: the approval policy kinds for this server's tools,
		// to fold into Workbench's reviewed approval policy.
		byKind := map[policy.Kind][]string{}
		for _, t := range m.Tools {
			if t.PolicyClass != policy.Ordinary {
				byKind[t.PolicyClass] = append(byKind[t.PolicyClass], t.Name)
			}
		}
		var kinds []any
		for _, k := range []policy.Kind{policy.ProductionDeploy, policy.IAMChange, policy.DataDeletion, policy.NewSpend} {
			if len(byKind[k]) > 0 {
				kinds = append(kinds, map[string]any{"kind": k, "rules": []any{map[string]any{"tools": byKind[k]}}})
			}
		}
		records = append(records, docFile{"policy-entries.yaml", map[string]any{"apiVersion": workbenchAPI, "kind": "PolicyEntries",
			"metadata": map[string]any{"name": e.Name, "crew": c.ID}, "server": e.Name, "kinds": kinds}})
	case KindWorkflow:
		var m WorkflowManifest
		if err := json.Unmarshal(v.Manifest, &m); err != nil {
			return nil, err
		}
		if m.IsGraph() {
			// The graph form is recorded whole; its source's match becomes
			// routing rules to the first bots after the source.
			records = append(records, docFile{"workflow.yaml", map[string]any{"apiVersion": workbenchAPI, "kind": "Workflow",
				"metadata": map[string]any{"name": e.Name, "crew": c.ID, "namespace": c.Namespace, "libraryRef": v.OCIRef},
				"spec":     map[string]any{"description": m.Description, "nodes": m.Nodes, "edges": m.Edges}}})
			source, bots := entryRoute(m.Graph())
			var rules []any
			for _, b := range bots {
				rule := map[string]any{"bot": b}
				if len(source.Match) > 0 {
					rule["match"] = source.Match
				}
				rules = append(rules, rule)
			}
			name := ""
			if source.Trigger != nil {
				name = source.Trigger.Source
			}
			records = append(records, docFile{"routing-rules.yaml", map[string]any{"apiVersion": workbenchAPI, "kind": "RoutingRules",
				"metadata": map[string]any{"name": e.Name, "crew": c.ID}, "source": name, "rules": rules}})
			break
		}
		records = append(records, docFile{"bot.yaml", map[string]any{"apiVersion": workbenchAPI, "kind": "Bot",
			"metadata": map[string]any{"name": m.Bot, "crew": c.ID, "namespace": c.Namespace, "libraryRef": v.OCIRef},
			"spec": map[string]any{"description": m.Description, "agent": m.Agent, "trigger": m.Trigger, "steps": m.Steps,
				"verification": m.Verification, "writeBack": m.WriteBack, "heartbeat": m.Heartbeat}}})
		var rules []any
		for _, r := range m.Routing {
			rules = append(rules, map[string]any{"match": r.Match, "bot": m.Bot})
		}
		source := ""
		if m.Trigger != nil {
			source = m.Trigger.Source
		}
		records = append(records, docFile{"routing-rules.yaml", map[string]any{"apiVersion": workbenchAPI, "kind": "RoutingRules",
			"metadata": map[string]any{"name": m.Bot, "crew": c.ID}, "source": source, "rules": rules}})
	case KindAppView:
		var m AppViewManifest
		if err := json.Unmarshal(v.Manifest, &m); err != nil {
			return nil, err
		}
		records = append(records, docFile{"app-view.yaml", map[string]any{"apiVersion": workbenchAPI, "kind": "AppView",
			"metadata": map[string]any{"name": e.Name, "crew": c.ID, "libraryRef": v.OCIRef}, "spec": m}})
	default:
		return nil, invalid("unknown kind %q", kind)
	}

	dir := InstallDir(c, kind, e.Name)
	out := map[string]string{}
	comp := map[string]any{"apiVersion": "kustomize.config.k8s.io/v1alpha1", "kind": "Component"}
	var names []string
	for _, f := range resources {
		names = append(names, f.name)
		out[path.Join(dir, f.name)] = mustYAML(f.doc)
	}
	slices.Sort(names)
	if len(names) > 0 {
		comp["resources"] = names
	}
	if len(patches) > 0 {
		comp["patches"] = patches
	}
	if len(resources) > 0 || len(patches) > 0 {
		out[path.Join(dir, "kustomization.yaml")] = header(e, v) + mustYAML(comp)
	}
	for _, f := range records {
		out[path.Join(dir, f.name)] = header(e, v) + mustYAML(f.doc)
	}
	for p, body := range out {
		if !strings.HasPrefix(body, "#") {
			out[p] = header(e, v) + body
		}
	}
	return out, nil
}

type docFile struct {
	name string
	doc  any
}

func header(e store.LibraryEntry, v store.LibraryVersion) string {
	return fmt.Sprintf("# Installed from the Workbench Library: %s %s %s\n# %s\n", e.Kind, e.Name, v.Semver, v.OCIRef)
}

func mustYAML(v any) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
