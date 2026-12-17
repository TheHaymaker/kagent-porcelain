package main

import "testing"

func TestParseCrewTools(t *testing.T) {
	c, err := parseCrewTools("crew_a:workbench-api:workbench_show;crew_b:workbench-api:workbench_show")
	if err != nil || len(c) != 2 || c[0].BotID != "crew_a" || c[1].Adds[0].Tools[0] != "workbench_show" {
		t.Fatalf("got %+v, %v", c, err)
	}
	for _, bad := range []string{"", "crew_a", "crew_a:+handoff", "crew_a:server"} {
		if _, err := parseCrewTools(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
