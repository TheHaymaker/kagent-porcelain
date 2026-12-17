package main

import (
	"testing"
	"time"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	kconfig "github.com/kagent-dev/kagent/go/core/pkg/config"
	"google.golang.org/protobuf/types/known/durationpb"
)

// kagent deletes sessions idle for a week unless told otherwise; Workbench
// links to them for good, so its default is never, and an explicit setting
// is kept.
func TestKeepConversations(t *testing.T) {
	cfg := &configv1.ControllerConfig{}
	keepConversations(cfg)
	kconfig.DefaultController(cfg)
	if got := cfg.GetSessions().GetIdleTtl().AsDuration(); got != 0 {
		t.Fatalf("idle TTL with nothing configured = %v, want 0 (never expire)", got)
	}
	if cfg.GetSessions().GetExpirationInterval() == nil {
		t.Fatal("kagent's other session defaults must still apply")
	}

	cfg = &configv1.ControllerConfig{Sessions: &configv1.SessionsConfig{IdleTtl: durationpb.New(90 * 24 * time.Hour)}}
	keepConversations(cfg)
	kconfig.DefaultController(cfg)
	if got := cfg.GetSessions().GetIdleTtl().AsDuration(); got != 90*24*time.Hour {
		t.Fatalf("an explicit idle TTL must be kept, got %v", got)
	}
}
