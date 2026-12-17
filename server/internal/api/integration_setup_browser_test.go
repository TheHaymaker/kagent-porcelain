package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// apiBrowser is a setup browser that waits on the person at sign-in: its
// state never moves on, its events are a state and a frame.
type apiBrowser struct {
	*httptest.Server
	mu     sync.Mutex
	key    string
	driver string
	inputs []integration.BrowserInput
}

func (b *apiBrowser) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+b.key {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	st := integration.BrowserState{URL: "https://gitlab.com/users/sign_in", Host: "gitlab.com", Secure: true, Driver: b.driver,
		Prompt: "Sign in to GitLab", Held: true, Step: integration.StepSignIn}
	switch r.URL.Path {
	case "/v1/state", "/v1/recipe", "/v1/stop", "/v1/recipe/stop":
		_ = json.NewEncoder(w).Encode(st)
	case "/v1/control":
		var in struct{ Driver string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		b.driver = in.Driver
		st.Driver = in.Driver
		_ = json.NewEncoder(w).Encode(st)
	case "/v1/input":
		var in integration.BrowserInput
		_ = json.NewDecoder(r.Body).Decode(&in)
		if b.driver != integration.BrowserDriverPerson {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"Workbench is driving"}`))
			return
		}
		b.inputs = append(b.inputs, in)
	case "/v1/events":
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []integration.BrowserEvent{{Type: "state", State: &st},
			{Type: "frame", Frame: &integration.BrowserFrame{Seq: 1, JPEG: []byte{0xff, 0xd8, 0xff}, Width: 1280, Height: 800}}} {
			j, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", j)
		}
		w.(http.Flusher).Flush()
		b.mu.Unlock()
		<-r.Context().Done()
		b.mu.Lock()
	default:
		http.NotFound(w, r)
	}
}

type apiPods struct {
	mu      sync.Mutex
	b       map[string]*apiBrowser
	t       *testing.T
	removed []string
}

func (p *apiPods) Launch(_ context.Context, l integration.BrowserLaunch) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := &apiBrowser{key: l.Key, driver: integration.BrowserDriverAgent}
	b.Server = httptest.NewServer(http.HandlerFunc(b.serve))
	p.t.Cleanup(b.Close)
	name := integration.BrowserPodName(l.RunID)
	if p.b == nil {
		p.b = map[string]*apiBrowser{}
	}
	p.b[name] = b
	return name, nil
}

func (p *apiPods) Address(_ context.Context, pod string) (string, bool, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.b[pod]
	if !ok {
		return "", false, "", integration.ErrBrowserGone
	}
	return b.URL, true, "", nil
}

func (p *apiPods) Remove(_ context.Context, pod string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removed = append(p.removed, pod)
	delete(p.b, pod)
	return nil
}

func (p *apiPods) List(context.Context) ([]integration.BrowserPod, error) { return nil, nil }

// browserStream is a WatchSetupBrowser stream that stops after want
// responses.
type browserStream struct {
	grpc.ServerStream
	ctx    context.Context
	cancel context.CancelFunc
	got    []*wb.WatchSetupBrowserResponse
	want   int
}

func (b *browserStream) Context() context.Context { return b.ctx }
func (b *browserStream) Send(r *wb.WatchSetupBrowserResponse) error {
	b.got = append(b.got, r)
	if len(b.got) >= b.want {
		b.cancel()
	}
	return nil
}

func TestSetupBrowserOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	p := MethodPolicies()
	for m, want := range map[string]auth.AccessMode{
		"/workbench.v1.IntegrationService/WatchSetupBrowser":      auth.AccessRead,
		"/workbench.v1.IntegrationService/SendSetupBrowserInput":  auth.AccessUpdate,
		"/workbench.v1.IntegrationService/SetSetupBrowserControl": auth.AccessUpdate,
	} {
		if p[m] != want {
			t.Errorf("%s: %v, want %v", m, p[m], want)
		}
	}
	crew, err := s.CreateCrew(ctx, store.Crew{Slug: "payments", Name: "Payments", Namespace: "crew-payments", CreatedBy: "pat"}, []store.CrewMember{
		{Kind: store.CrewMemberPerson, Subject: "mallory", Role: store.CrewRoleMaint},
		{Kind: store.CrewMemberPerson, Subject: "alice", Role: store.CrewRoleMember}})
	if err != nil {
		t.Fatal(err)
	}
	sealer, _ := integration.NewSealer(bytes.Repeat([]byte{5}, 32))
	pods := &apiPods{t: t}
	srv.Integrations = &integration.Service{Store: s, Audit: srv.Audit, Sealer: sealer, CrewSecrets: srv,
		SetupBrowser: &integration.SetupBrowser{Pods: pods, Poll: 5 * time.Millisecond}}
	run, err := srv.Integrations.OfferSetup(ctx, integration.Actor{ID: "alice"}, integration.NewSetup{Kind: integration.KindGitLab,
		URL: "https://gitlab.com/platform/api", CrewID: crew.ID})
	if err != nil {
		t.Fatal(err)
	}
	if run.WayIn != store.WayInBrowser {
		t.Fatalf("way in %s", run.WayIn)
	}
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	if _, err := srv.StartIntegrationSetup(ctx, &wb.StartIntegrationSetupRequest{Id: run.ID}); code(err) != codes.PermissionDenied {
		t.Fatalf("member start: %v", err)
	}
	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	started, err := srv.StartIntegrationSetup(ctx, &wb.StartIntegrationSetupRequest{Id: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	g := started.Setup
	if g.WayIn != wb.IntegrationSetupWayIn_INTEGRATION_SETUP_WAY_IN_BROWSER || !g.BrowserLive || started.SignInUrl != "" ||
		g.Status != wb.IntegrationSetupStatus_INTEGRATION_SETUP_STATUS_STARTED {
		t.Fatalf("started %v", started)
	}

	// Only the starter watches; others are refused before any frame.
	*as = identity.Caller{ID: "alice", Groups: []string{"requesters"}}
	sctx, cancel := context.WithCancel(ctx)
	err = srv.WatchSetupBrowser(&wb.WatchSetupBrowserRequest{Id: run.ID}, &browserStream{ctx: sctx, cancel: cancel, want: 1})
	cancel()
	if code(err) != codes.PermissionDenied {
		t.Fatalf("member watch: %v", err)
	}
	*as = identity.Caller{ID: "bob", Groups: []string{"requesters"}}
	if _, err := srv.SetSetupBrowserControl(ctx, &wb.SetSetupBrowserControlRequest{Id: run.ID, Take: true}); code(err) != codes.NotFound {
		t.Fatalf("outsider control: %v", err)
	}

	*as = identity.Caller{ID: "mallory", Groups: []string{"requesters"}}
	sctx, cancel = context.WithCancel(ctx)
	st := &browserStream{ctx: sctx, cancel: cancel, want: 2}
	if err := srv.WatchSetupBrowser(&wb.WatchSetupBrowserRequest{Id: run.ID}, st); err != nil {
		t.Fatal(err)
	}
	if len(st.got) != 2 || st.got[0].GetState().GetHost() != "gitlab.com" || !st.got[0].GetState().GetSecure() ||
		st.got[0].GetState().GetDriver() != wb.SetupBrowserDriver_SETUP_BROWSER_DRIVER_AGENT ||
		st.got[1].GetFrame().GetWidth() != 1280 || len(st.got[1].GetFrame().GetJpeg()) != 3 {
		t.Fatalf("watched %v", st.got)
	}

	in := &wb.SendSetupBrowserInputRequest{Id: run.ID, Input: &wb.SetupBrowserInput{Kind: "mouse", Type: "down", X: 10, Y: 20, Button: "left", Clicks: 1}}
	if _, err := srv.SendSetupBrowserInput(ctx, in); code(err) != codes.FailedPrecondition {
		t.Fatalf("input on Workbench's turn: %v", err)
	}
	if _, err := srv.SendSetupBrowserInput(ctx, &wb.SendSetupBrowserInputRequest{Id: run.ID}); code(err) != codes.InvalidArgument {
		t.Fatalf("no input: %v", err)
	}
	ctl, err := srv.SetSetupBrowserControl(ctx, &wb.SetSetupBrowserControlRequest{Id: run.ID, Take: true})
	if err != nil || ctl.State.GetDriver() != wb.SetupBrowserDriver_SETUP_BROWSER_DRIVER_PERSON {
		t.Fatalf("take control %v %v", ctl, err)
	}
	if _, err := srv.SendSetupBrowserInput(ctx, in); err != nil {
		t.Fatalf("input on the person's turn: %v", err)
	}
	pods.mu.Lock()
	var got []integration.BrowserInput
	for _, b := range pods.b {
		b.mu.Lock()
		got = append(got, b.inputs...)
		b.mu.Unlock()
	}
	pods.mu.Unlock()
	if len(got) != 1 || got[0].Kind != "mouse" || got[0].X != 10 || got[0].Button != "left" || got[0].Clicks != 1 {
		t.Fatalf("inputs %v", got)
	}

	// Cancelling ends the browser; then there is nothing to watch.
	if c, err := srv.CancelIntegrationSetup(ctx, &wb.CancelIntegrationSetupRequest{Id: run.ID}); err != nil || c.Setup.BrowserLive {
		t.Fatalf("cancel %v %v", c, err)
	}
	time.Sleep(6 * time.Second) // past the browser cache
	sctx, cancel = context.WithCancel(ctx)
	err = srv.WatchSetupBrowser(&wb.WatchSetupBrowserRequest{Id: run.ID}, &browserStream{ctx: sctx, cancel: cancel, want: 1})
	cancel()
	if code(err) != codes.FailedPrecondition {
		t.Fatalf("watch after cancel: %v", err)
	}
}
