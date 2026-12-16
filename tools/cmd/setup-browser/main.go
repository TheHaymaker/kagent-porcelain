// Command setup-browser is the guided browser for one integration setup
// run. Workbench starts it as a pod of its own, with a fresh profile and no
// disk, streams its frames to the person's picture-in-picture panel and
// passes the person's input back. It only reaches the hosts it is given,
// masks secrets before a frame is encoded and keeps no recording. It exits
// when told to stop, when nobody has used it for the idle timeout, or at
// its maximum lifetime.
package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/app"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/config"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/setupbrowser"
)

const name = "setup-browser"

func main() {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	common := app.CommonFlags(fs)
	start := config.String(fs, "start-url", "SETUP_BROWSER_START_URL", "", "the first page, e.g. https://gitlab.com/users/sign_in")
	hosts := config.String(fs, "hosts", "SETUP_BROWSER_HOSTS", "", "comma list of the only hosts the browser may load from, e.g. gitlab.com,*.gitlab-static.net,login.example.com")
	keyFile := config.String(fs, "relay-key-file", "SETUP_BROWSER_RELAY_KEY_FILE", "/var/run/setup-browser/relay-key", "file holding the run's relay key (the server's bearer token)")
	proxy := config.String(fs, "proxy", "SETUP_BROWSER_PROXY", "", "the setup egress proxy as address:port; every request goes through it")
	probe := config.String(fs, "probe", "SETUP_BROWSER_PROBE", "", "comma list of host:port that must not be reachable (default: the API server and 1.1.1.1:443)")
	chrome := config.String(fs, "chrome", "BROWSER_CHROME_PATH", "", "Chromium binary (default: look it up)")
	xvfb := config.String(fs, "xvfb", "SETUP_BROWSER_XVFB", "", "Xvfb binary: run Chromium with a window on a virtual screen instead of headless (bot checks refuse headless browsers)")
	noSandbox := config.Bool(fs, "no-sandbox", "BROWSER_NO_SANDBOX", false, "run Chromium without its sandbox (containers without user namespaces)")
	width := config.Int64(fs, "width", "SETUP_BROWSER_WIDTH", 1280, "viewport width in CSS pixels")
	height := config.Int64(fs, "height", "SETUP_BROWSER_HEIGHT", 800, "viewport height in CSS pixels")
	quality := config.Int64(fs, "quality", "SETUP_BROWSER_QUALITY", 60, "JPEG quality of the frames")
	idle := config.Duration(fs, "idle-timeout", "SETUP_BROWSER_IDLE_TIMEOUT", 15*time.Minute, "exit after this long with no input or control")
	lifetime := config.Duration(fs, "max-lifetime", "SETUP_BROWSER_MAX_LIFETIME", time.Hour, "exit after this long in any case")
	masks := config.String(fs, "mask-selectors", "SETUP_BROWSER_MASK_SELECTORS", "", "comma list of extra CSS selectors to mask")
	_ = fs.Parse(os.Args[1:])
	log := common.Logger(name)

	u, err := url.Parse(*start)
	if err != nil || *start == "" {
		app.Fatal(name, errors.New("-start-url is required"))
	}
	hs, err := setupbrowser.ParseHosts(config.List(*hosts))
	if err != nil {
		app.Fatal(name, err)
	}
	// The pod's own fence is NetworkPolicy: it may reach the egress proxy
	// and nothing else. If it can reach the API server or the internet,
	// the cluster is not enforcing that, so the browser does not start.
	targets := config.List(*probe)
	if len(targets) == 0 {
		targets = []string{"1.1.1.1:443"}
		if h, p := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT"); h != "" && p != "" {
			targets = append(targets, net.JoinHostPort(h, p))
		}
	}
	if *proxy != "" {
		pctx, pcancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := setupbrowser.ProbeClosed(pctx, 3*time.Second, targets...)
		pcancel()
		if err != nil {
			app.Fatal(name, err)
		}
	}
	key, err := os.ReadFile(*keyFile)
	if err != nil {
		app.Fatal(name, err)
	}
	relayKey := strings.TrimSpace(string(key))
	if len(relayKey) < setupbrowser.MinRelayKey {
		app.Fatal(name, errors.New("the relay key is too short"))
	}
	cfg := setupbrowser.Config{StartURL: u, Hosts: hs, Proxy: *proxy, ChromePath: *chrome, NoSandbox: *noSandbox,
		Width: int(*width), Height: int(*height), Quality: int(*quality), MaskSelectors: config.List(*masks)}
	var screen *setupbrowser.Xvfb
	if *xvfb != "" {
		xctx, xcancel := context.WithTimeout(context.Background(), 15*time.Second)
		screen, err = setupbrowser.StartXvfb(xctx, *xvfb, 99, cfg.Width, cfg.Height)
		xcancel()
		if err != nil {
			app.Fatal(name, err)
		}
		defer screen.Stop()
		cfg.Display = screen.Display
	}
	b, err := setupbrowser.Start(cfg, log)
	if err != nil {
		screen.Stop()
		app.Fatal(name, err)
	}
	defer b.Close()

	runner := &setupbrowser.Runner{P: b, Log: log}
	api := &setupbrowser.API{C: b, RelayKey: relayKey, Log: log, Extra: runner.Handler()}
	srv := &http.Server{Addr: *common.Listen, Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("listening", "err", err)
			b.Close()
		}
	}()
	log.Info("setup browser started", "host", u.Hostname(), "hosts", len(hs))

	sig, stopSig := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stopSig()
	deadline := time.NewTimer(*lifetime)
	defer deadline.Stop()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	reason := ""
	for reason == "" {
		select {
		case <-b.Done():
			reason = "closed"
		case <-sig.Done():
			reason = "signal"
		case <-deadline.C:
			reason = "max lifetime"
		case <-tick.C:
			if b.Idle() > *idle {
				reason = "idle"
			}
		}
	}
	log.Info("setup browser ending", "reason", reason)
	b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
