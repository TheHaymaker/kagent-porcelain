package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/thehaymaker/kagent-porcelain/server/internal/crew"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// parseCrewTools reads an --add-crew-tools spec, the same shape as
// --add-bot-tools without handoff:
//
//	<crew id>:<server>:<tool>[,<tool>...][;<crew id>:<server>:<tool>...]
func parseCrewTools(spec string) ([]botToolsChange, error) {
	changes, err := parseBotTools(strings.ReplaceAll(spec, "--add-crew-tools", ""))
	if err != nil {
		return nil, fmt.Errorf("--add-crew-tools: %s", strings.TrimPrefix(err.Error(), "--add-bot-tools: "))
	}
	for _, c := range changes {
		if c.Handoff || len(c.Adds) == 0 {
			return nil, fmt.Errorf("--add-crew-tools: crew %s: name <server>:<tool>[,<tool>...]", c.BotID)
		}
	}
	return changes, nil
}

// addCrewTools adds tools to crews' tool grants (what their bots may be
// granted), through the crew service as the server runs it
// (--add-crew-tools): checked and audited as workbench-deploy, a platform
// actor. Nothing is removed. Operators run it in the server's pod.
func addCrewTools(ctx context.Context, kagentPath, wbPath, spec string, out io.Writer) error {
	changes, err := parseCrewTools(spec)
	if err != nil {
		return err
	}
	db, crews, _, done, err := deployServices(ctx, kagentPath, wbPath, out)
	if err != nil {
		return err
	}
	defer done()
	a := crew.Actor{ID: deployActor, Surface: deploySurface, Platform: true}
	for _, c := range changes {
		crewID := c.BotID
		have, err := db.CrewToolGrants(ctx, crewID)
		if err != nil {
			return fmt.Errorf("crew %s: %w", crewID, err)
		}
		grants := slices.Clone(have)
		var added []string
		for _, g := range c.Adds {
			for _, t := range g.Tools {
				want := store.CrewToolGrant{Server: g.Server, Tool: t}
				if slices.Contains(grants, want) || slices.Contains(grants, store.CrewToolGrant{Server: g.Server, Tool: "*"}) {
					continue
				}
				grants = append(grants, want)
				added = append(added, g.Server+"/"+t)
			}
		}
		name := crewID
		if cr, err := db.GetCrew(ctx, crewID); err == nil && cr.Name != "" {
			name = fmt.Sprintf("%s (%s)", cr.Name, crewID)
		}
		if len(added) == 0 {
			fmt.Fprintf(out, "crew %s: already allows everything named; nothing changed\n", name)
			continue
		}
		after, err := crews.SetGrants(ctx, a, crewID, grants)
		if err != nil {
			return fmt.Errorf("crew %s: %w", name, err)
		}
		fmt.Fprintf(out, "crew %s\n  added: %s\n  grants now: %d\n", name, strings.Join(added, ", "), len(after))
	}
	return nil
}
