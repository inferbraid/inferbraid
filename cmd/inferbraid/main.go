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

	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/cli"
	"github.com/inferbraid/inferbraid/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version":
		fmt.Println(version.String())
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

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	mode := fs.String("mode", "merged", "process mode: merged, cp, or dp")
	serviceID := fs.String("service-id", "", "stable service identity (required for cp/dp)")
	storeDSN := fs.String("store", "sqlite:///tmp/inferbraid.db", "store DSN (ignored by dp)")
	listen := fs.String("listen", ":8080", "data plane listen address")
	adminListen := fs.String("admin-listen", ":9090", "admin API listen address")
	controlListen := fs.String("control-listen", ":9091", "control sync and credential delivery address")
	controlURL := fs.String("control-url", "", "control plane mTLS URL (required by dp)")
	releaseGroup := fs.String("release-group", "default", "release group for this process")
	tlsCert := fs.String("tls-cert", "", "PEM service certificate (required for cp/dp)")
	tlsKey := fs.String("tls-key", "", "PEM service private key (required for cp/dp)")
	tlsCA := fs.String("tls-ca", "", "PEM trusted CA bundle (required for cp/dp)")
	wrappingKey := fs.String("wrapping-key-file", "", "credential wrapping key file (required by cp)")
	adminToken := fs.String("admin-token", "test-token", "Admin bearer token")
	upstream := fs.String("upstream", "", "optional demo upstream base URL (e.g. http://127.0.0.1:18081)")
	allowLoopback := fs.Bool("allow-loopback", false, "allow configured loopback backends (local development only)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "inferbraid %s mode=%s service=%s releaseGroup=%s data=%s admin=%s control=%s\n",
		version.String(), *mode, *serviceID, *releaseGroup, *listen, *adminListen, *controlListen)
	return app.Serve(ctx, app.ServeOptions{
		Mode:            *mode,
		ServiceID:       *serviceID,
		StoreDSN:        *storeDSN,
		Listen:          *listen,
		AdminListen:     *adminListen,
		ControlListen:   *controlListen,
		ControlURL:      *controlURL,
		ReleaseGroup:    *releaseGroup,
		TLSCertFile:     *tlsCert,
		TLSKeyFile:      *tlsKey,
		TLSCAFile:       *tlsCA,
		WrappingKeyFile: *wrappingKey,
		AdminToken:      *adminToken,
		Upstream:        *upstream,
		AllowLoopback:   *allowLoopback,
	})
}

func usage() {
	fmt.Fprintf(os.Stderr, `InferBraid - pluginized AI inference gateway

Usage:
  inferbraid version
  inferbraid serve [flags]
  inferbraid apply|preview|publish|status|explain [flags]

Flags for serve:
  --mode string            process mode: merged, cp, or dp (default merged)
  --service-id string      stable service identity (required for cp/dp)
  --store string           store DSN (ignored by dp)
  --listen string          data plane address (default :8080)
  --admin-listen string    admin API address (default :9090)
  --control-listen string  control sync address (default :9091)
  --control-url string     control plane mTLS URL (required by dp)
  --release-group string   release group (default default)
  --tls-cert string        PEM service certificate (required for cp/dp)
  --tls-key string         PEM service private key (required for cp/dp)
  --tls-ca string          PEM trusted CA bundle (required for cp/dp)
  --wrapping-key-file      credential wrapping key file (required by cp)
  --admin-token string     Admin bearer token (default test-token)
  --upstream string        demo upstream base URL (optional)
  --allow-loopback         allow configured loopback backends (local development only)

Admin client commands print machine-readable JSON results. Run
  inferbraid apply -h
for flag details.
`)
}
