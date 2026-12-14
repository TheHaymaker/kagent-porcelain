// Command browser-mcp is the Workbench browser MCP server (Streamable HTTP):
// a headless Chromium limited to the app's preview origin, for the Verifier.
// With -run it instead runs one script of steps and exits, for use inside a
// SandboxTemplate.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/app"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/browser"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/config"
	"github.com/thehaymaker/kagent-porcelain/tools/internal/gcpauth"
)

const name = "browser-mcp"

func main() {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	common := app.CommonFlags(fs)
	origins := config.String(fs, "allowed-origins", "BROWSER_ALLOWED_ORIGINS", "", "comma list of origins the browser may open, e.g. https://wb-preview-*.europe-west1.run.app")
	chrome := config.String(fs, "chrome", "BROWSER_CHROME_PATH", "", "Chromium binary (default: look it up)")
	noSandbox := config.Bool(fs, "no-sandbox", "BROWSER_NO_SANDBOX", false, "run Chromium without its sandbox (containers without user namespaces)")
	maxSessions := config.Int64(fs, "max-sessions", "BROWSER_MAX_SESSIONS", 4, "concurrent browser sessions")
	idle := config.Duration(fs, "idle-timeout", "BROWSER_IDLE_TIMEOUT", 0, "close sessions idle this long (default 10m)")
	action := config.Duration(fs, "action-timeout", "BROWSER_ACTION_TIMEOUT", 0, "bound on one action (default 30s)")
	iap := config.Bool(fs, "iap-id-token", "BROWSER_IAP_ID_TOKEN", false, "send the pod's Google ID token (Workload Identity) to the preview origin, to pass IAP")
	audience := config.String(fs, "iap-audience", "BROWSER_IAP_AUDIENCE", "", "ID token audience (default: the preview's origin)")
	artifacts := config.String(fs, "artifact-dir", "BROWSER_ARTIFACT_DIR", "", "keep a copy of each screenshot here")
	evidence := config.String(fs, "evidence-bucket", "BROWSER_EVIDENCE_BUCKET", "", "Cloud Storage bucket that keeps every screenshot as screenshots/<sha256>.png, for the board (Workload Identity, create-only)")
	script := fs.String("run", "", "run this JSON script of steps and exit (no MCP server)")
	out := fs.String("out", ".", "with -run: directory for results.json and screenshots")
	_ = fs.Parse(os.Args[1:])

	cfg := browser.Config{ChromePath: *chrome, NoSandbox: *noSandbox, MaxSessions: int(*maxSessions),
		IdleTimeout: *idle, ActionTimeout: *action, IDTokenAudience: *audience, ArtifactDir: *artifacts}
	for _, o := range config.List(*origins) {
		p, err := browser.ParseOrigin(o)
		if err != nil {
			app.Fatal(name, err)
		}
		cfg.AllowedOrigins = append(cfg.AllowedOrigins, p)
	}
	if *iap {
		cfg.IDToken = browser.MetadataIDToken(nil)
	}
	if *evidence != "" {
		hc, err := gcpauth.Client(context.Background(), "https://www.googleapis.com/auth/devstorage.read_write")
		if err != nil {
			app.Fatal(name, err)
		}
		cfg.Evidence = &browser.Evidence{Bucket: *evidence, HTTP: hc}
	}
	if err := cfg.Validate(); err != nil {
		app.Fatal(name, err)
	}
	m := browser.NewManager(cfg)
	defer m.Close()

	if *script != "" {
		b, err := os.ReadFile(*script)
		if err != nil {
			app.Fatal(name, err)
		}
		var sc browser.Script
		if err := json.Unmarshal(b, &sc); err != nil {
			app.Fatal(name, fmt.Errorf("reading the script: %w", err))
		}
		res, err := m.RunScript(sc, *out)
		if err != nil {
			app.Fatal(name, err)
		}
		if len(res) == 0 || !res[len(res)-1].OK {
			m.Close()
			os.Exit(2) // a step failed; results.json says which
		}
		return
	}

	s := common.NewServer(name, browser.Instructions, nil, browser.MaxRequestBytes)
	browser.Register(s, m)
	if err := s.ListenAndServe(*common.Listen); err != nil && err != http.ErrServerClosed {
		app.Fatal(name, err)
	}
}
