package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/inferbraid/inferbraid/operator/adminclient"
	"github.com/inferbraid/inferbraid/operator/internal/kubeclient"
	"github.com/inferbraid/inferbraid/operator/internal/manager"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

var version = "dev"

type config struct {
	grants            kubeclient.SecretGrants
	adminEndpoint     string
	identityTokenFile string
	tlsCAFile         string
	tlsCertFile       string
	tlsKeyFile        string
	watchNamespace    string
	releaseGroup      string
	healthAddress     string
}

func main() {
	var cfg config
	flag.StringVar(&cfg.adminEndpoint, "admin-endpoint", "", "InferBraid control-plane Admin API URL")
	flag.StringVar(
		&cfg.identityTokenFile,
		"identity-token-file",
		"",
		"path to the Operator's control-plane bearer token",
	)
	flag.StringVar(&cfg.tlsCAFile, "tls-ca-file", "", "optional control-plane CA bundle")
	flag.StringVar(&cfg.tlsCertFile, "tls-cert-file", "", "optional control-plane client certificate")
	flag.StringVar(&cfg.tlsKeyFile, "tls-key-file", "", "optional control-plane client private key")
	flag.StringVar(
		&cfg.watchNamespace,
		"watch-namespace",
		"",
		"single Kubernetes namespace authorized for projection",
	)
	flag.StringVar(&cfg.healthAddress, "health-address", ":8081", "health probe listen address")
	flag.StringVar(&cfg.releaseGroup, "release-group", "", "dedicated release group managed by this namespace")
	cfg.grants = make(kubeclient.SecretGrants)
	flag.Func("credential-secret", "allowed Credential=Secret:key binding (repeatable, default deny)", cfg.grants.Add)
	flag.Parse()

	if err := run(cfg); err != nil {
		slog.Error("operator stopped", "error", err)
		os.Exit(1)
	}
}

func run(cfg config) error {
	if cfg.adminEndpoint == "" {
		return errors.New("--admin-endpoint is required")
	}
	if len(validation.IsDNS1123Label(cfg.watchNamespace)) != 0 {
		return errors.New("--watch-namespace must be a valid namespace name")
	}
	if strings.TrimSpace(cfg.releaseGroup) == "" || strings.TrimSpace(cfg.releaseGroup) != cfg.releaseGroup {
		return errors.New("--release-group is required")
	}
	token, err := readToken(cfg.identityTokenFile)
	if err != nil {
		return err
	}
	httpClient, err := controlPlaneHTTPClient(cfg)
	if err != nil {
		return err
	}
	admin, err := adminclient.New(adminclient.Config{
		Endpoint:    cfg.adminEndpoint,
		BearerToken: token,
		HTTPClient:  httpClient,
	})
	if err != nil {
		return fmt.Errorf("configure Admin client: %w", err)
	}

	kubeConfig, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("load in-cluster Kubernetes identity: %w", err)
	}
	dynamicClient, err := dynamic.NewForConfig(kubeConfig)
	if err != nil {
		return fmt.Errorf("create Kubernetes client: %w", err)
	}
	control := newController(cfg, dynamicClient, admin, 15*time.Second)
	server := &http.Server{
		Addr:              cfg.healthAddress,
		Handler:           healthHandler(control.Ready),
		ReadHeaderTimeout: 5 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.ListenAndServe()
	}()

	slog.Info(
		"starting operator reconciliation",
		"version", version,
		"namespace", cfg.watchNamespace,
		"release_group", cfg.releaseGroup,
	)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	controllerDone := make(chan struct{})
	go func() {
		defer close(controllerDone)
		control.Run(ctx)
	}()
	defer func() {
		stop()
		<-controllerDone
	}()
	select {
	case <-ctx.Done():
	case err := <-serverErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve health endpoints: %w", err)
		}
	}

	shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownContext); err != nil {
		return fmt.Errorf("shut down health server: %w", err)
	}
	return nil
}

func newController(cfg config, kube dynamic.Interface, admin *adminclient.Client, resync time.Duration) *manager.Manager {
	return manager.New(cfg.watchNamespace, cfg.releaseGroup, kubeclient.New(kube), admin, resync, cfg.grants)
}

func healthHandler(ready func() bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func readToken(path string) (string, error) {
	if path == "" {
		return "", errors.New("--identity-token-file is required")
	}
	value, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read control-plane identity token: %w", err)
	}
	defer clear(value)
	token := strings.TrimSpace(string(value))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("expected one Operator bearer token")
	}
	return token, nil
}

func controlPlaneHTTPClient(cfg config) (*http.Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.tlsCAFile != "" {
		pem, err := os.ReadFile(cfg.tlsCAFile)
		if err != nil {
			return nil, fmt.Errorf("read control-plane CA: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("load system CA pool: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("control-plane CA bundle contains no certificates")
		}
		tlsConfig.RootCAs = roots
	}
	if (cfg.tlsCertFile == "") != (cfg.tlsKeyFile == "") {
		return nil, errors.New("--tls-cert-file and --tls-key-file must be configured together")
	}
	if cfg.tlsCertFile != "" {
		certificate, err := tls.LoadX509KeyPair(cfg.tlsCertFile, cfg.tlsKeyFile)
		if err != nil {
			return nil, fmt.Errorf("load control-plane client identity: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{certificate}
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: tlsConfig,
		},
	}, nil
}
