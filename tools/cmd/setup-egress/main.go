// Command setup-egress is the setup browsers' only way out of the cluster:
// an HTTP CONNECT proxy, in the setup browsers' namespace, that opens a
// tunnel only to an allowed host on port 443 and only to a public address
// (ADR 0022, phase 2). Browsers may reach nothing else; this pod may reach
// DNS and public HTTPS. It refuses to start if it can reach the cluster's
// API server, which NetworkPolicy should stop.
package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/app"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/config"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/setupbrowser"
)

const name = "setup-egress"

func main() {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	common := app.CommonFlags(fs)
	hosts := config.String(fs, "hosts", "SETUP_EGRESS_HOSTS", "", "comma list of the only hosts a tunnel may open, e.g. gitlab.com,*.gitlab-static.net,login.example.com")
	blocked := config.String(fs, "blocked", "SETUP_EGRESS_BLOCKED", "", "comma list of ranges never dialled, on top of private and reserved ones (the cluster's API server, its pod and service ranges)")
	maxTunnels := config.Int64(fs, "max-tunnels", "SETUP_EGRESS_MAX_TUNNELS", 256, "open tunnels at most")
	idle := config.Duration(fs, "idle-timeout", "SETUP_EGRESS_IDLE_TIMEOUT", 2*time.Minute, "end a tunnel with no traffic for this long")
	probe := config.String(fs, "probe", "SETUP_EGRESS_PROBE", "", "comma list of host:port that must not be reachable (default: the API server)")
	_ = fs.Parse(os.Args[1:])
	log := common.Logger(name)

	hs, err := setupbrowser.ParseHosts(config.List(*hosts))
	if err != nil {
		app.Fatal(name, err)
	}
	if len(hs) == 0 {
		app.Fatal(name, errors.New("-hosts is required"))
	}
	bl, err := setupbrowser.ParsePrefixes(config.List(*blocked))
	if err != nil {
		app.Fatal(name, err)
	}
	targets := config.List(*probe)
	if len(targets) == 0 {
		targets = apiServer()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err = setupbrowser.ProbeClosed(ctx, 3*time.Second, targets...)
	cancel()
	if err != nil {
		app.Fatal(name, err)
	}

	e := &setupbrowser.Egress{Hosts: hs, Blocked: bl, Log: log, MaxTunnels: int(*maxTunnels), IdleTimeout: *idle}
	srv := &http.Server{Addr: *common.Listen, Handler: e.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			app.Fatal(name, err)
		}
	}()
	log.Info("setup egress started", "hosts", len(hs), "blocked", len(bl))
	sig, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	<-sig.Done()
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
}

// apiServer is the address every pod is given for the Kubernetes API.
func apiServer() []string {
	h, p := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if h == "" || p == "" {
		return nil
	}
	return []string{net.JoinHostPort(h, p)}
}
