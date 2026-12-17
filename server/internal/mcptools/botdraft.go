package mcptools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/thehaymaker/kagent-porcelain/server/internal/bot"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// A new bot from a conversation (the agent builder). A person describes a
// job; the agent builder works out what the bot needs, checks it against
// what the person's crew allows, and saves it as a draft the person owns,
// exactly as Bots > New bot would. It never turns a bot on: a draft does
// nothing until its owner resumes it on the bot's page. And it can grant
// only what the crew may already use: a tool the crew lacks is a crew
// maintainer's to add, in the Library (crews are a security boundary).

const (
	// ToolBotOptions lists what a new bot in a crew can be made of.
	ToolBotOptions = "bot_options"
	// ToolBotDraft checks, or saves, a new bot as a draft.
	ToolBotDraft = "bot_draft"
)

// BotOptionsInput is bot_options' input.
type BotOptionsInput struct {
	Crew string `json:"crew,omitempty" jsonschema:"the crew's ID or short name; leave out when the person is in one crew"`
}

// BotTemplateOut is a template a new bot can start from.
type BotTemplateOut struct {
	Name        string            `json:"name"`
	DisplayName string            `json:"displayName,omitempty"`
	Goal        string            `json:"goal"`
	Autonomy    string            `json:"autonomy"`
	ToolGrants  []store.ToolGrant `json:"toolGrants"`
	Schedules   int               `json:"schedules,omitempty"`
}

// BotNameOut is a bot the crew already has, so a new one is named apart.
type BotNameOut struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Status      string `json:"status"`
}

// BotOptionsOutput is bot_options' result.
type BotOptionsOutput struct {
	CrewID string `json:"crewId"`
	Crew   string `json:"crew"`
	// MaxAutonomy is the crew's ceiling: suggest, draft or ready.
	MaxAutonomy string `json:"maxAutonomy"`
	// Models the crew's bots may run on. Empty means any model the
	// gateway serves; leave model out to use DefaultModel.
	Models       []string `json:"models"`
	DefaultModel string   `json:"defaultModel,omitempty"`
	// Tools the crew may use ("*" is every tool of the server). A new
	// bot can be granted these and nothing else.
	Tools     []WorkflowTool   `json:"tools"`
	Templates []BotTemplateOut `json:"templates"`
	Bots      []BotNameOut     `json:"bots"`
}

// BotDraftInput is bot_draft's input.
type BotDraftInput struct {
	Crew string `json:"crew,omitempty" jsonschema:"the crew's ID or short name; leave out when the person is in one crew"`
	// BotID revises a draft this tool made earlier.
	BotID string `json:"botId,omitempty" jsonschema:"a draft to change, from an earlier bot_draft; leave out for a new bot"`
	// Template starts from one of bot_options' templates; empty is a
	// bot of its own, whose instructions are its goal.
	Template    string            `json:"template,omitempty" jsonschema:"a template's name from bot_options, or leave out for a bot of its own"`
	Name        string            `json:"name,omitempty" jsonschema:"for a new bot: 3 to 40 lower-case letters, digits and hyphens, starting with a letter"`
	DisplayName string            `json:"displayName,omitempty" jsonschema:"the name people see, up to 80 characters"`
	Goal        string            `json:"goal,omitempty" jsonschema:"what the bot is for and how it works, in plain words, up to 4000 characters; a bot of its own runs on these as its instructions"`
	Model       string            `json:"model,omitempty" jsonschema:"one of bot_options' models; leave out for the crew's default"`
	ToolGrants  []store.ToolGrant `json:"toolGrants,omitempty" jsonschema:"the complete list of tools the bot may use, only from bot_options' tools; leave out to keep a template's"`
	Schedules   []ScheduleIn      `json:"schedules,omitempty" jsonschema:"when it runs by itself, if ever"`
	Autonomy    string            `json:"autonomy,omitempty" jsonschema:"suggest (comments only, the default), draft (its own branch and draft merge requests) or ready; at most the crew's maxAutonomy"`
	Milestones  []bot.Milestone   `json:"milestones,omitempty" jsonschema:"what done looks like, each with a short id and a title"`
	// CheckOnly runs every check and saves nothing.
	CheckOnly bool `json:"checkOnly,omitempty" jsonschema:"true to check a new bot without saving it"`
}

// BotDraftOutput is bot_draft's result.
type BotDraftOutput struct {
	// Status is checked (CheckOnly, nothing saved), draft (saved) or
	// invalid (nothing saved; see Problems).
	Status   string   `json:"status"`
	BotID    string   `json:"botId,omitempty"`
	Name     string   `json:"name,omitempty"`
	Agent    string   `json:"agent,omitempty"`
	OpenAt   string   `json:"openAt,omitempty"`
	Valid    bool     `json:"valid"`
	Problems []string `json:"problems"`
	Message  string   `json:"message"`
	// Document is a checked bot as Import a bot on the Bots page takes it,
	// so a person can save what a bot checked for them.
	Document string `json:"document,omitempty"`
}

func (t *Tools) registerBotDrafts(s *mcp.Server) {
	if t.Bots == nil {
		return
	}
	no := new(false)
	mcp.AddTool(s, &mcp.Tool{Name: ToolBotOptions, Title: "What a new bot can use",
		Description: "List what a new bot in one of the person's crews can be made of: the templates it can start from, the tools the crew may use, " +
			"the models it may run on, the crew's autonomy ceiling and the names its bots already have. Call it before bot_draft. In a bot's own conversation it lists the bot's crew.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no}}, t.botOptions)
	mcp.AddTool(s, &mcp.Tool{Name: ToolBotDraft, Title: "Draft a bot",
		Description: "Check a new bot (checkOnly true), save it as a draft the person owns in their crew, or change a draft saved earlier (botId). " +
			"It never turns a bot on: nothing runs until the person activates it on its page. It grants only tools the crew may already use; " +
			"a problem naming a tool the crew may not use means a crew maintainer must add it in the Library first. " +
			"In a bot's own conversation only checkOnly works: a bot checks a proposed bot, and the person who asked saves it. " +
			"Returns problems to fix, every one at once, and where to open the bot.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no, OpenWorldHint: no}}, t.botDraft)
}

// draftCrew is the crew a bot drafting call is for. In a bot's own
// conversation (the crew's Agent builder bot) it is the bot's crew and no
// other, and only when looking is allowed: bots do not make bots, so a bot
// may list options and check a definition, and a person saves it.
func (t *Tools) draftCrew(ctx context.Context, ref string, botMayLook bool) (store.Crew, string, error) {
	c, err := t.runtime(ctx)
	if err != nil {
		return store.Crew{}, "", err
	}
	if t.isBotSession(ctx) {
		if !botMayLook {
			return store.Crew{}, "", errors.New("this is a bot's conversation, and bots do not make bots: check the bot with checkOnly, and the person who asked saves it")
		}
		b, err := t.Bots.ForSession(ctx, c.RuntimeSessionID)
		if err != nil || b.CrewID == "" {
			return store.Crew{}, "", errors.New("this bot is not in a crew")
		}
		cr, err := t.Store.GetCrew(ctx, b.CrewID)
		if err != nil || cr.Archived {
			return store.Crew{}, "", errors.New("this bot's crew could not be read just now")
		}
		if ref = strings.TrimSpace(ref); ref != "" && ref != cr.ID && ref != cr.Slug {
			return store.Crew{}, "", errors.New("a bot works only in its own crew; leave crew out")
		}
		return cr, c.CreatorID, nil
	}
	cr, err := t.crewFor(ctx, c, ref, "a bot")
	return cr, c.CreatorID, err
}

func (t *Tools) botOptions(ctx context.Context, _ *mcp.CallToolRequest, in BotOptionsInput) (*mcp.CallToolResult, BotOptionsOutput, error) {
	cr, _, err := t.draftCrew(ctx, in.Crew, true)
	if err != nil {
		return nil, BotOptionsOutput{}, err
	}
	out := BotOptionsOutput{CrewID: cr.ID, Crew: cr.Name, MaxAutonomy: bot.CrewDefaultAutonomy,
		Models: []string{}, Tools: []WorkflowTool{}, Templates: []BotTemplateOut{}, Bots: []BotNameOut{}}
	if t.Bots.CrewTools != nil {
		if ceiling, err := t.Bots.CrewTools.MaxAutonomy(ctx, cr.ID); err == nil && ceiling != "" {
			out.MaxAutonomy = ceiling
		}
	}
	if t.BotModels != nil {
		models, def, err := t.BotModels(ctx, cr.ID)
		if err != nil {
			return nil, out, errors.New("the crew's models could not be read just now")
		}
		out.Models, out.DefaultModel = append(out.Models, models...), def
	}
	grants, err := t.Store.CrewToolGrants(ctx, cr.ID)
	if err != nil {
		return nil, out, errors.New("the crew's tools could not be read just now")
	}
	for _, g := range grants {
		if bot.Forbidden(g.Tool) {
			continue
		}
		out.Tools = append(out.Tools, WorkflowTool{Server: g.Server, Tool: g.Tool})
	}
	defs, err := bot.Templates()
	if err != nil {
		return nil, out, errors.New("the bot templates could not be read just now")
	}
	for _, d := range defs {
		r := d.Record()
		out.Templates = append(out.Templates, BotTemplateOut{Name: d.Metadata.Name, DisplayName: d.Metadata.DisplayName, Goal: strings.Join(strings.Fields(r.Goal), " "),
			Autonomy: r.Autonomy, ToolGrants: nonNil(r.ToolGrants), Schedules: len(r.Schedules)})
	}
	bots, err := t.Store.ListBots(ctx, store.BotFilter{CrewID: cr.ID}, store.Page{Size: 200})
	if err != nil {
		return nil, out, errors.New("the crew's bots could not be read just now")
	}
	for _, b := range bots {
		if b.Status != store.BotRetired {
			out.Bots = append(out.Bots, BotNameOut{Name: b.Name, DisplayName: b.DisplayName, Status: b.Status})
		}
	}
	return nil, out, nil
}

func nonNil(g []store.ToolGrant) []store.ToolGrant {
	if g == nil {
		return []store.ToolGrant{}
	}
	return g
}

func (t *Tools) botDraft(ctx context.Context, _ *mcp.CallToolRequest, in BotDraftInput) (*mcp.CallToolResult, BotDraftOutput, error) {
	cr, personID, err := t.draftCrew(ctx, in.Crew, in.CheckOnly && in.BotID == "")
	if err != nil {
		return nil, BotDraftOutput{}, err
	}
	p := bot.Person{ID: personID, Surface: "agent"}
	if in.BotID != "" {
		return t.reviseBotDraft(ctx, p, cr, in)
	}
	d, problems := draftDefinition(in)
	out := BotDraftOutput{Status: "invalid", Name: d.Metadata.Name, Problems: []string{}}
	if len(problems) == 0 {
		out.Agent, err = t.Bots.Check(ctx, cr.ID, d)
		problems = draftProblems(err)
		if err != nil && problems == nil {
			return nil, out, errors.New("the bot could not be checked just now")
		}
	}
	if len(problems) > 0 {
		out.Agent = ""
		out.Problems = problems
		out.Message = "Nothing was saved. Fix every problem, then call again."
		return nil, out, nil
	}
	out.Valid = true
	if in.CheckOnly {
		out.Status = "checked"
		out.Message = "It passes every check. Nothing was saved: call again without checkOnly to save it as a draft."
		if doc, err := d.Marshal(); err == nil {
			out.Document = string(doc)
		}
		if t.isBotSession(ctx) {
			out.Message = "It passes every check. Nothing was saved: the person saves it with Import a bot on the Bots page, pasting document."
		}
		return nil, out, nil
	}
	b, err := t.Bots.Create(ctx, p, cr.ID, d)
	if err != nil {
		if problems := draftProblems(err); problems != nil {
			out.Valid, out.Problems = false, problems
			out.Message = "Nothing was saved. Fix every problem, then call again."
			return nil, out, nil
		}
		return nil, out, errors.New("the bot could not be saved just now")
	}
	out.Status, out.BotID, out.Name, out.Agent, out.OpenAt = b.Status, b.ID, b.Name, b.AgentRef, "/bots/"+b.ID
	out.Message = "Saved as a draft the person owns. Nothing runs until they turn it on from its page."
	return nil, out, nil
}

// draftDefinition is the definition a new bot draft asks for: a template's
// with the input's fields over it, or a bot of its own, which runs as an
// Agent named after it whose instructions are its goal.
func draftDefinition(in BotDraftInput) (bot.Definition, []string) {
	d := bot.Definition{APIVersion: bot.APIVersion, Kind: bot.KindBot}
	var problems []string
	name := strings.TrimSpace(in.Name)
	if tpl := strings.TrimSpace(in.Template); tpl != "" {
		var ok bool
		if d, ok = bot.Template(tpl); !ok {
			return d, []string{fmt.Sprintf("template: there is no template %q; bot_options lists them, or leave template out for a bot of its own", tpl)}
		}
		d.Metadata.DisplayName = ""
	} else {
		d.Spec.Agent = bot.PackNamespace + "/" + name
		if bot.HasTemplate(name) {
			// Its Agent would be the template's, with the template's prompt.
			problems = append(problems, fmt.Sprintf("metadata.name: %s is a template's name; give a bot of its own another name, or start from that template", name))
		}
	}
	d.Metadata.Name = name
	if in.DisplayName != "" {
		d.Metadata.DisplayName = strings.TrimSpace(in.DisplayName)
	}
	if g := strings.TrimSpace(in.Goal); g != "" {
		d.Spec.Goal = g
	}
	d.Spec.Model = strings.TrimSpace(in.Model)
	if in.ToolGrants != nil {
		d.Spec.ToolGrants = in.ToolGrants
	}
	if in.Schedules != nil {
		d.Spec.Schedules = nil
		for _, s := range in.Schedules {
			d.Spec.Schedules = append(d.Spec.Schedules, bot.Schedule{Name: s.Name, Cron: s.Cron, TimeZone: s.TimeZone, Prompt: s.Prompt})
		}
	}
	if in.Autonomy != "" {
		d.Spec.Autonomy = in.Autonomy
	}
	if in.Milestones != nil {
		d.Spec.Milestones = in.Milestones
	}
	// Which work a bot takes is the crew's routing rules' to say (ADR 0020
	// decision 16): a new bot has no triggers.
	d.Spec.Triggers = nil
	return d, problems
}

// reviseBotDraft changes a draft the person owns, still a draft, in the
// crew. A bot that has been turned on is the person's to change on its
// page.
func (t *Tools) reviseBotDraft(ctx context.Context, p bot.Person, cr store.Crew, in BotDraftInput) (*mcp.CallToolResult, BotDraftOutput, error) {
	out := BotDraftOutput{Status: "invalid", Problems: []string{}}
	b, err := t.Bots.Get(ctx, in.BotID)
	if err != nil || b.CrewID != cr.ID || b.OwnerID != p.ID {
		return nil, out, errors.New("there is no such draft of the person's in this crew; leave botId out to make a new bot")
	}
	if b.Status != store.BotDraft {
		return nil, out, fmt.Errorf("%s is %s, so the person changes it on its page; this tool changes drafts only", b.Name, b.Status)
	}
	if in.CheckOnly {
		return nil, out, errors.New("checkOnly is for a new bot; a draft is checked when it is changed, and nothing is saved if it has problems")
	}
	if in.Template != "" || (in.Name != "" && in.Name != b.Name) {
		return nil, out, errors.New("a draft keeps its template and name; draft a new bot instead, and the person can retire this one")
	}
	var c bot.Change
	if in.Goal != "" {
		g := strings.TrimSpace(in.Goal)
		c.Goal = &g
	}
	if in.DisplayName != "" {
		n := strings.TrimSpace(in.DisplayName)
		c.DisplayName = &n
	}
	if in.Model != "" {
		m := strings.TrimSpace(in.Model)
		c.Model = &m
	}
	if in.ToolGrants != nil {
		c.ToolGrants = &in.ToolGrants
	}
	if in.Schedules != nil {
		s := make([]store.BotSchedule, 0, len(in.Schedules))
		for _, x := range in.Schedules {
			s = append(s, store.BotSchedule{Name: x.Name, Cron: x.Cron, TimeZone: x.TimeZone, Prompt: x.Prompt})
		}
		c.Schedules = &s
	}
	if in.Autonomy != "" {
		c.Autonomy = &in.Autonomy
	}
	if in.Milestones != nil {
		m := make([]store.BotMilestone, 0, len(in.Milestones))
		for _, x := range in.Milestones {
			m = append(m, store.BotMilestone{ID: x.ID, Title: x.Title, Status: bot.MilestoneOpen})
		}
		c.Milestones = &m
	}
	if c.Empty() {
		return nil, out, errors.New("nothing to change: give the fields to change, each as its complete new value")
	}
	updated, err := t.Bots.Update(ctx, p, b.ID, 0, c)
	if err != nil {
		if problems := draftProblems(err); problems != nil {
			out.Problems = problems
			out.Message = "Nothing was changed. Fix every problem, then call again."
			return nil, out, nil
		}
		return nil, out, errors.New("the draft could not be changed just now")
	}
	return nil, BotDraftOutput{Status: updated.Status, BotID: updated.ID, Name: updated.Name, Agent: updated.AgentRef, OpenAt: "/bots/" + updated.ID,
		Valid: true, Problems: []string{}, Message: "The draft is changed. Nothing runs until the person activates it on its page."}, nil
}

// draftProblems turns the bot service's refusals into problems for the
// model to fix; nil for an error that is not about the definition.
func draftProblems(err error) []string {
	if err == nil {
		return nil
	}
	var v *bot.ValidationError
	if errors.As(err, &v) {
		return slices.Clone(v.Problems)
	}
	if errors.Is(err, bot.ErrInvalid) || errors.Is(err, bot.ErrConflict) {
		msg := err.Error()
		for _, p := range []string{"invalid: ", "conflict: "} {
			msg = strings.TrimPrefix(msg, p)
		}
		return []string{msg}
	}
	return nil
}
