package main

import (
	"context"
	"errors"
	"fmt"

	workbenchv1 "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
)

// Personal tokens and CI keys (P5.14): for clients that cannot sign in with
// a browser. They work on /mcp only, so wb manages them with your sign-in.

func tokenKindLabel(k workbenchv1.AccessTokenKind) string {
	if k == workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_CI {
		return "CI key"
	}
	return "personal"
}

func (a *app) tokensList(ctx context.Context, args []string) error {
	if _, err := parse(a.flags("tokens list"), args); err != nil {
		return err
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewAccessServiceClient(c).ListAccessTokens(ctx, &workbenchv1.ListAccessTokensRequest{})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	if len(resp.GetTokens()) == 0 {
		fmt.Fprintln(a.stdout, "No tokens. Make one with `wb tokens create --name ...`.")
		return nil
	}
	rows := make([][]string, 0, len(resp.GetTokens()))
	for _, t := range resp.GetTokens() {
		rows = append(rows, []string{t.GetId(), tokenKindLabel(t.GetKind()), t.GetName(), enumLabel(t.GetScope().String(), "ACCESS_SCOPE_"),
			t.GetCrewSlug(), enumLabel(t.GetStatus().String(), "ACCESS_TOKEN_STATUS_"), ts(t.GetExpiresAt()), ts(t.GetLastUsedAt())})
	}
	return a.table([]string{"ID", "KIND", "NAME", "SCOPE", "CREW", "STATUS", "EXPIRES", "LAST USED"}, rows)
}

func (a *app) tokensCreate(ctx context.Context, args []string) error {
	fs := a.flags("tokens create")
	name := fs.String("name", "", "where the token is used, e.g. \"laptop\" or \"deploy pipeline\"")
	scope := fs.String("scope", "read", "read (look only) or run (also start bots and create goals)")
	days := fs.Int("days", 0, "how long it lasts; 90 at most, and the default")
	ci := fs.Bool("ci", false, "make a CI key for one crew (maintainers only) instead of a personal token")
	crew := fs.String("crew", "", "the CI key's crew, by its handle (default: the crew from `wb auth login --crew`)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	req := &workbenchv1.CreateAccessTokenRequest{Kind: workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_PERSONAL, Name: *name, Days: int32(*days)}
	switch *scope {
	case "read":
		req.Scope = workbenchv1.AccessScope_ACCESS_SCOPE_READ
	case "run":
		req.Scope = workbenchv1.AccessScope_ACCESS_SCOPE_RUN
	default:
		return fmt.Errorf("--scope is read or run, not %q", *scope)
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	switch {
	case *ci:
		req.Kind, req.Crew = workbenchv1.AccessTokenKind_ACCESS_TOKEN_KIND_CI, *crew
		if req.Crew == "" {
			req.Crew = c.settings.Crew
		}
		if req.Crew == "" {
			return errors.New("a CI key belongs to one crew: pass --crew HANDLE, or set a default with `wb auth login --crew HANDLE`")
		}
	case *crew != "":
		return errors.New("--crew goes with --ci: a personal token works in all your crews")
	}
	resp, err := workbenchv1.NewAccessServiceClient(c).CreateAccessToken(ctx, req)
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	t := resp.GetToken()
	// The secret alone goes to stdout, so `TOKEN=$(wb tokens create ...)`
	// works; what it is goes to stderr.
	fmt.Fprintf(a.stderr, "Made the %s token %q (%s), %s scope, until %s.\nThis is the only time it is shown; keep it somewhere safe:\n",
		tokenKindLabel(t.GetKind()), t.GetName(), t.GetId(), enumLabel(t.GetScope().String(), "ACCESS_SCOPE_"), ts(t.GetExpiresAt()))
	_, err = fmt.Fprintln(a.stdout, resp.GetSecret())
	return err
}

func (a *app) tokensRevoke(ctx context.Context, args []string) error {
	pos, err := parse(a.flags("tokens revoke"), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: wb tokens revoke ID (see `wb tokens list`)")
	}
	c, err := a.dial(ctx)
	if err != nil {
		return err
	}
	defer c.close()
	resp, err := workbenchv1.NewAccessServiceClient(c).RevokeAccessToken(ctx, &workbenchv1.RevokeAccessTokenRequest{Id: pos[0]})
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.printJSON(resp)
	}
	fmt.Fprintf(a.stdout, "Revoked %q. It stops working now.\n", resp.GetToken().GetName())
	return nil
}
