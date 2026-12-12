package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
	kconfig "github.com/kagent-dev/kagent/go/core/pkg/config"
	"github.com/kagent-dev/kagent/go/core/pkg/postgres"

	"github.com/thehaymaker/kagent-porcelain/server/internal/config"
	"github.com/thehaymaker/kagent-porcelain/server/internal/integration"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
	wbmigrations "github.com/thehaymaker/kagent-porcelain/server/migrations"
)

// checkIntegrationAccess reports what a GitLab integration's stored token
// may do on its project (--check-integration-access). Operators run it in
// the server's pod, which holds the database login and the credential key;
// it prints check lines, never the token, and changes nothing.
func checkIntegrationAccess(ctx context.Context, kagentPath, wbPath, id string, out io.Writer) error {
	kcfg := &configv1.ControllerConfig{}
	if err := kconfig.Load(kagentPath, kcfg); err != nil {
		return err
	}
	kconfig.DefaultController(kcfg)
	kconfig.ResolveControllerPaths(kcfg, kagentPath)
	cfg, err := config.Load(wbPath)
	if err != nil {
		return err
	}
	ic := cfg.Integrations
	if ic == nil {
		return fmt.Errorf("integrations are not configured")
	}
	sealer, err := integration.LoadSealer(ic.CredentialKeyFile)
	if err != nil {
		return fmt.Errorf("integrations.credentialKeyFile: %w", err)
	}
	dbURL, err := kconfig.ReadSecret(kcfg.GetDatabase().GetReadWrite().GetUrlFile())
	if err != nil {
		return fmt.Errorf("database.readWrite.urlFile: %w", err)
	}
	poolCfg, err := postgres.PoolConfig(strings.TrimSpace(dbURL), kcfg.GetDatabase().GetReadWrite().GetRole())
	if err != nil {
		return fmt.Errorf("database.readWrite: %w", err)
	}
	poolCfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{wbmigrations.Schema}.Sanitize()
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc := &integration.Service{Store: store.New(pool), Sealer: sealer,
		Guard: integration.Guard{AllowedHosts: ic.AllowedHosts, AllowInsecure: ic.AllowInsecure}}
	r, err := svc.Access(ctx, id)
	if err != nil {
		return err
	}
	for _, c := range r.Checks {
		fmt.Fprintf(out, "%-7s %s\n", c.State, c.Message)
	}
	if !r.OK() {
		return fmt.Errorf("integration %s: the token's access falls short", id)
	}
	return nil
}
