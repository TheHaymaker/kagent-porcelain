// Command jira-mcp is the Workbench Jira MCP server (Streamable HTTP).
package main

import (
	"flag"
	"net/http"
	"os"
	"time"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/app"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/config"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/jira"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/mcpx"
)

const name = "jira-mcp"

func main() {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	common := app.CommonFlags(fs)
	baseURL := config.String(fs, "jira-url", "JIRA_BASE_URL", "", "Jira base URL, e.g. https://example.atlassian.net")
	flavor := config.String(fs, "flavor", "JIRA_FLAVOR", "cloud", "cloud (email + API token) or datacenter (personal access token)")
	projects := config.String(fs, "allowed-projects", "JIRA_ALLOWED_PROJECTS", "", "comma list of project keys bots may use, e.g. OPS,PLAT")
	user := config.String(fs, "user", "JIRA_USER", "", "bot account email (cloud basic auth)")
	tokenFile := config.String(fs, "token-file", "JIRA_TOKEN_FILE", "/var/run/secrets/workbench/jira/token", "file containing the Jira API token (mounted Secret)")
	botName := config.String(fs, "bot-name", "JIRA_BOT_NAME", "Workbench", "bot name used in attribution when a call names none")
	linkTypes := config.String(fs, "link-types", "JIRA_LINK_TYPES", "Duplicate,Relates", "comma list of link types jira_link_issues may create")
	transitions := config.String(fs, "transitions", "JIRA_ALLOWED_TRANSITIONS", "", "comma list of transition names bots may apply (empty: any, still approval-gated)")
	allowAssign := config.Bool(fs, "allow-assign", "JIRA_ALLOW_ASSIGN", false, "let jira_update_fields set the assignee instead of suggesting one in a comment")
	storyPoints := config.String(fs, "story-points-field", "JIRA_STORY_POINTS_FIELD", "", "custom field id for story points, e.g. customfield_10016")
	_ = fs.Parse(os.Args[1:])

	cfg := jira.Config{
		BaseURL: *baseURL, Flavor: jira.Flavor(*flavor), AllowedProjects: config.List(*projects),
		TokenFile: *tokenFile, User: *user, BotName: *botName, LinkTypes: config.List(*linkTypes),
		Transitions: config.List(*transitions), AllowAssign: *allowAssign, StoryPointsField: *storyPoints,
	}
	if err := cfg.Validate(); err != nil {
		app.Fatal(name, err)
	}
	tok := jira.FileToken(cfg.TokenFile)
	if _, err := tok(); err != nil {
		app.Fatal(name, err) // fail fast; the error names the path, never the value
	}
	red := mcpx.NewRedactor()
	red.AddSource(func() []string { return cfg.Secrets(tok) })
	s := common.NewServer(name, jira.Instructions, red, jira.MaxRequestBytes)
	jira.Register(s, jira.NewClient(cfg, &http.Client{Timeout: 30 * time.Second}, tok))
	if err := s.ListenAndServe(*common.Listen); err != nil && err != http.ErrServerClosed {
		app.Fatal(name, err)
	}
}
