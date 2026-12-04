// Package app wires control-plane and data-plane processes for the CLI.
package app

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// ServeOptions configures merged or split listeners.
type ServeOptions struct {
	Mode            string
	ServiceID       string
	StoreDSN        string
	Listen          string
	AdminListen     string
	ControlListen   string
	ControlURL      string
	ReleaseGroup    string
	TLSCertFile     string
	TLSKeyFile      string
	TLSCAFile       string
	WrappingKeyFile string
	AdminToken      string
	Upstream        string // optional demo reverse-proxy base URL
	AllowLoopback   bool   // permits explicitly configured local development backends
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
}

// Serve starts the selected process role and blocks until ctx is canceled.
func Serve(ctx context.Context, opt ServeOptions) error {
	switch opt.Mode {
	case "", "merged":
		return serveMerged(ctx, opt)
	case "cp":
		return serveControlPlane(ctx, opt)
	case "dp":
		return serveDataPlane(ctx, opt)
	default:
		return fmt.Errorf("unsupported serve mode %q", opt.Mode)
	}
}

// serveMerged preserves the I-01 single-process deployment.
func serveMerged(ctx context.Context, opt ServeOptions) error {
	if opt.Listen == "" {
		opt.Listen = ":8080"
	}
	if opt.AdminListen == "" {
		opt.AdminListen = ":9090"
	}
	if opt.StoreDSN == "" {
		opt.StoreDSN = "sqlite:///tmp/inferbraid.db"
	}
	if opt.ReleaseGroup == "" {
		opt.ReleaseGroup = "default"
	}
	if opt.ReadTimeout == 0 {
		opt.ReadTimeout = 30 * time.Second
	}
	if opt.WriteTimeout == 0 {
		opt.WriteTimeout = 30 * time.Second
	}

	path, err := sqlite.ParsePath(opt.StoreDSN)
	if err != nil {
		return err
	}
	st, err := sqlite.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(context.Background()) }()

	keyProvider, err := loadMergedWrappingKeyProvider(ctx, path, opt.WrappingKeyFile, st)
	if err != nil {
		return err
	}
	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: opt.WriteTimeout,
		AllowLoopback:  opt.AllowLoopback,
	})
	reg := registry.New()
	if err := builtin.RegisterAllWithHost(reg, builtin.HostInterfaces{
		HTTPTransport: unavailableExecutorTransport{},
	}); err != nil {
		return err
	}
	host := pluginruntime.NewHost(reg)

	hub := ctrlsync.NewHub(st, []string{"sync/v1"})
	credentialStore := credentials.NewStore(st, keyProvider)
	bindings := credentials.NewMemoryBindings()
	revocationAuthority := revocations.NewAuthority(st)
	delivery := credentials.NewDeliveryService(credentialStore, bindings, revocationAuthority)

	runner := pipeline.New()
	runner.Transport = client
	merged, err := newMergedRuntime(
		ctx,
		opt.ReleaseGroup,
		hub,
		host,
		runner,
		bindings,
		delivery,
	)
	if err != nil {
		return err
	}
	syncCtx, stopSync := context.WithCancel(ctx)
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		merged.run(syncCtx)
	}()
	defer func() {
		stopSync()
		<-syncDone
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = merged.close(closeCtx)
	}()

	adminSrv := admin.New(st, reg)
	adminSrv.Coordinator = merged.coordinator
	versions := declarationVersions{store: st}
	adminSrv.DeclarationVersions = versions
	adminSrv.Credentials = credentialStore
	adminSrv.ReleaseSubmitter = merged.submitter
	adminSrv.Withdrawals = merged.withdrawals
	adminSrv.AppliedPlan = appliedPlanProvider{runtime: merged}
	adminSrv.Explainer = planExplainer{runtime: merged}

	// A demo upstream is consulted only while no configured plan is serving.
	dataSrv := httpserver.NewWithOptions(runner, httpserver.Options{
		Pin:          merged.dp.PinHTTP,
		PlanRequired: opt.Upstream == "",
		Listener:     "data",
		Upstream:     opt.Upstream,
		Client:       client,
		StateStore:   protocol.NewMemoryStateStore(),
		PlanRegistry: plans.DefaultRegistry(),
	})

	adminHTTP := &http.Server{
		Addr:         opt.AdminListen,
		Handler:      mergedAdminAuthorization(adminSrv, mergedAdminHandler(adminSrv.Handler(), merged, versions), opt.AdminToken),
		ReadTimeout:  opt.ReadTimeout,
		WriteTimeout: opt.WriteTimeout,
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}
	dataHTTP := &http.Server{
		Addr:        opt.Listen,
		Handler:     proxy.WithWriteBudget(mergedDataHandler(dataSrv.Handler(), merged), opt.WriteTimeout),
		ReadTimeout: opt.ReadTimeout,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 2)
	go func() {
		errCh <- listenAndServe(adminHTTP)
	}()
	go func() {
		errCh <- listenAndServe(dataHTTP)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = adminHTTP.Shutdown(shutdownCtx)
		_ = dataHTTP.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adminHTTP.Shutdown(shutdownCtx)
		_ = dataHTTP.Shutdown(shutdownCtx)
		return err
	}
}

type unavailableExecutorTransport struct{}

func (unavailableExecutorTransport) Execute(
	context.Context,
	plugin.ExecuteInput,
) (plugin.ExecuteResult, error) {
	return plugin.ExecuteResult{}, plugin.NewError(
		plugin.KindUnavailable,
		"kernel_transport_required",
		"the merged request kernel owns upstream transport",
	)
}

func mergedAdminHandler(
	base http.Handler,
	runtime *mergedRuntime,
	versions declarationVersions,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/admin/v1/status" {
			writeAppJSON(w, http.StatusOK, runtime.status())
			return
		}
		if key, ok := declarationKeyForRequest(r); ok {
			buffer := newBufferedResponse()
			base.ServeHTTP(buffer, r)
			if buffer.status == http.StatusOK {
				var response struct {
					Meta struct {
						Revision string `json:"revision"`
					} `json:"meta"`
				}
				if err := json.Unmarshal(buffer.body.Bytes(), &response); err != nil {
					writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{
						"error": "declaration_version_invalid",
					})
					return
				}
				if err := versions.PutDeclarationVersion(
					r.Context(),
					key.Namespace,
					key.Kind,
					key.Name,
					response.Meta.Revision,
					buffer.body.Bytes(),
				); err != nil {
					writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{
						"error": "declaration_version_persist_failed",
					})
					return
				}
			}
			buffer.copyTo(w)
			return
		}
		base.ServeHTTP(w, r)
	})
}

func authorizeAppAdmin(w http.ResponseWriter, r *http.Request, token string) bool {
	provided, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if ok && token != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(provided)), []byte(token)) == 1 {
		return true
	}
	writeAppJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	return false
}

type declarationKey struct {
	Namespace string
	Kind      string
	Name      string
}

func declarationKeyForRequest(r *http.Request) (declarationKey, bool) {
	if r.Method != http.MethodPut {
		return declarationKey{}, false
	}
	const prefix = "/admin/v1/namespaces/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		return declarationKey{}, false
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, prefix), "/")
	if len(parts) < 3 {
		return declarationKey{}, false
	}
	key := declarationKey{Namespace: parts[0]}
	switch {
	case len(parts) == 3 && parts[1] == "entries":
		key.Kind, key.Name = "Entry", parts[2]
	case len(parts) == 5 && parts[1] == "entries" && parts[3] == "routes":
		key.Kind, key.Name = "ModelRoute", parts[4]
	case len(parts) == 3 && parts[1] == "pools":
		key.Kind, key.Name = "BackendPool", parts[2]
	case len(parts) == 5 && parts[1] == "plugins" && parts[3] == "versions":
		key.Kind, key.Name = "PluginVersion", parts[2]+"@"+parts[4]
	default:
		return declarationKey{}, false
	}
	return key, true
}

type bufferedResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func newBufferedResponse() *bufferedResponse {
	return &bufferedResponse{header: make(http.Header), status: http.StatusOK}
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) { b.status = status }

func (b *bufferedResponse) Write(payload []byte) (int, error) {
	return b.body.Write(payload)
}

func (b *bufferedResponse) copyTo(w http.ResponseWriter) {
	for key, values := range b.header {
		w.Header()[key] = append([]string(nil), values...)
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}

func mergedDataHandler(base http.Handler, runtime *mergedRuntime) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/readyz":
			status := runtime.status()
			code := http.StatusOK
			if ready, _ := status["ready"].(bool); !ready {
				code = http.StatusServiceUnavailable
			}
			writeAppJSON(w, code, status)
		case r.Method == http.MethodGet && r.URL.Path == "/statusz":
			writeAppJSON(w, http.StatusOK, runtime.status())
		default:
			base.ServeHTTP(w, r)
		}
	})
}

func writeAppJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func listenAndServe(s *http.Server) error {
	err := s.ListenAndServe()
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("listen %s: %w", s.Addr, err)
}
