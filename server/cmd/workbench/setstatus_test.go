package main

import "testing"

func TestParseBotStatus(t *testing.T) {
	c, err := parseBotStatus("bot_a:paused:stop the loop")
	if err != nil || c.BotID != "bot_a" || c.To != "paused" || c.Reason != "stop the loop" {
		t.Fatalf("got %+v, %v", c, err)
	}
	c, err = parseBotStatus(" bot_a : active ")
	if err != nil || c.To != "active" || c.Reason != deployReason {
		t.Fatalf("got %+v, %v", c, err)
	}
	for _, bad := range []string{"", "bot_a", "bot_a:retired", ":paused", "bot_a:draft:x"} {
		if _, err := parseBotStatus(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
