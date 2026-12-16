package integration

import (
	"errors"
	"strings"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestSetupRunOffer(t *testing.T) {
	f := newFixture(t)
	svc := f.svc
	url := "https://gitlab.com/platform/api/-/merge_requests/3"

	for name, n := range map[string]NewSetup{
		"jira":       {Kind: KindJira, URL: "https://acme.atlassian.net/browse/PAY-1", CrewID: f.crew},
		"group":      {Kind: KindGitLab, URL: "https://gitlab.com/platform", CrewID: f.crew},
		"no crew":    {Kind: KindGitLab, URL: url},
		"other crew": {Kind: KindGitLab, URL: url, CrewID: "crew_nope"},
	} {
		if _, err := svc.OfferSetup(ctx, member, n); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := svc.OfferSetup(ctx, outsider, NewSetup{Kind: KindGitLab, URL: url, CrewID: f.crew}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("outsider: %v", err)
	}
	strict := &Service{Store: svc.Store, Guard: Guard{}}
	if _, err := strict.OfferSetup(ctx, member, NewSetup{Kind: KindGitLab, URL: "http://10.0.0.1/platform/api", CrewID: f.crew}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("private address: %v", err)
	}

	// A member asks; with no Connect app it is by hand, and only maintainers could start it anyway.
	v, err := svc.OfferSetup(ctx, member, NewSetup{Kind: KindGitLab, URL: url, CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != store.SetupOffered || v.WayIn != store.WayInManual || v.Target != "platform/api" || v.BaseURL != "https://gitlab.com" ||
		v.TokenRole != "developer" || strings.Join(v.TokenScopes, ",") != "api" || v.TokenDays != 90 || v.SecretName != "gitlab-token" ||
		v.TokenName != "workbench-payments" || v.CrewSlug != "payments" || v.CanStart || !v.CanCancel || len(v.Steps) != 2 {
		t.Fatalf("offered %+v", v)
	}
	// Asking again shows the same run.
	again, err := svc.OfferSetup(ctx, maint, NewSetup{Kind: KindGitLab, URL: "https://gitlab.com/platform/api", CrewID: f.crew})
	if err != nil || again.ID != v.ID || again.CanStart || !again.CanCancel {
		t.Fatalf("again %+v %v", again, err)
	}

	// With Connect set up for the host, a new run uses it and a maintainer may start it.
	svc.ConnectReady = func(kind, base string) bool { return kind == KindGitLab && base == "https://gitlab.com" }
	c, err := svc.OfferSetup(ctx, member, NewSetup{Kind: KindGitLab, URL: "https://gitlab.com/platform/web", CrewID: f.crew})
	if err != nil {
		t.Fatal(err)
	}
	if c.WayIn != store.WayInConnect || c.CanStart || len(c.Steps) != 5 || c.Steps[0].Key != StepSignIn {
		t.Fatalf("connect run %+v", c)
	}
	if mv, err := svc.GetSetupRun(ctx, maint, c.ID); err != nil || !mv.CanStart {
		t.Fatalf("maintainer view %+v %v", mv, err)
	}
	if _, err := svc.GetSetupRun(ctx, outsider, c.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider get: %v", err)
	}

	// Cancelling: an outsider can't see it; a member who didn't ask can't cancel it.
	if _, err := svc.CancelSetupRun(ctx, outsider, c.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("outsider cancel: %v", err)
	}
	if _, err := svc.CancelSetupRun(ctx, Actor{ID: "carol", Groups: nil}, c.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stranger cancel: %v", err)
	}
	cv, err := svc.CancelSetupRun(ctx, member, c.ID)
	if err != nil || cv.Status != store.SetupCancelled || cv.CanCancel || cv.CanStart || cv.Steps[0].State != store.StepSkipped {
		t.Fatalf("cancelled %+v %v", cv, err)
	}
	if _, err := svc.CancelSetupRun(ctx, maint, c.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cancel twice: %v", err)
	}

	// Once the project is connected, the by-hand run finishes and a new offer is refused.
	if _, _, err := svc.Create(ctx, maint, NewIntegration{Kind: KindGitLab, URL: url, CrewID: f.crew}); err != nil {
		t.Fatal(err)
	}
	done, err := svc.GetSetupRun(ctx, member, v.ID)
	if err != nil || done.Status != store.SetupFinished || done.IntegrationID == "" || done.CanCancel ||
		done.Steps[0].State != store.StepDone || done.Steps[1].State != store.StepRunning {
		t.Fatalf("finished %+v %v", done, err)
	}
	if _, err := svc.OfferSetup(ctx, member, NewSetup{Kind: KindGitLab, URL: url, CrewID: f.crew}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "already connected") {
		t.Fatalf("offer after connect: %v", err)
	}

	var types []string
	for _, e := range f.rec.Events {
		if strings.HasPrefix(e.Type, "integration_setup.") {
			types = append(types, e.Type)
			if e.Detail["setupId"] == nil {
				t.Errorf("%s has no setup id", e.Type)
			}
		}
	}
	if strings.Join(types, " ") != "integration_setup.offered integration_setup.offered integration_setup.cancelled integration_setup.finished" {
		t.Fatalf("audit %v", types)
	}
}
