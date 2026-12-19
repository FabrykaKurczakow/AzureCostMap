// Command azurecostmap extracts an Azure estate from Azure Resource Graph into a
// Neo4j property graph, or serves a read-only HTTP API over it. Invocation:
//
//	azurecostmap sync      [--config path]
//	azurecostmap serve     [--config path] [--addr 127.0.0.1:8080]
//	azurecostmap reconcile  --month YYYY-MM --oracle path.xlsx [--config path]
//	azurecostmap export     --format focus-subset --month YYYY-MM [--out file] [--config path]
//
// With no subcommand the behavior defaults to sync. Exit code: 0 on success, 1 on a command failure, 2 on bad args.
//
// This is the composition root: the only place that imports adapter packages. It
// parses args, loads config, builds the outbound adapters (azure source, neo4j
// store), wires the application service, and dispatches to the inbound CLI
// commands. Dependencies point inward — main → adapter → app → domain.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	defaults "github.com/FabrykaKurczakow/AzureCostMap/config"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/inbound/cli"
	httpadapter "github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/inbound/http"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/azure"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/excel"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/focuscsv"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/neo4j"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/adapter/outbound/webhook"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/app/service"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/config"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/port"
	"github.com/FabrykaKurczakow/AzureCostMap/web"
)

const shutdownTimeout = 10 * time.Second

func main() {
	// Bootstrap logger for the pre-config window: it reports a command failure
	// (e.g. config load) raised before cfg.Log.Level is known. Each subcommand
	// builds the real logger from the loaded config once available.
	logger := newLogger(config.DefaultLogLevel)

	// Parse args before installing the signal context so a usage error can
	// os.Exit without skipping a pending deferred stop().
	args, err := cli.ParseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		fmt.Fprintln(os.Stderr, cli.Usage())
		os.Exit(2)
	}

	// run owns the signal context (and its deferred stop); main only maps the
	// result to an exit code, so no os.Exit ever skips a pending defer. The
	// bootstrap logger reports a load/dispatch failure surfaced before config
	// (and thus the real logger) is available.
	if err := run(args); err != nil {
		logger.Error().Err(err).Str("subcommand", args.Mode).Msg("command failed")
		os.Exit(1)
	}
}

// run dispatches the parsed subcommand under a signal-cancelled context. Each
// subcommand loads config and builds its own logger from cfg.Log.Level; the
// bootstrap logger passed to main is reserved for failures raised before that.
func run(args cli.Args) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch args.Mode {
	case "sync":
		return runSync(ctx, args.ConfigPath, args.Month)
	case "serve":
		return runServe(ctx, args.ConfigPath, args.Addr)
	case "reconcile":
		return runReconcile(ctx, args.ConfigPath, args.Month, args.OraclePath)
	case "export":
		return runExport(ctx, args.ConfigPath, args.Month, args.Out)
	default:
		// Unreachable: ParseArgs only returns "sync", "serve", "reconcile", or "export".
		return fmt.Errorf("unknown subcommand %q", args.Mode)
	}
}

// runSync wires the azure source and neo4j store from cfg, builds the sync
// service, and drives it through the inbound CLI command. month (YYYY-MM, possibly
// empty) selects the cost-ingest billing period.
func runSync(ctx context.Context, cfgPath, month string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	logger := newLogger(cfg.Log.Level)

	classification, err := config.LoadComponentMap(cfg.Classification.ComponentMapPath, defaults.ComponentMap())
	if err != nil {
		return fmt.Errorf("loading component map: %w", err)
	}

	store, err := openStore(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer closeStore(store, logger)

	cred, err := azure.NewCredential(azure.CredentialConfig{
		TenantID:        cfg.Azure.TenantID,
		ClientID:        cfg.Azure.ClientID,
		CertificatePath: cfg.Azure.CertificatePath,
		ClientSecret:    cfg.Azure.ClientSecret,
	})
	if err != nil {
		return fmt.Errorf("resolving credential: %w", err)
	}

	source := azure.NewSource(azure.SourceConfig{
		Credential: cred,
		Timeout:    cfg.Extract.HTTPTimeout,
		PageSize:   cfg.Extract.PageSize,
		Logger:     logger,
	})

	reservationClient := azure.NewReservationClient(azure.ReservationConfig{
		TokenProvider: cred,
		Timeout:       cfg.Extract.HTTPTimeout,
		Logger:        logger,
	})

	// Unauthenticated public Retail Prices client — the disk pricing source for
	// right-sizing.
	retailClient := azure.NewRetailClient(azure.RetailConfig{
		Timeout: cfg.Extract.HTTPTimeout,
		Logger:  logger,
	})

	// Azure Monitor platform-metrics client — the :DiskMetric source for right-sizing
	// Reads disk IOPS/BW percentiles off the host VM; needs Monitor Reader
	// on the SP. Uses the same SP cert token provider as the ARM/Reservation clients.
	monitorClient := azure.NewMonitorClient(azure.MonitorConfig{
		TokenProvider: cred,
		Timeout:       cfg.Extract.HTTPTimeout,
		Logger:        logger,
	})

	// retailClient satisfies BOTH the DiskPricingSource (right-sizing) and the
	// ReservationPricingSource (per-resource reservation estimate) ports — it is
	// the same public Retail Prices client, so it is passed for both.
	syncer := service.NewSyncService(source, source, reservationClient, reservationClient, reservationClient, source, reservationClient, retailClient, retailClient, monitorClient, store, store, store, store, service.SyncConfig{
		TenantID:                       cfg.Azure.TenantID,
		MgmtGroup:                      cfg.Azure.MgmtGroup,
		ExpectedSubscriptions:          cfg.Azure.ExpectedSubscriptions,
		DenySubscriptions:              cfg.Azure.DenySubscriptions,
		Classification:                 classification,
		Month:                          month,
		OrphanMinUnattachedDays:        cfg.Recommendations.OrphanMinUnattachedDays,
		OrphanMinSnapshotDays:          cfg.Recommendations.OrphanMinSnapshotDays,
		RightsizeIOPSThresholdPct:      cfg.Recommendations.RightsizeIOPSThresholdPct,
		RightsizeCacheIOPSThresholdPct: cfg.Recommendations.RightsizeCacheIOPSThresholdPct,
		MetricsLookbackDays:            cfg.Recommendations.MetricsLookbackDays,
		SettleHorizonDays:              cfg.Recommendations.SettleHorizonDays,
		ReservationLowUsePct:           cfg.Recommendations.ReservationLowUsePct,
	}, logger)

	// Optional webhook: wrap the sync only when a URL is set, so
	// no notifier exists otherwise. The URL is a secret: only its host is ever logged.
	var run port.Syncer = syncer
	if cfg.Notify.WebhookURL != "" {
		hook, err := webhook.New(cfg.Notify.WebhookURL, cfg.Notify.WebhookFormat, webhook.DefaultTimeout)
		if err != nil {
			return fmt.Errorf("building webhook notifier: %w", err)
		}
		run = service.NewNotifyingSyncer(syncer, store, hook, logger)
	}

	return cli.RunSync(ctx, run, os.Stdout)
}

// runServe opens the store (applying migrations), loads the component map, wires
// the tree and recommendation services and the HTTP tree-API + recommendations-API
// + web-UI handler, and runs the server. The store is threaded into the serve
// command so readiness can verify Neo4j connectivity.
func runServe(ctx context.Context, cfgPath, addr string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	logger := newLogger(cfg.Log.Level)

	store, err := openStore(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer closeStore(store, logger)

	treeSvc := service.NewTreeService(store, logger)
	recSvc := service.NewRecommendationService(store, store, logger)
	assets, err := web.Assets()
	if err != nil {
		return fmt.Errorf("loading web assets: %w", err)
	}
	graphSvc := service.NewGraphService(store, logger)
	budgetSvc := service.NewBudgetService(store, store, cfg.Budget.HeadroomPct, logger)
	utilisationSvc := service.NewReservationUtilisationService(store, store, logger)
	// The Host allowlist covers the API, the SPA and /mcp; /healthz and /readyz in the
	// serve mux stay outside it so orchestrator probes (Host = pod IP) still answer.
	api := httpadapter.AllowHosts(
		httpadapter.NewHandler(treeSvc, treeSvc, recSvc, graphSvc, budgetSvc, utilisationSvc, assets, logger).Handler(),
		cfg.Serve.AllowedHosts,
	)

	return cli.RunServe(ctx, addr, store, api, logger)
}

// runReconcile opens the store read-only, parses the Excel oracle, and ties the
// graph's per-subscription actual cost for month against it, printing an aligned
// report. It needs no Azure source, reservation client, or component map. A
// per-subscription mismatch propagates as a non-zero exit; the M365 gap is
// reported as expected, never a failure.
func runReconcile(ctx context.Context, cfgPath, month, oraclePath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	logger := newLogger(cfg.Log.Level)

	store, err := openStore(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer closeStore(store, logger)

	oracle, err := excel.ParseOracle(oraclePath)
	if err != nil {
		return fmt.Errorf("parsing oracle: %w", err)
	}

	svc := service.NewReconcileService(store, logger)
	return cli.RunReconcile(ctx, func(rctx context.Context) error {
		return svc.Reconcile(rctx, month, oracle)
	})
}

// runExport opens the store (which applies pending migrations, like reconcile)
// and exports month as a focus-subset CSV to out, or to stdout when out is empty.
// Logs go to stderr. The export service refuses an incomplete month and runs its
// self-checks before the writer is called, and the writer creates the file only
// then, so a refused or failed export leaves out unchanged.
func runExport(ctx context.Context, cfgPath, month, out string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	logger := newLogger(cfg.Log.Level)

	store, err := openStore(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer closeStore(store, logger)

	svc := service.NewExportService(store, store, logger)
	writer := focuscsv.New(out, os.Stdout)
	return cli.RunExport(ctx, func(ectx context.Context) error {
		return svc.ExportFOCUS(ectx, month, writer)
	})
}

// openStore opens the Neo4j store from cfg, applying migrations on connect.
func openStore(ctx context.Context, cfg *config.Config, logger zerolog.Logger) (*neo4j.Store, error) {
	store, err := neo4j.Open(ctx, neo4j.Config{
		URI:      cfg.Neo4j.URI,
		Username: cfg.Neo4j.Username,
		Password: cfg.Neo4j.Password,
	}, logger)
	if err != nil {
		return nil, fmt.Errorf("opening store: %w", err)
	}
	return store, nil
}

// closeStore closes the store, logging any close error so it is not silently
// dropped. A fresh bounded context (independent of any already-cancelled signal
// context) is used so shutdown still runs cleanly.
func closeStore(store *neo4j.Store, logger zerolog.Logger) {
	closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if cerr := store.Close(closeCtx); cerr != nil {
		logger.Warn().Err(cerr).Msg("closing store")
	}
}

// newLogger configures zerolog with a console writer at the named level. An
// unparseable name falls back to info; config.Validate already rejects invalid
// levels, so the fallback only guards the fixed bootstrap default.
func newLogger(levelName string) zerolog.Logger {
	level, err := zerolog.ParseLevel(levelName)
	if err != nil {
		level = zerolog.InfoLevel
	}
	return zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr}).
		Level(level).
		With().
		Timestamp().
		Logger()
}
