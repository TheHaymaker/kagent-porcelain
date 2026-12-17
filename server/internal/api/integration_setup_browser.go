package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
)

// How often a watch of the setup browser checks the run is still the
// caller's and under way, and sends a keepalive when the page is still.
var (
	setupBrowserRecheck   = 10 * time.Second
	setupBrowserKeepalive = 15 * time.Second
)

var browserDriverToProto = map[string]wb.SetupBrowserDriver{
	integration.BrowserDriverAgent:  wb.SetupBrowserDriver_SETUP_BROWSER_DRIVER_AGENT,
	integration.BrowserDriverPerson: wb.SetupBrowserDriver_SETUP_BROWSER_DRIVER_PERSON,
}

// setupBrowserStatus maps the setup browser's errors on top of the
// integration ones.
func setupBrowserStatus(err error) error {
	var be *integration.BrowserError
	switch {
	case errors.Is(err, integration.ErrBrowserNotYourTurn):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, integration.ErrBrowserGone):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.As(err, &be):
		switch {
		case be.Status == http.StatusServiceUnavailable:
			return status.Error(codes.Unavailable, be.Message)
		case be.Status == http.StatusBadRequest:
			return status.Error(codes.InvalidArgument, be.Message)
		}
		return status.Error(codes.Unavailable, "the setup browser didn't answer")
	}
	return integrationStatus(err)
}

func browserStateOut(st integration.BrowserState) *wb.SetupBrowserState {
	return &wb.SetupBrowserState{Url: st.URL, Host: st.Host, Secure: st.Secure, Title: st.Title,
		Driver: browserDriverToProto[st.Driver], Prompt: st.Prompt, Held: st.Held, Blocked: st.Blocked,
		Step: st.Step, Ended: st.Ended}
}

// WatchSetupBrowser implements IntegrationService.
func (s *Server) WatchSetupBrowser(req *wb.WatchSetupBrowserRequest, stream grpc.ServerStreamingServer[wb.WatchSetupBrowserResponse]) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	a, err := s.integrationActor(ctx)
	if err != nil {
		return err
	}
	c, _, err := s.Integrations.Browser(ctx, a, req.GetId())
	if err != nil {
		return setupBrowserStatus(err)
	}
	// The browser's events come in on their own goroutine; only this one
	// sends on the stream.
	events := make(chan integration.BrowserEvent, 4)
	ended := make(chan error, 1)
	go func() {
		ended <- c.Events(ctx, func(ev integration.BrowserEvent) error {
			select {
			case events <- ev:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	recheck := time.NewTicker(setupBrowserRecheck)
	defer recheck.Stop()
	keepalive := time.NewTicker(setupBrowserKeepalive)
	defer keepalive.Stop()
	last := time.Now()
	send := func(r *wb.WatchSetupBrowserResponse) error {
		last = time.Now()
		return stream.Send(r)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-ended:
			if err == nil || errors.Is(err, integration.ErrBrowserGone) || ctx.Err() != nil {
				return nil
			}
			return setupBrowserStatus(err)
		case ev := <-events:
			var r *wb.WatchSetupBrowserResponse
			switch {
			case ev.Frame != nil:
				r = &wb.WatchSetupBrowserResponse{Event: &wb.WatchSetupBrowserResponse_Frame{Frame: &wb.SetupBrowserFrame{
					Jpeg: ev.Frame.JPEG, Width: int32(ev.Frame.Width), Height: int32(ev.Frame.Height), Seq: ev.Frame.Seq}}}
			case ev.State != nil:
				r = &wb.WatchSetupBrowserResponse{Event: &wb.WatchSetupBrowserResponse_State{State: browserStateOut(*ev.State)}}
			default:
				continue
			}
			if err := send(r); err != nil {
				return err
			}
		case <-recheck.C:
			// The run may have ended or been cancelled; the watch ends with it.
			if _, _, err := s.Integrations.Browser(ctx, a, req.GetId()); err != nil {
				if errors.Is(err, integration.ErrBrowserGone) {
					return nil
				}
				return setupBrowserStatus(err)
			}
		case <-keepalive.C:
			if time.Since(last) >= setupBrowserKeepalive {
				if err := send(&wb.WatchSetupBrowserResponse{Event: &wb.WatchSetupBrowserResponse_Keepalive{Keepalive: true}}); err != nil {
					return err
				}
			}
		}
	}
}

// SendSetupBrowserInput implements IntegrationService. Input is never
// logged or kept; the browser checks it against the page.
func (s *Server) SendSetupBrowserInput(ctx context.Context, req *wb.SendSetupBrowserInputRequest) (*wb.SendSetupBrowserInputResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	in := req.GetInput()
	if in == nil {
		return nil, status.Error(codes.InvalidArgument, "no input")
	}
	c, _, err := s.Integrations.Browser(ctx, a, req.GetId())
	if err != nil {
		return nil, setupBrowserStatus(err)
	}
	if err := c.Input(ctx, integration.BrowserInput{Kind: in.GetKind(), Type: in.GetType(), X: in.GetX(), Y: in.GetY(),
		Button: in.GetButton(), Clicks: int(in.GetClicks()), DeltaX: in.GetDx(), DeltaY: in.GetDy(), Key: in.GetKey(),
		Code: in.GetCode(), KeyCode: int(in.GetKeyCode()), Text: in.GetText(), Modifiers: int(in.GetModifiers())}); err != nil {
		return nil, setupBrowserStatus(err)
	}
	return &wb.SendSetupBrowserInputResponse{}, nil
}

// SetSetupBrowserControl implements IntegrationService.
func (s *Server) SetSetupBrowserControl(ctx context.Context, req *wb.SetSetupBrowserControlRequest) (*wb.SetSetupBrowserControlResponse, error) {
	a, err := s.integrationActor(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.Integrations.SetBrowserControl(ctx, a, req.GetId(), req.GetTake())
	if err != nil {
		return nil, setupBrowserStatus(err)
	}
	return &wb.SetSetupBrowserControlResponse{State: browserStateOut(st)}, nil
}
