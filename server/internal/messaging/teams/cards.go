package teams

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/thehaymaker/kagent-porcelain/server/internal/messaging"
)

// Adaptive Card settings. Teams renders schema 1.5 on desktop, web and mobile.
const (
	cardContentType = "application/vnd.microsoft.card.adaptive"
	cardSchema      = "http://adaptivecards.io/schemas/adaptive-card.json"
	cardVersion     = "1.5"
	// maxText keeps a message under Teams' ~28 KB activity limit.
	maxText = 20000
	// maxDepth stops a surface whose components contain each other.
	maxDepth = 12
)

// Renderer draws messaging updates as Teams activities: text as markdown
// messages, everything else as Adaptive Cards. Each of the catalogue's
// components has a mapping; anything else falls back to its text.
type Renderer struct {
	// BaseURL is the web app's address, for "open in Workbench" links.
	BaseURL string
}

var _ messaging.Renderer = Renderer{}

type obj = map[string]any

// Render implements messaging.Renderer.
func (r Renderer) Render(u messaging.OutboundUpdate) (json.RawMessage, error) {
	switch u.Kind {
	case messaging.UpdateTyping:
		return json.Marshal(obj{"type": "typing"})
	case messaging.UpdateText:
		return json.Marshal(obj{"type": "message", "textFormat": "markdown", "text": clip(u.Text)})
	case messaging.UpdateNotice, messaging.UpdateSignIn:
		return message(r.noticeCard(u), u.Title)
	case messaging.UpdateApproval:
		if u.Approval == nil {
			return nil, fmt.Errorf("teams: approval update without an approval")
		}
		return message(ApprovalCard(*u.Approval), u.Approval.Title)
	case messaging.UpdateSurface:
		if u.Surface == nil {
			return nil, fmt.Errorf("teams: surface update without a surface")
		}
		return message(r.SurfaceCard(u.Surface, u.Approvals), "")
	}
	return nil, fmt.Errorf("teams: cannot render %q", u.Kind)
}

func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxText {
		return s
	}
	return string([]rune(s)[:maxText]) + "\n\n… (the rest is in Workbench)"
}

func message(card obj, summary string) (json.RawMessage, error) {
	m := obj{"type": "message", "attachments": []any{obj{"contentType": cardContentType, "content": card}}}
	if summary != "" {
		m["summary"] = summary
	}
	return json.Marshal(m)
}

func card(body []any, actions []any) obj {
	c := obj{"type": "AdaptiveCard", "$schema": cardSchema, "version": cardVersion, "body": body,
		"msteams": obj{"width": "Full"}}
	if len(actions) > 0 {
		c["actions"] = actions
	}
	return c
}

func textBlock(text string, extra ...any) obj {
	b := obj{"type": "TextBlock", "text": text, "wrap": true}
	for i := 0; i+1 < len(extra); i += 2 {
		b[extra[i].(string)] = extra[i+1]
	}
	return b
}

func openURL(title, u string) obj { return obj{"type": "Action.OpenUrl", "title": title, "url": u} }

func httpsURL(u string) bool {
	p, err := url.Parse(u)
	return err == nil && p.Scheme == "https" && p.Host != ""
}

func (r Renderer) noticeCard(u messaging.OutboundUpdate) obj {
	var body []any
	if u.Title != "" {
		body = append(body, textBlock(u.Title, "weight", "Bolder", "size", "Medium"))
	}
	if u.Text != "" {
		body = append(body, textBlock(clip(u.Text)))
	}
	var actions []any
	if httpsURL(u.Link) {
		title := "Open in Workbench"
		if u.Kind == messaging.UpdateSignIn {
			title = "Link my account"
		}
		actions = append(actions, openURL(title, u.Link))
	}
	return card(body, actions)
}

// ApprovalCard draws an approval as the approval service described it to
// one viewer. Approve and Refuse appear only when that viewer may decide;
// they submit the approval's id and the verdict, nothing else. The server
// fetches the approval and checks the decider again when they arrive.
func ApprovalCard(v messaging.ApprovalView) obj {
	body := []any{textBlock(v.Title, "weight", "Bolder", "size", "Medium")}
	if v.Summary != "" {
		body = append(body, textBlock(v.Summary))
	}
	facts := []any{}
	fact := func(t, val string) {
		if val != "" {
			facts = append(facts, obj{"title": t, "value": val})
		}
	}
	fact("Requested by", v.Requester)
	fact("Kind", strings.ReplaceAll(v.Kind, "_", " "))
	fact("Tools", strings.Join(v.Calls, ", "))
	fact("State", v.State)
	fact("Decided by", v.DecidedBy)
	fact("Reason", v.Reason)
	body = append(body, obj{"type": "FactSet", "facts": facts})
	var actions []any
	switch {
	case v.MayDecide:
		placeholder := "Reason (optional)"
		if v.ReasonRequired {
			placeholder = "Reason (required to refuse)"
		}
		body = append(body, obj{"type": "Input.Text", "id": "reason", "placeholder": placeholder, "isMultiline": true, "maxLength": 2000})
		actions = append(actions,
			obj{"type": "Action.Submit", "title": "Approve", "style": "positive",
				"data": obj{"wb": messaging.ActionDecide, "approvalId": v.ID, "verdict": "approve"}},
			obj{"type": "Action.Submit", "title": "Refuse", "style": "destructive",
				"data": obj{"wb": messaging.ActionDecide, "approvalId": v.ID, "verdict": "refuse"}})
	case v.State == "pending" && len(v.WaitingOn) > 0:
		body = append(body, textBlock("Waiting for someone in "+strings.Join(v.WaitingOn, ", ")+" to decide.", "isSubtle", true))
	case v.State == "pending":
		body = append(body, textBlock("Waiting for a decision.", "isSubtle", true))
	}
	if httpsURL(v.Link) {
		actions = append(actions, openURL("Open in Workbench", v.Link))
	}
	return card(body, actions)
}

// SurfaceCard draws an A2UI surface from Workbench's catalogue.
func (r Renderer) SurfaceCard(s *messaging.Surface, approvals map[string]messaging.ApprovalView) obj {
	d := drawer{r: r, s: s, approvals: approvals, seen: map[string]bool{}}
	root := s.Root()
	body := d.component(root, 0)
	if len(body) == 0 {
		body = []any{textBlock("(The agent sent an empty card.)", "isSubtle", true)}
	}
	return card(body, nil)
}

type drawer struct {
	r         Renderer
	s         *messaging.Surface
	approvals map[string]messaging.ApprovalView
	seen      map[string]bool
}

func (d *drawer) children(c obj, depth int) []any {
	var out []any
	for _, id := range messaging.ChildIDs(c) {
		out = append(out, d.component(id, depth+1)...)
	}
	return out
}

// component draws one component and its children as Adaptive Card elements.
func (d *drawer) component(id string, depth int) []any {
	c, ok := d.s.Components[id]
	if !ok || depth > maxDepth || d.seen[id] {
		return nil
	}
	d.seen[id] = true
	defer delete(d.seen, id)
	s := d.s
	switch c["component"] {
	case "Text":
		return []any{textVariant(s.String(c["text"]), c["variant"])}
	case "Column":
		box := obj{"type": "Container", "items": nonNil(d.children(c, depth))}
		if a := alignment(c["align"]); a != "" {
			box["horizontalAlignment"] = a
		}
		return []any{box}
	case "Row":
		var cols []any
		for _, child := range messaging.ChildIDs(c) {
			items := d.component(child, depth+1)
			if len(items) == 0 {
				continue
			}
			cols = append(cols, obj{"type": "Column", "width": "auto", "items": items})
		}
		if len(cols) == 0 {
			return nil
		}
		return []any{obj{"type": "ColumnSet", "columns": cols}}
	case "Card":
		return []any{obj{"type": "Container", "style": "emphasis", "items": nonNil(d.children(c, depth))}}
	case "Divider":
		return []any{obj{"type": "Container", "separator": true, "spacing": "Medium", "items": []any{}}}
	case "Link":
		label, u := s.String(c["label"]), s.String(c["url"])
		if !httpsURL(u) {
			return []any{textBlock(label)}
		}
		return []any{obj{"type": "ActionSet", "actions": []any{openURL(label, u)}}}
	case "Button":
		return d.button(id, c)
	case "ApprovalCard":
		return d.approval(c)
	case "Progress":
		return d.progress(c)
	case "DeployPreview":
		return d.deployPreview(c)
	case "AppCard":
		return d.appCard(c)
	case "PreviewCard":
		return d.previewCard(c)
	case "TryItCard":
		return d.tryItCard(c)
	case "GoalCard":
		return d.goalCard(c)
	case "BoardCard":
		return d.boardCard(c)
	case "SetupCard":
		return d.setupCard(c)
	case "CostSummary":
		return d.costSummary(c)
	case "Table":
		return d.table(c)
	case "Chart":
		return d.chart(c)
	case "ReportCard":
		return d.reportCard(c)
	}
	return d.fallback(c, depth)
}

func nonNil(items []any) []any {
	if items == nil {
		return []any{}
	}
	return items
}

func textVariant(text string, variant any) obj {
	switch variant {
	case "h1":
		return textBlock(text, "size", "ExtraLarge", "weight", "Bolder")
	case "h2":
		return textBlock(text, "size", "Large", "weight", "Bolder")
	case "h3":
		return textBlock(text, "size", "Medium", "weight", "Bolder")
	case "caption":
		return textBlock(text, "size", "Small", "isSubtle", true)
	}
	return textBlock(text)
}

func alignment(v any) string {
	switch v {
	case "center":
		return "Center"
	case "end":
		return "Right"
	case "start":
		return "Left"
	}
	return ""
}

func (d *drawer) button(id string, c obj) []any {
	act, _ := c["action"].(map[string]any)
	ev, _ := act["event"].(map[string]any)
	name, _ := ev["name"].(string)
	label := d.s.String(c["label"])
	if name == "" {
		return []any{textBlock(label)}
	}
	data := obj{"wb": messaging.ActionComponent, "surfaceId": d.s.ID, "componentId": id, "event": name}
	if ctx, ok := ev["context"].(map[string]any); ok {
		data["context"] = ctx
	}
	a := obj{"type": "Action.Submit", "title": label, "data": data}
	switch c["variant"] {
	case "primary":
		a["style"] = "positive"
	case "danger":
		a["style"] = "destructive"
	}
	return []any{obj{"type": "ActionSet", "actions": []any{a}}}
}

// approval draws an ApprovalCard component from the server's view of the
// approval. The agent's own title and summary are shown only when there is
// no view (the viewer may not see it), and then without buttons.
func (d *drawer) approval(c obj) []any {
	id, _ := c["approvalId"].(string)
	if v, ok := d.approvals[id]; ok {
		ac := ApprovalCard(v)
		items := ac["body"].([]any)
		if actions, ok := ac["actions"].([]any); ok {
			items = append(items, obj{"type": "ActionSet", "actions": actions})
		}
		return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
	}
	title := firstNonEmpty(d.s.String(c["title"]), "An approval")
	items := []any{textBlock(title, "weight", "Bolder")}
	if sum := d.s.String(c["summary"]); sum != "" {
		items = append(items, textBlock(sum))
	}
	items = append(items, textBlock("Open Workbench to see this approval ("+id+").", "isSubtle", true))
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

var stepMarks = map[string]string{"pending": "○", "running": "◐", "done": "✓", "failed": "✗", "skipped": "–"}

func (d *drawer) progress(c obj) []any {
	var items []any
	if t := d.s.String(c["title"]); t != "" {
		items = append(items, textBlock(t, "weight", "Bolder"))
	}
	steps, _ := c["steps"].([]any)
	for _, raw := range steps {
		st, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		state, _ := st["state"].(string)
		label, _ := st["label"].(string)
		line := firstNonEmpty(stepMarks[state], "•") + " " + label
		if detail, _ := st["detail"].(string); detail != "" {
			line += " — " + detail
		}
		b := textBlock(line, "spacing", "Small")
		switch state {
		case "failed":
			b["color"] = "Attention"
		case "done":
			b["color"] = "Good"
		case "pending", "skipped":
			b["isSubtle"] = true
		}
		items = append(items, b)
	}
	if p, ok := d.s.Number(c["percent"]); ok {
		items = append(items, textBlock(fmt.Sprintf("%d%% done", int(math.Round(p))), "isSubtle", true))
	}
	return []any{obj{"type": "Container", "items": nonNil(items)}}
}

func (d *drawer) deployPreview(c obj) []any {
	name := d.s.String(c["appName"])
	env, _ := c["environment"].(string)
	status, _ := c["status"].(string)
	items := []any{textBlock(name+" in "+env, "weight", "Bolder")}
	facts := []any{obj{"title": "Status", "value": status}}
	if rev, _ := c["revision"].(string); rev != "" {
		facts = append(facts, obj{"title": "Revision", "value": rev})
	}
	items = append(items, obj{"type": "FactSet", "facts": facts})
	var actions []any
	if u, _ := c["url"].(string); httpsURL(u) {
		actions = append(actions, openURL("Try it", u))
	}
	if u, _ := c["logsUrl"].(string); httpsURL(u) {
		actions = append(actions, openURL("Logs", u))
	}
	if len(actions) > 0 {
		items = append(items, obj{"type": "ActionSet", "actions": actions})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

func (d *drawer) appCard(c obj) []any {
	id, _ := c["appId"].(string)
	items := []any{textBlock(firstNonEmpty(d.s.String(c["name"]), id), "weight", "Bolder")}
	if desc := d.s.String(c["description"]); desc != "" {
		items = append(items, textBlock(desc))
	}
	if base := d.r.BaseURL; httpsURL(base) && id != "" {
		items = append(items, obj{"type": "ActionSet", "actions": []any{
			openURL("Open app", strings.TrimRight(base, "/")+"/apps/"+url.PathEscape(id))}})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

// previewCard names the app and links to its page in Workbench. The live
// thumbnail and the site's address come from the AppService, so Teams gets
// no image and no address taken from the agent.
func (d *drawer) previewCard(c obj) []any {
	id, _ := c["appId"].(string)
	env, _ := c["environment"].(string)
	if env != "production" {
		env = "preview"
	}
	items := []any{textBlock(firstNonEmpty(d.s.String(c["title"]), id), "weight", "Bolder"),
		textBlock("The "+env+" version, to try in Workbench.", "isSubtle", true)}
	if base := d.r.BaseURL; httpsURL(base) && id != "" {
		items = append(items, obj{"type": "ActionSet", "actions": []any{
			openURL("Open the app", strings.TrimRight(base, "/")+"/apps/"+url.PathEscape(id))}})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

// tryItCard lists the phase's "You can try" steps and links to the app in
// Workbench, where the preview, the checks and Ask for a change are.
func (d *drawer) tryItCard(c obj) []any {
	id, _ := c["appId"].(string)
	items := []any{textBlock(firstNonEmpty(d.s.String(c["title"]), "Ready to try"), "weight", "Bolder")}
	if steps, _ := c["steps"].([]any); len(steps) > 0 {
		items = append(items, textBlock("You can try", "isSubtle", true))
		n := 0
		for _, s := range steps {
			if str, _ := s.(string); str != "" && n < 8 {
				n++
				items = append(items, textBlock(fmt.Sprintf("%d. %s", n, str)))
			}
		}
	}
	if base := d.r.BaseURL; httpsURL(base) && id != "" {
		items = append(items, obj{"type": "ActionSet", "actions": []any{
			openURL("Try it in Workbench", strings.TrimRight(base, "/")+"/apps/"+url.PathEscape(id))}})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

// goalCard points at a goal on the board. Its steps, readiness and Start
// come from Workbench, so the card only names the goal and links there.
func (d *drawer) goalCard(c obj) []any {
	id, _ := c["goalId"].(string)
	items := []any{textBlock(firstNonEmpty(d.s.String(c["title"]), "A goal"), "weight", "Bolder")}
	if sum := d.s.String(c["summary"]); sum != "" {
		items = append(items, textBlock(sum))
	}
	if base := d.r.BaseURL; httpsURL(base) && id != "" {
		items = append(items, textBlock("Check it and start it in Workbench.", "isSubtle", true),
			obj{"type": "ActionSet", "actions": []any{
				openURL("Open the goal", strings.TrimRight(base, "/")+"/board?goal="+url.QueryEscape(id))}})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

// setupCard names a setup run and links to it in Workbench, where its plan
// and steps are live and a maintainer presses Start: Teams never starts
// one, and no token is ever in a card.
func (d *drawer) setupCard(c obj) []any {
	id, _ := c["setupId"].(string)
	items := []any{textBlock(firstNonEmpty(d.s.String(c["title"]), "Connect a GitLab project"), "weight", "Bolder")}
	if base := d.r.BaseURL; httpsURL(base) && id != "" {
		items = append(items, textBlock("Check the plan and start it in Workbench.", "isSubtle", true),
			obj{"type": "ActionSet", "actions": []any{
				openURL("Open the setup", strings.TrimRight(base, "/")+"/integrations/setup/"+url.PathEscape(id))}})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

// boardCard names a goal's board and links to it: the lanes are live in
// Workbench, and a card in Teams would be out of date at once.
func (d *drawer) boardCard(c obj) []any {
	id, _ := c["goalId"].(string)
	items := []any{textBlock(firstNonEmpty(d.s.String(c["title"]), "The goal's board"), "weight", "Bolder")}
	if base := d.r.BaseURL; httpsURL(base) && id != "" {
		items = append(items, textBlock("Its steps and checks are live in Workbench.", "isSubtle", true),
			obj{"type": "ActionSet", "actions": []any{
				openURL("Open the board", strings.TrimRight(base, "/")+"/board?goal="+url.QueryEscape(id))}})
	}
	return []any{obj{"type": "Container", "style": "emphasis", "items": items}}
}

func (d *drawer) costSummary(c obj) []any {
	var items []any
	title := firstNonEmpty(d.s.String(c["title"]), "Cost")
	if period, _ := c["period"].(string); period != "" {
		title += " (" + period + ")"
	}
	items = append(items, textBlock(title, "weight", "Bolder"))
	var facts []any
	lines, _ := c["lines"].([]any)
	for _, raw := range lines {
		l, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		label, _ := l["label"].(string)
		cents, _ := l["cents"].(float64)
		facts = append(facts, obj{"title": label, "value": dollars(cents)})
	}
	if total, ok := d.s.Number(c["totalCents"]); ok {
		facts = append(facts, obj{"title": "Total", "value": dollars(total)})
	}
	if limit, ok := d.s.Number(c["limitCents"]); ok {
		facts = append(facts, obj{"title": "Limit", "value": dollars(limit)})
	}
	items = append(items, obj{"type": "FactSet", "facts": nonNil(facts)})
	return []any{obj{"type": "Container", "items": items}}
}

func dollars(cents float64) string { return fmt.Sprintf("$%.2f", cents/100) }

// maxTableRows keeps a Table or Chart card short; the rest is in Workbench.
const maxTableRows = 20

// cell formats one table value the way the web renderer does.
func cell(v any, format string) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		switch format {
		case "cents":
			return dollars(x)
		case "percent":
			return strconv.FormatFloat(x, 'f', -1, 64) + "%"
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

// grid draws a header and rows as an Adaptive Card Table, at most
// maxTableRows rows, with a note when rows were left out.
func grid(title string, header []string, rows [][]string, empty string) []any {
	var items []any
	if title != "" {
		items = append(items, textBlock(title, "weight", "Bolder"))
	}
	if len(rows) == 0 {
		items = append(items, textBlock(firstNonEmpty(empty, "Nothing to show yet."), "isSubtle", true))
		return []any{obj{"type": "Container", "items": items}}
	}
	cols := make([]any, len(header))
	for i := range header {
		cols[i] = obj{"width": 1}
	}
	line := func(cells []string) obj {
		out := make([]any, len(header))
		for i := range header {
			text := ""
			if i < len(cells) {
				text = cells[i]
			}
			out[i] = obj{"type": "TableCell", "items": []any{textBlock(text)}}
		}
		return obj{"type": "TableRow", "cells": out}
	}
	trs := []any{line(header)}
	for _, r := range rows[:min(len(rows), maxTableRows)] {
		trs = append(trs, line(r))
	}
	items = append(items, obj{"type": "Table", "columns": cols, "rows": trs, "firstRowAsHeader": true})
	if more := len(rows) - maxTableRows; more > 0 {
		items = append(items, textBlock(fmt.Sprintf("… and %d more rows in Workbench", more), "size", "Small", "isSubtle", true))
	}
	return []any{obj{"type": "Container", "items": items}}
}

func (d *drawer) table(c obj) []any {
	cols, _ := c["columns"].([]any)
	var keys, formats, header []string
	for _, raw := range cols {
		col, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		k, _ := col["key"].(string)
		l, _ := col["label"].(string)
		f, _ := col["format"].(string)
		keys, formats, header = append(keys, k), append(formats, f), append(header, l)
	}
	list, _ := d.s.Value(c["rows"]).([]any)
	var rows [][]string
	for _, raw := range list {
		r, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		line := make([]string, len(keys))
		for i, k := range keys {
			line[i] = cell(r[k], formats[i])
		}
		rows = append(rows, line)
	}
	empty, _ := c["emptyText"].(string)
	return grid(d.s.String(c["title"]), header, rows, empty)
}

// reportCard draws a ReportCard as its figures and where they were read
// from. Sending it weekly or making it a dashboard is asked for in words.
func (d *drawer) reportCard(c obj) []any {
	items := d.chart(c)
	if src, _ := c["source"].(string); src != "" {
		items = append(items, textBlock("Read-only query of "+src, "isSubtle", true, "size", "Small"))
	}
	return items
}

// chart draws a Chart's figures as a table (one row per label, one column
// per series): Teams cards have no chart that every client draws.
func (d *drawer) chart(c obj) []any {
	labels, _ := d.s.Value(c["labels"]).([]any)
	series, _ := d.s.Value(c["series"]).([]any)
	format, _ := c["format"].(string)
	header := []string{""}
	var values [][]any
	for _, raw := range series {
		sr, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _ := sr["name"].(string)
		vals, _ := d.s.Value(sr["values"]).([]any)
		header, values = append(header, name), append(values, vals)
	}
	var rows [][]string
	if len(values) > 0 {
		for i, l := range labels {
			label, _ := l.(string)
			line := []string{label}
			for _, vals := range values {
				var v any
				if i < len(vals) {
					v = vals[i]
				}
				line = append(line, cell(v, format))
			}
			rows = append(rows, line)
		}
	}
	empty, _ := c["emptyText"].(string)
	return grid(d.s.String(c["title"]), header, rows, empty)
}

// fallback draws a component Teams has no mapping for as its text, so
// nothing an agent says is lost even when it cannot be drawn.
func (d *drawer) fallback(c obj, depth int) []any {
	keys := make([]string, 0, len(c))
	for k := range c {
		if k != "id" && k != "component" && k != "children" && k != "child" && k != "action" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if s := d.s.String(c[k]); s != "" {
			if _, isMap := d.s.Value(c[k]).(map[string]any); !isMap {
				parts = append(parts, s)
			}
		}
	}
	name, _ := c["component"].(string)
	items := []any{}
	if len(parts) > 0 {
		items = append(items, textBlock(strings.Join(parts, " · ")))
	}
	items = append(items, textBlock("("+name+" is shown in Workbench)", "size", "Small", "isSubtle", true))
	items = append(items, d.children(c, depth)...)
	return []any{obj{"type": "Container", "items": items}}
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
