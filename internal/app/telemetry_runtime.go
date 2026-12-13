package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	telemetryobs "github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/telemetry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type telemetryRuntime struct {
	store    telemetry.Store
	observer plugin.Observer
	stop     func()
}

func startTelemetryRuntime(ctx context.Context, opt ServeOptions, split *splitDataPlane) (*telemetryRuntime, error) {
	if !opt.EnableTelemetry {
		return nil, nil
	}
	if opt.Mode == "dp" {
		if split == nil {
			return nil, errors.New("telemetry: split data plane runtime is required")
		}
		factory := telemetryobs.Factory{Sink: &splitTelemetrySink{plane: split}}
		instance, err := factory.Create(ctx, nil)
		if err != nil {
			return nil, err
		}
		observer, ok := instance.(plugin.Observer)
		if !ok {
			return nil, errors.New("telemetry observer factory did not produce an Observer")
		}
		return &telemetryRuntime{observer: observer, stop: func() {}}, nil
	}
	driver := strings.ToLower(strings.TrimSpace(opt.TelemetryStoreDriver))
	if driver == "" {
		driver = mainStoreDriver(opt.StoreDSN)
	}
	switch driver {
	case "sqlite":
		return startSQLiteTelemetry(ctx, opt)
	case "postgres":
		return startPostgresTelemetry(ctx, opt)
	case "mysql":
		return nil, errors.New("telemetry_store_unsupported: dedicated telemetry tables are not available for mysql")
	default:
		return nil, errors.New("telemetry_store_unsupported: telemetry store driver is not available in this build")
	}
}

func startSQLiteTelemetry(ctx context.Context, opt ServeOptions) (*telemetryRuntime, error) {
	path, err := resolveTelemetrySQLitePath(opt)
	if err != nil {
		return nil, err
	}
	store, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{
		Path:          path,
		RetentionDays: opt.TelemetryRetentionDays,
		MaxLogRows:    opt.TelemetryMaxLogs,
	})
	if err != nil {
		return nil, err
	}
	return finishTelemetryRuntime(ctx, store, telemetryobs.Factory{Sink: telemetry.BatchSink{Store: store}})
}

func startPostgresTelemetry(ctx context.Context, opt ServeOptions) (*telemetryRuntime, error) {
	dsn := strings.TrimSpace(opt.TelemetryDSN)
	if dsn == "" {
		dsn = strings.TrimSpace(opt.StoreDSN)
	}
	if !isPostgresDSN(dsn) {
		return nil, errors.New("telemetry_store_unsupported: a dedicated postgres telemetry dsn is required")
	}
	store, err := telemetry.OpenPostgres(ctx, telemetry.PostgresOptions{
		DSN:             dsn,
		RetentionDays:   opt.TelemetryRetentionDays,
		MaxLogRows:      opt.TelemetryMaxLogs,
		RollupRetention: 30,
	})
	if err != nil {
		// Never surface a DSN or connection error that may carry credentials.
		return nil, errors.New("telemetry_store_unsupported: dedicated postgres telemetry store is unavailable")
	}
	return finishTelemetryRuntime(ctx, store, telemetryobs.Factory{Sink: telemetry.BatchSink{Store: store}})
}

func finishTelemetryRuntime(ctx context.Context, store telemetry.Store, factory telemetryobs.Factory) (*telemetryRuntime, error) {
	instance, err := factory.Create(ctx, nil)
	if err != nil {
		_ = store.Close(ctx)
		return nil, err
	}
	observer, ok := instance.(plugin.Observer)
	if !ok {
		_ = store.Close(ctx)
		return nil, errors.New("telemetry observer factory did not produce an Observer")
	}
	pruneCtx, cancel := context.WithCancel(ctx)
	go runTelemetryPrune(pruneCtx, store) //nolint:gosec // G118: prune loop outlives serve setup; uses dedicated cancel on shutdown
	return &telemetryRuntime{store: store, observer: observer, stop: cancel}, nil
}

// mainStoreDriver classifies the authoritative configuration store DSN so an
// unsupported driver cannot be mistaken for a SQLite file path.
func mainStoreDriver(dsn string) string {
	switch {
	case isPostgresDSN(dsn):
		return "postgres"
	case strings.HasPrefix(dsn, "mysql://"):
		return "mysql"
	case isSQLiteDSN(dsn):
		return "sqlite"
	default:
		return "unknown"
	}
}

func isPostgresDSN(dsn string) bool {
	return strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
}

func isSQLiteDSN(dsn string) bool {
	return strings.HasPrefix(dsn, "sqlite://") || (dsn != "" && !strings.Contains(dsn, "://"))
}

func resolveTelemetrySQLitePath(opt ServeOptions) (string, error) {
	if dsn := strings.TrimSpace(opt.TelemetryDSN); dsn != "" {
		if !isSQLiteDSN(dsn) {
			return "", errors.New("telemetry_store_unsupported: dedicated telemetry dsn is not a sqlite path")
		}
		path, err := sqlite.ParsePath(dsn)
		if err != nil {
			return "", fmt.Errorf("telemetry dsn: %w", err)
		}
		return path, nil
	}
	if mainStoreDriver(opt.StoreDSN) != "sqlite" {
		return "", errors.New("telemetry_store_unsupported: sqlite telemetry requires a dedicated telemetry dsn")
	}
	mainPath, err := sqlite.ParsePath(opt.StoreDSN)
	if err != nil {
		return "", fmt.Errorf("telemetry default path: %w", err)
	}
	return filepath.Join(filepath.Dir(mainPath), "inferbraid-telemetry.db"), nil
}

func runTelemetryPrune(ctx context.Context, store telemetry.Store) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = store.Prune(context.Background())
		}
	}
}

func (r *telemetryRuntime) close(ctx context.Context) {
	if r == nil {
		return
	}
	if r.stop != nil {
		r.stop()
	}
	if r.store != nil {
		_ = r.store.Close(ctx)
	}
}
