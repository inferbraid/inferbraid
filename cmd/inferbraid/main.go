// Command inferbraid is the InferBraid control/data plane entrypoint.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/cli"
	"github.com/inferbraid/inferbraid/internal/version"
)

type runtimeLimits struct {
	connectTimeout      time.Duration
	firstContentTimeout time.Duration
	streamIdleTimeout   time.Duration
	requestTimeout      time.Duration
	maxConcurrent       int
}

func addRuntimeLimitFlags(fs *flag.FlagSet, limits *runtimeLimits) {
	fs.DurationVar(&limits.connectTimeout, "connect-timeout", 0, "upstream connection timeout (default 5s)")
	fs.DurationVar(&limits.firstContentTimeout, "first-content-timeout", 0, "first useful response content timeout (default 30s)")
	fs.DurationVar(&limits.streamIdleTimeout, "stream-idle-timeout", 0, "stream idle timeout after content starts (default 30s)")
	fs.DurationVar(&limits.requestTimeout, "request-timeout", 0, "whole request timeout, including streams (default 30s)")
	fs.IntVar(&limits.maxConcurrent, "max-concurrent", 0, "maximum concurrent admitted requests (0 disables the limit)")
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version":
		fmt.Println(version.String())
	case "recovery":
		if err := runRecovery(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "recovery: %v\n", err)
			os.Exit(1)
		}
	case "serve":
		if err := runServe(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "serve: %v\n", err)
			os.Exit(1)
		}
	case "apply", "preview", "publish", "status", "explain":
		os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func runRecovery(args []string) error {
	fs := flag.NewFlagSet("recovery", flag.ContinueOnError)
	action := fs.String("action", "", "checkpoint or witness")
	source := fs.String("source-file", "", "protected file with the frozen authority DSN")
	group := fs.String("release-group", "", "release group")
	generation := fs.String("generation", "", "current independent recovery generation")
	ca := fs.String("tls-ca", "", "current deployment CA file for checkpoint")
	point := fs.String("checkpoint", "", "private one-use checkpoint path")
	socket := fs.String("socket", "", "private witness Unix socket path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return app.RunRecoveryTool(ctx, *action, *source, *group, *generation, *ca, *point, *socket)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	mode := fs.String("mode", "merged", "process mode: merged, cp, or dp")
	serviceID := fs.String("service-id", "", "stable service identity (required for cp/dp)")
	storeDSN := fs.String("store", "sqlite:///tmp/inferbraid.db", "store DSN (ignored by dp)")
	listen := fs.String("listen", ":8080", "data plane listen address")
	adminListen := fs.String("admin-listen", "", "Admin API listen address (default 127.0.0.1:9090 in merged, :9090 with mTLS in cp)")
	allowInsecureAdmin := fs.Bool("allow-insecure-admin", false, "allow a non-loopback merged Admin listener in development")
	controlListen := fs.String("control-listen", ":9091", "control sync and credential delivery address")
	controlURL := fs.String("control-url", "", "control plane mTLS URL (required by dp)")
	releaseGroup := fs.String("release-group", "default", "release group for this process")
	tlsCert := fs.String("tls-cert", "", "PEM service certificate (required for cp/dp)")
	tlsKey := fs.String("tls-key", "", "PEM service private key (required for cp/dp)")
	tlsCA := fs.String("tls-ca", "", "PEM trusted CA bundle (required for cp/dp)")
	recoverySocket := fs.String("recovery-socket", "", "one-use witness Unix socket for CP restart")
	recoveryGeneration := fs.String("recovery-generation", "", "current independent CP recovery generation")
	wrappingKey := fs.String("wrapping-key-file", "", "credential wrapping key file (required by cp)")
	adminToken := fs.String("admin-token", "", "Admin bearer token (development default: test-token)")
	adminGrantsFile := fs.String("admin-grants-file", "", "restricted Admin grants JSON file")
	adminTokenFile := fs.String("admin-token-file", "", "file containing the Admin bearer token; whitespace is trimmed")
	operatorTokenFile := fs.String("operator-token-file", "", "file containing the dedicated CRD sync bearer token (merged/cp only)")
	developmentPlugins := fs.Bool("development-plugins", false, "allow unsigned plugins in isolated development only")
	pluginTrustFile := fs.String("plugin-trust-file", "", "deployment-owned plugin approvals and installation records")
	pluginCatalogFile := fs.String("plugin-catalog-file", "", "local JSON registry of external plugin versions and Unix sockets")
	production := fs.Bool("production", false, "require explicit non-development security defaults")
	dashboardDir := fs.String("dashboard-dir", "", "optional directory overriding embedded Dashboard assets")
	disableDashboard := fs.Bool("disable-dashboard", false, "disable serving Dashboard assets on the Admin listener")
	metricsAddr := fs.String("metrics-addr", "", "optional protected metrics listen address")
	upstream := fs.String("upstream", "", "optional demo upstream base URL (e.g. http://127.0.0.1:18081)")
	allowLoopback := fs.Bool("allow-loopback", false, "allow configured loopback backends (local development only)")
	enableTelemetry := fs.Bool("enable-telemetry", false, "enable host-managed built-in request telemetry persistence")
	telemetryStoreDriver := fs.String("telemetry-store-driver", "", "telemetry store driver (sqlite, postgres; defaults to the main store driver)")
	telemetryDSN := fs.String("telemetry-dsn", "", "optional dedicated telemetry store DSN")
	telemetryRetentionDays := fs.Int("telemetry-retention-days", 7, "retention window for request telemetry logs")
	telemetryMaxLogs := fs.Int64("telemetry-max-logs", 200000, "maximum retained telemetry request log rows")
	var limits runtimeLimits
	addRuntimeLimitFlags(fs, &limits)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *adminListen == "" {
		*adminListen = app.DefaultAdminListen(*mode)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "inferbraid %s mode=%s service=%s releaseGroup=%s data=%s admin=%s control=%s\n",
		version.String(), *mode, *serviceID, *releaseGroup, *listen, *adminListen, *controlListen)
	return app.Serve(ctx, app.ServeOptions{
		Mode:                   *mode,
		ServiceID:              *serviceID,
		StoreDSN:               *storeDSN,
		Listen:                 *listen,
		AdminListen:            *adminListen,
		AllowInsecureAdmin:     *allowInsecureAdmin,
		ControlListen:          *controlListen,
		ControlURL:             *controlURL,
		ReleaseGroup:           *releaseGroup,
		TLSCertFile:            *tlsCert,
		TLSKeyFile:             *tlsKey,
		TLSCAFile:              *tlsCA,
		RecoverySocket:         *recoverySocket,
		RecoveryGeneration:     *recoveryGeneration,
		WrappingKeyFile:        *wrappingKey,
		AdminToken:             *adminToken,
		Production:             *production,
		AdminGrantsFile:        *adminGrantsFile,
		AdminTokenFile:         *adminTokenFile,
		OperatorTokenFile:      *operatorTokenFile,
		DevelopmentPlugins:     *developmentPlugins,
		PluginTrustFile:        *pluginTrustFile,
		PluginCatalogFile:      *pluginCatalogFile,
		DashboardDir:           *dashboardDir,
		DisableDashboard:       *disableDashboard,
		MetricsAddr:            *metricsAddr,
		Upstream:               *upstream,
		AllowLoopback:          *allowLoopback,
		EnableTelemetry:        *enableTelemetry,
		TelemetryStoreDriver:   *telemetryStoreDriver,
		TelemetryDSN:           *telemetryDSN,
		TelemetryRetentionDays: *telemetryRetentionDays,
		TelemetryMaxLogs:       *telemetryMaxLogs,
		ConnectTimeout:         limits.connectTimeout,
		FirstContentTimeout:    limits.firstContentTimeout,
		StreamIdleTimeout:      limits.streamIdleTimeout,
		RequestTimeout:         limits.requestTimeout,
		MaxConcurrent:          limits.maxConcurrent,
	})
}

func usage() {
	fmt.Fprintf(os.Stderr, `InferBraid - pluginized AI inference gateway

Usage:
  inferbraid version
  inferbraid serve [flags]
  inferbraid recovery --action checkpoint|witness [flags]
  inferbraid apply|preview|publish|status|explain [flags]

Flags for serve:
  --mode string            process mode: merged, cp, or dp (default merged)
  --service-id string      stable service identity (required for cp/dp)
  --store string           store DSN (ignored by dp)
  --listen string          data plane address (default :8080)
  --admin-listen string    Admin API address (defaults to 127.0.0.1:9090 in merged, :9090 with mTLS in cp)
  --allow-insecure-admin   allow a non-loopback merged Admin listener in development
  --control-listen string  control sync address (default :9091)
  --control-url string     control plane mTLS URL (required by dp)
  --release-group string   release group (default default)
  --tls-cert string        PEM service certificate (required for cp/dp)
  --tls-key string         PEM service private key (required for cp/dp)
  --tls-ca string          PEM trusted CA bundle (required for cp/dp)
  --recovery-socket        private one-use Unix witness socket for CP restart
  --recovery-generation    current independent recovery generation
  --wrapping-key-file      credential wrapping key file (required by cp)
  --admin-token string     Admin bearer token (development default: test-token)
  --admin-grants-file      restricted Admin grants JSON file
  --admin-token-file       file containing the Admin bearer token; whitespace is trimmed
  --operator-token-file    file containing the dedicated CRD sync bearer token (merged/cp only)
  --development-plugins    allow unsigned plugins in isolated development only
  --plugin-trust-file      deployment-owned plugin approvals and installation records
  --plugin-catalog-file    local JSON registry of external plugin versions and Unix sockets
  --production             require explicit non-development security defaults
  --dashboard-dir          directory overriding embedded Dashboard assets (optional)
  --disable-dashboard      disable serving Dashboard assets on the Admin listener
  --metrics-addr           protected metrics listen address (optional)
  --upstream string        demo upstream base URL (optional)
  --allow-loopback         allow configured loopback backends (local development only)
  --connect-timeout        upstream connection timeout (default 5s)
  --first-content-timeout  first useful response content timeout (default 30s)
  --stream-idle-timeout    stream idle timeout after content starts (default 30s)
  --request-timeout        whole request timeout, including streams (default 30s)
  --max-concurrent int     maximum concurrent admitted requests (0 disables the limit)

Admin client commands print machine-readable JSON results. Run
  inferbraid apply -h
for flag details.
`)
}
