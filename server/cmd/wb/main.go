// Command wb is Workbench's command-line client: a thin client over the
// workbench.v1 gRPC services and kagent's A2A, signed in with the OAuth 2.0
// device authorization grant. It decides nothing itself; every rule lives in
// the server, exactly as for the web app and the Teams bot (ADR 0014).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := newApp(os.Stdin, os.Stdout, os.Stderr)
	if err := a.run(ctx, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "wb:", describe(err))
		os.Exit(1)
	}
}

// app holds what every command shares. Tests build one with a fake issuer,
// a fake server and a temporary config directory.
type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	http           *http.Client
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
	dir            string
	// env reads the environment; nil means the process's.
	env func(string) string

	// Global flags, accepted before or after the command name.
	server    string
	transport string
	jsonOut   bool
}

func newApp(stdin io.Reader, stdout, stderr io.Writer) *app {
	return &app{stdin: stdin, stdout: stdout, stderr: stderr, http: &http.Client{}, now: time.Now, sleep: sleepCtx}
}

const usage = `wb: the Workbench command-line client

Usage: wb [--server URL] [--transport grpc-web|grpc] [--json] <command> ...

Sign-in (each also as "wb auth <command>"; "wb auth status" is whoami):
  login [--server URL] [--crew HANDLE] [--issuer URL] [--client-id ID] [--client-secret S] [--scopes "openid email profile"] [--agent ns/name]
  logout
  whoami
  token [--header-json]          print a fresh bearer token (for MCP clients)

Tokens for clients that cannot sign in with a browser (they work on /mcp only):
  tokens list
  tokens create --name TEXT [--scope read|run] [--days N] [--ci [--crew HANDLE]]
  tokens revoke ID

Your crews' work, through /mcp. These also take a personal token or CI key
in WB_TOKEN (with WB_SERVER or --server), for pipelines:
  items list [--crew HANDLE] [--status unrouted|started|...] [--limit N]
  items start ID [--bot NAME]
  board [--crew HANDLE | --goal ID]
  goals create --title TEXT [--description TEXT] [--crew HANDLE] [--plan bot|builder] [--bot NAME] [--item ID] [--auto-start]

Work:
  approvals list [--view to-decide|mine|decided] [--limit N]
  approvals show ID
  approvals approve ID [--reason TEXT] [--remember once|conversation|always]
  approvals refuse ID --reason TEXT
  apps list [--mine] [--status building|preview|live|failed|archived] [--query TEXT]
  apps show ID
  audit list [--session ID] [--app ID] [--actor ID] [--type PREFIX] [--surface web,wb,...] [--since 24h|RFC3339] [--limit N]
  usage summary [--since 720h|RFC3339] [--until ...] [--by person|app|model|day] [--mine]
  chat [--agent ns/name] [--session ID] MESSAGE...
  call Service/Method [--json '{...}' | --json -]   any workbench.v1 (or kagent) method

Settings and tokens live in $WB_CONFIG_DIR or <user config dir>/workbench (0600).
`

func (a *app) globalFlags(fs *flag.FlagSet) {
	fs.StringVar(&a.server, "server", a.server, "Workbench origin, e.g. https://workbench.example.com")
	fs.StringVar(&a.transport, "transport", a.transport, "grpc-web (public ingress, default) or grpc (native HTTP/2)")
	fs.BoolVar(&a.jsonOut, "json", a.jsonOut, "print JSON instead of tables")
}

func (a *app) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("wb "+name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.globalFlags(fs)
	return fs
}

func (a *app) run(ctx context.Context, args []string) error {
	if a.dir == "" {
		d, err := configDir()
		if err != nil {
			return err
		}
		a.dir = d
	}
	root := flag.NewFlagSet("wb", flag.ContinueOnError)
	root.SetOutput(a.stderr)
	root.Usage = func() { fmt.Fprint(a.stderr, usage) }
	a.globalFlags(root)
	if err := root.Parse(args); err != nil {
		return err
	}
	args = root.Args()
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return flag.ErrHelp
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "login":
		return a.login(ctx, rest)
	case "logout":
		return a.logout(ctx, rest)
	case "whoami":
		return a.whoami(ctx, rest)
	case "token":
		return a.token(ctx, rest)
	case "auth":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{
			"login": a.login, "logout": a.logout, "status": a.whoami, "token": a.token,
		})
	case "tokens":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{
			"list": a.tokensList, "create": a.tokensCreate, "revoke": a.tokensRevoke,
		})
	case "items", "item":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{"list": a.itemsList, "start": a.itemsStart})
	case "board":
		return a.board(ctx, rest)
	case "goals", "goal":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{"create": a.goalsCreate})
	case "approvals", "approval":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{
			"list": a.approvalsList, "show": a.approvalsShow, "approve": a.approvalsApprove, "refuse": a.approvalsRefuse,
		})
	case "apps", "app":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{"list": a.appsList, "show": a.appsShow})
	case "audit":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{"list": a.auditList})
	case "usage":
		return a.sub(ctx, cmd, rest, map[string]func(context.Context, []string) error{"summary": a.usageSummary})
	case "chat":
		return a.chat(ctx, rest)
	case "call":
		return a.call(ctx, rest)
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q (see `wb help`)", cmd)
}

func (a *app) sub(ctx context.Context, cmd string, args []string, subs map[string]func(context.Context, []string) error) error {
	if len(args) == 0 {
		names := make([]string, 0, len(subs))
		for k := range subs {
			names = append(names, k)
		}
		return fmt.Errorf("wb %s needs a subcommand: %s", cmd, strings.Join(sorted(names), ", "))
	}
	f, ok := subs[args[0]]
	if !ok {
		return fmt.Errorf("unknown subcommand %q for wb %s", args[0], cmd)
	}
	return f(ctx, args[1:])
}

// parse parses flags that may come before or after positional arguments,
// which Go's flag package alone does not allow (`wb approvals show ID --json`).
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		if args[0] == "--" {
			return append(positional, args[1:]...), nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// describe turns an error into a sentence a person can act on.
func describe(err error) string {
	st, ok := status.FromError(err)
	if !ok {
		return err.Error()
	}
	switch st.Code() {
	case codes.Unauthenticated:
		return "not signed in, or the server does not accept this token (" + st.Message() + "): run `wb login`; if it persists, the server's identity.issuers must trust the CLI's issuer and client ID"
	case codes.PermissionDenied:
		return "not allowed: " + st.Message()
	case codes.NotFound:
		return "not found: " + st.Message()
	case codes.Unavailable:
		return "Workbench is unreachable or starting (" + st.Message() + "); try again in a minute"
	case codes.Unimplemented:
		return "the server does not offer this (" + st.Message() + "); is --server right, and is the server up to date?"
	}
	return st.Code().String() + ": " + st.Message()
}
