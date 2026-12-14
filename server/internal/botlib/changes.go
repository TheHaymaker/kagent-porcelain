package botlib

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Changes says, in short lines for the version list, what changed from one
// version of a library bot to the next: its goal, model, tools added and
// removed, schedules, triggers, heartbeat, milestones, handoff, autonomy and
// run cap. Two versions that differ in nothing listed say so.
func Changes(prev, next bot.Definition) []string {
	var out []string
	if prev.Metadata.DisplayName != next.Metadata.DisplayName {
		out = append(out, fmt.Sprintf("Name: %q → %q", prev.Metadata.DisplayName, next.Metadata.DisplayName))
	}
	if strings.TrimSpace(prev.Spec.Goal) != strings.TrimSpace(next.Spec.Goal) {
		out = append(out, "Goal changed")
	}
	if prev.Spec.Model != next.Spec.Model {
		out = append(out, fmt.Sprintf("Model: %s → %s", orNone(prev.Spec.Model), orNone(next.Spec.Model)))
	}
	before, after := tools(prev), tools(next)
	if added := minus(after, before); len(added) > 0 {
		out = append(out, "Tools added: "+strings.Join(added, ", "))
	}
	if removed := minus(before, after); len(removed) > 0 {
		out = append(out, "Tools removed: "+strings.Join(removed, ", "))
	}
	if !slices.Equal(prev.Spec.Schedules, next.Spec.Schedules) {
		out = append(out, "Schedules changed")
	}
	if !slices.Equal(prev.Spec.Triggers, next.Spec.Triggers) {
		out = append(out, "Triggers changed")
	}
	if (prev.Spec.Heartbeat == nil) != (next.Spec.Heartbeat == nil) ||
		(prev.Spec.Heartbeat != nil && (prev.Spec.Heartbeat.Watcher != next.Spec.Heartbeat.Watcher || prev.Spec.Heartbeat.Interval != next.Spec.Heartbeat.Interval)) {
		out = append(out, "Heartbeat changed")
	}
	if !slices.Equal(prev.Spec.Milestones, next.Spec.Milestones) {
		out = append(out, "Milestones changed")
	}
	if prev.Spec.Handoff != next.Spec.Handoff {
		out = append(out, fmt.Sprintf("Hands work on: %v → %v", prev.Spec.Handoff, next.Spec.Handoff))
	}
	if level(prev) != level(next) {
		out = append(out, fmt.Sprintf("Autonomy: %s → %s (each crew keeps its own)", level(prev), level(next)))
	}
	if prev.Spec.MaxRunsPerMergeRequest != next.Spec.MaxRunsPerMergeRequest {
		out = append(out, fmt.Sprintf("Runs per merge request: %d → %d (each crew keeps its own)", prev.Spec.MaxRunsPerMergeRequest, next.Spec.MaxRunsPerMergeRequest))
	}
	if len(out) == 0 {
		out = []string{"No change to the definition"}
	}
	return out
}

func tools(d bot.Definition) []string {
	var out []string
	for _, g := range d.Spec.ToolGrants {
		for _, t := range g.Tools {
			out = append(out, g.Server+"/"+t)
		}
	}
	slices.Sort(out)
	return out
}

func minus(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func level(d bot.Definition) string {
	if d.Spec.Autonomy == "" {
		return store.AutonomySuggest
	}
	return d.Spec.Autonomy
}

func orNone(s string) string {
	if s == "" {
		return "the default"
	}
	return s
}

func publishedAt(v store.LibraryVersion) time.Time {
	if v.PublishedAt != nil {
		return *v.PublishedAt
	}
	return v.CreatedAt
}
