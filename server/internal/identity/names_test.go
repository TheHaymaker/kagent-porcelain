package identity

import (
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

func TestReadableID(t *testing.T) {
	agent := auth.PrincipalID(RuntimeActorAuthority, "kagent/60f1c2d4-actor")
	for id, want := range map[string]string{
		"":                     "",
		SystemPrincipal:        "Workbench",
		"bot:triager":          "triager (bot)",
		"agent:kagent/builder": "builder",
		agent:                  "An agent",
		auth.PrincipalID("https://accounts.google.com", "109876543210"):  "Someone at accounts.google.com",
		auth.PrincipalID("https://login.example.com", "sam@example.com"): "sam@example.com",
		"plain-id": "plain-id",
	} {
		if got := ReadableID(id); got != want {
			t.Errorf("ReadableID(%q) = %q, want %q", id, got, want)
		}
	}
	if !IsRuntimeActor(agent) || IsRuntimeActor(auth.PrincipalID("https://accounts.google.com", "1")) || IsRuntimeActor("bot:x") {
		t.Error("IsRuntimeActor misreads IDs")
	}
	if a, s, ok := SplitPrincipalID(agent); !ok || a != RuntimeActorAuthority || s != "kagent/60f1c2d4-actor" {
		t.Errorf("SplitPrincipalID = %q %q %v", a, s, ok)
	}
	if AgentName("kagent/workbench-builder") != "workbench-builder" || AgentName("builder") != "builder" {
		t.Error("AgentName")
	}
}
