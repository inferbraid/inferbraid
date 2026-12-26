// Package app wires control-plane and data-plane processes for the CLI.
package app

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/dashboard"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	ctrlcallerkeys "github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	dpcallerkeys "github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	dpsignals "github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	observerprom "github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/prometheus"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

// ServeOptions configures merged or split listeners.
type ServeOptions struct {
	Attribution            *attribution.Buffer
	Mode                   string
	ServiceID              string
	StoreDSN               string
	Listen                 string
	AdminListen            string
	ControlListen          string
	ControlURL             string
	ReleaseGroup           string
	TLSCertFile            string
	TLSKeyFile             string
	TLSCAFile              string
	RecoverySocket         string
	RecoveryGeneration     string
	WrappingKeyFile        string
	AdminToken             string
	Production             bool // reject development defaults and require explicit security
	AllowInsecureAdmin     bool // permits non-loopback Admin in merged development mode only
	AdminGrantsFile        string
	AdminTokenFile         string // read the Admin bearer token from this file
	OperatorTokenFile      string // read the dedicated CRD sync bearer token from this file
	DevelopmentPlugins     bool
	PluginTrustFile        string
	PluginCatalogFile      string // trusted local registry of external plugin versions
	DashboardDir           string // optional directory overriding embedded Dashboard assets
	DisableDashboard       bool   // disable serving Dashboard assets on the Admin listener
	MetricsAddr            string // optional protected metrics listener
	Upstream               string // optional demo reverse-proxy base URL
	AllowLoopback          bool   // permits explicitly configured local development backends
	ReadTimeout            time.Duration
	WriteTimeout           time.Duration
	ConnectTimeout         time.Duration
	FirstContentTimeout    time.Duration
	StreamIdleTimeout      time.Duration
	RequestTimeout         time.Duration
	MaxBodyBytes           int64
	MaxReplayBufferBytes   int64
	MaxConcurrent          int
	QueueSlots             int
	MaxQueueWait           time.Duration
	PoolHealth             pipeline.PoolHealthOptions
	EnableTelemetry        bool
	TelemetryStoreDriver   string
	TelemetryDSN           string
	TelemetryRetentionDays int
	TelemetryMaxLogs       int64

	operatorToken string
}

// Serve starts the selected process role and blocks until ctx is canceled.
func Serve(ctx context.Context, opt ServeOptions) error {
	if opt.Mode != "cp" && (opt.RecoverySocket != "" || opt.RecoveryGeneration != "") {
		return errors.New("recovery options require cp mode")
	}
	if opt.Production && opt.DevelopmentPlugins {
		return errors.New("--development-plugins cannot be combined with --production")
	}
	if opt.Upstream != "" && (opt.Production || (opt.Mode != "" && opt.Mode != "merged")) {
		return errors.New("--upstream is only supported in merged development mode")
	}
	if err := configureAdminSecurity(&opt); err != nil {
		return err
	}
	if opt.OperatorTokenFile != "" {
		if opt.Mode == "dp" {
			return errors.New("--operator-token-file is only supported in merged and control-plane modes")
		}
		token, err := loadOperatorTokenFile(opt.OperatorTokenFile, opt.AdminToken)
		if err != nil {
			return err
		}
		opt.operatorToken = token
	}
	if strings.TrimSpace(opt.DashboardDir) != "" {
		indexPath := filepath.Join(opt.DashboardDir, "index.html")
		info, err := os.Stat(indexPath)
		if err != nil || info.IsDir() {
			return fmt.Errorf("dashboard directory has no index.html: %s", opt.DashboardDir)
		}
	}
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
	applyRequestBudgetDefaults(&opt)

	// Merged mode uses a SQLite configuration store. Never interpret another
	// driver's DSN as a filesystem path when telemetry startup must reject it.
	if opt.EnableTelemetry && mainStoreDriver(opt.StoreDSN) != "sqlite" {
		return errors.New("telemetry_store_unsupported: merged telemetry requires a sqlite configuration store")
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
		RequestTimeout: opt.RequestTimeout,
		AllowLoopback:  opt.AllowLoopback,
	})
	metricsRegistry := observerprom.NewRegistry()
	signalStore := dpsignals.NewStore(nil)
	callerKeyView := dpcallerkeys.NewView()
	reg := registry.New()
	if err := builtin.RegisterAllWithHost(reg, builtin.HostInterfaces{
		HTTPTransport:   unavailableExecutorTransport{},
		AccessLog:       os.Stdout,
		CallerKeys:      callerKeyView,
		SignalStore:     signalStore,
		MetricsRegistry: metricsRegistry,
	}); err != nil {
		return err
	}
	if err := registerExternalPlugins(reg, opt); err != nil {
		return err
	}
	callerKeyAuthority := ctrlcallerkeys.NewAuthority(st)
	refreshCallerKeys := func(ctx context.Context) {
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		checkedAt := time.Now()
		if snapshot, err := callerKeyAuthority.Snapshot(readCtx); err == nil {
			callerKeyView.Replace(snapshot, checkedAt)
		}
	}
	// A failed CallerKey read does not block unrelated authentication.
	refreshCallerKeys(ctx)
	callerKeyAuthority.AddPublisher(callerKeyView.Replace)
	host := pluginruntime.NewHost(reg)

	hub := ctrlsync.NewHub(st, []string{"sync/v1"})
	credentialStore := credentials.NewStore(st, keyProvider)
	bindings := credentials.NewMemoryBindings()
	revocationAuthority := revocations.NewAuthority(st)
	admin.AttachRevocationAudit(revocationAuthority, st)
	hub.SetRevocations(revocationAuthority)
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
		signalStore,
	)
	if err != nil {
		return err
	}
	revocationAuthority.SetPublisher(hub.PublishRevocations)
	revocationAuthority.SetWatermarkAdvancer(merged.coordinator.AdvanceRevocationWatermarkTx)
	revocationAuthority.SetWatermarkObserver(merged.coordinator.ObserveRevocationWatermark)
	expiryCtx, stopExpiry := context.WithCancel(ctx)
	go func() {
		_ = merged.coordinator.RunExpiryLoop(expiryCtx, time.Second)
	}()
	go func() {
		_ = merged.withdrawals.RunExpiryLoop(expiryCtx, time.Second)
	}()
	defer stopExpiry()
	syncCtx, stopSync := context.WithCancel(ctx)
	syncDone := make(chan struct{})
	callerKeySyncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		merged.run(syncCtx)
	}()
	go func() {
		defer close(callerKeySyncDone)
		// Commit callbacks are the fast path. Reconcile from the Store if
		// a callback could not read its committed snapshot.
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-syncCtx.Done():
				return
			case <-ticker.C:
				refreshCallerKeys(syncCtx)
			}
		}
	}()
	defer func() {
		stopSync()
		<-syncDone
		<-callerKeySyncDone
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = merged.close(closeCtx)
	}()

	adminSrv := admin.New(st, reg)
	adminSrv.HostCapabilities = merged.engine.caps.Plan()
	adminSrv.StrictEntryAuth = opt.Production
	if opt.operatorToken != "" {
		if err := adminSrv.BindOperator(ctx, opt.operatorToken, adminv1.DefaultNamespace, opt.ReleaseGroup, admin.OperatorTokenGrant()); err != nil {
			return fmt.Errorf("bind operator: %w", err)
		}
	}
	adminSrv.Coordinator = merged.coordinator
	adminSrv.LiveAdmissions = merged.liveAdmissions
	adminSrv.Revocations = revocationAuthority
	adminSrv.CallerKeys = callerKeyAuthority
	adminSrv.DiscoveryAuthority = merged.discoveryAuthority
	versions := declarationVersions{store: st}
	adminSrv.DeclarationVersions = versions
	adminSrv.Credentials = credentialStore
	adminSrv.CredentialVersions = credentialVersionOpener{store: credentialStore}
	adminSrv.ProbeHTTP = client
	adminSrv.ReleaseSubmitter = merged.submitter
	adminSrv.Withdrawals = merged.withdrawals
	adminSrv.AppliedPlan = appliedPlanProvider{runtime: merged}
	adminSrv.Explainer = planExplainer{runtime: merged}

	if err := bindRestricted(adminSrv, opt); err != nil {
		return err
	}
	telRuntime, err := startTelemetryRuntime(ctx, opt, nil)
	if err != nil {
		return err
	}
	defer func() {
		if telRuntime != nil {
			telRuntime.close(context.Background())
		}
	}()
	if telRuntime != nil {
		adminSrv.TelemetryStore = telRuntime.store
		if opt.Attribution == nil {
			adminSrv.Executions = startEvidence(ctx, &opt, nil)
		}
	}

	// A demo upstream is consulted only while no configured plan is serving.
	dataOptions := httpserver.Options{
		Attribution:          opt.Attribution,
		Pin:                  merged.dp.PinHTTP,
		PlanRequired:         opt.Upstream == "",
		Listener:             "data",
		Upstream:             opt.Upstream,
		Client:               client,
		MaxBodyBytes:         opt.MaxBodyBytes,
		MaxReplayBufferBytes: opt.MaxReplayBufferBytes,
		ConnectTimeout:       opt.ConnectTimeout,
		FirstContentTimeout:  opt.FirstContentTimeout,
		StreamIdleTimeout:    opt.StreamIdleTimeout,
		RequestTimeout:       opt.RequestTimeout,
		MaxConcurrent:        opt.MaxConcurrent,
		QueueSlots:           opt.QueueSlots,
		MaxQueueWait:         opt.MaxQueueWait,
		PoolHealthOptions:    opt.PoolHealth,
		UseGuard:             merged.engine.useGuard,
		UseGuardRequired:     true,
		AccessLog:            os.Stdout,
		PlanRegistry:         plans.DefaultRegistry(),
	}
	if telRuntime != nil {
		dataOptions.HostObservers = []plugin.Observer{telRuntime.observer}
	}
	dataSrv := httpserver.NewWithOptions(runner, dataOptions)

	adminHTTP := &http.Server{
		Addr: opt.AdminListen,
		Handler: newAdminSurfaceWithOptions(
			adminSrv,
			mergedAdminHandler(adminSrv.Handler(), merged, versions),
			opt.AdminToken,
			opt.DashboardDir,
			opt.DisableDashboard,
			opt.Production,
		),
		ReadTimeout:  opt.ReadTimeout,
		WriteTimeout: opt.WriteTimeout,
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}
	dataHTTP := &http.Server{
		Addr:        opt.Listen,
		Handler:     proxy.WithWriteBudget(mergedDataHandler(dataSrv.Handler(), merged, opt.Production), opt.WriteTimeout),
		ReadTimeout: opt.ReadTimeout,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 3)
	go func() {
		errCh <- listenAndServe(adminHTTP)
	}()
	go func() {
		errCh <- listenAndServe(dataHTTP)
	}()
	if strings.TrimSpace(opt.MetricsAddr) != "" {
		go func() {
			errCh <- serveMetrics(ctx, opt.MetricsAddr, opt.AdminToken,
				metricsRegistry.HandlerWithDeliveryStats(func() observerprom.DeliveryStats { return observerprom.DeliveryStats(dataSrv.ObserverAckStats()) }))
		}()
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = adminHTTP.Shutdown(shutdownCtx)
		if dataHTTP.Shutdown(shutdownCtx) == nil {
			_ = dataSrv.WaitObservers(shutdownCtx)
		}
		return nil
	case err := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adminHTTP.Shutdown(shutdownCtx)
		if dataHTTP.Shutdown(shutdownCtx) == nil {
			_ = dataSrv.WaitObservers(shutdownCtx)
		}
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

func appBearerMatches(r *http.Request, token string) bool {
	provided, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && token != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(provided)), []byte(token)) == 1
}

func authorizeAppAdmin(w http.ResponseWriter, r *http.Request, token string) bool {
	if appBearerMatches(r, token) {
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

func serveMetrics(ctx context.Context, addr, token string, handler http.Handler) error {
	if strings.TrimSpace(addr) == "" {
		return nil
	}
	server := &http.Server{
		Addr:              addr,
		Handler:           metricsAuthorization(token, handler),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- listenAndServe(server) }()
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
		return nil
	case err := <-done:
		return err
	}
}

func metricsAuthorization(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if !authorizeAppAdmin(w, r, token) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

func releaseMetricsHandler(runtime *controlPlaneRuntime) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, err := runtime.status(r.Context())
		if err != nil {
			http.Error(w, "status unavailable", http.StatusServiceUnavailable)
			return
		}
		converged, _ := status["converged"].(bool)
		convergedValue, unconvergedValue := "0", "1"
		if converged {
			convergedValue, unconvergedValue = "1", "0"
		}
		seconds, _ := status["unconvergedSeconds"].(float64)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintln(w, "# HELP inferbraid_release_converged Whether the committed revision converged across data planes.")
		fmt.Fprintln(w, "# TYPE inferbraid_release_converged gauge")
		fmt.Fprintf(w, "inferbraid_release_converged %s\n", convergedValue)
		fmt.Fprintln(w, "# HELP inferbraid_release_unconverged Whether release convergence is still pending.")
		fmt.Fprintln(w, "# TYPE inferbraid_release_unconverged gauge")
		fmt.Fprintf(w, "inferbraid_release_unconverged %s\n", unconvergedValue)
		fmt.Fprintln(w, "# HELP inferbraid_release_unconverged_seconds Time since the current revision was committed while convergence is pending.")
		fmt.Fprintln(w, "# TYPE inferbraid_release_unconverged_seconds gauge")
		fmt.Fprintf(w, "inferbraid_release_unconverged_seconds %.3f\n", seconds)
	})
}

func applyRequestBudgetDefaults(opt *ServeOptions) {
	if opt.ConnectTimeout == 0 {
		opt.ConnectTimeout = 5 * time.Second
	}
	if opt.FirstContentTimeout == 0 {
		opt.FirstContentTimeout = 30 * time.Second
	}
	if opt.StreamIdleTimeout == 0 {
		opt.StreamIdleTimeout = 30 * time.Second
	}
	if opt.RequestTimeout == 0 {
		if opt.WriteTimeout > 0 {
			opt.RequestTimeout = opt.WriteTimeout
		} else {
			opt.RequestTimeout = 30 * time.Second
		}
	}
	if opt.MaxBodyBytes == 0 {
		opt.MaxBodyBytes = 4 << 20
	}
	if opt.MaxReplayBufferBytes == 0 {
		opt.MaxReplayBufferBytes = 256 << 10
	}
	if opt.PoolHealth.FailureThreshold == 0 {
		opt.PoolHealth.FailureThreshold = 3
	}
	if opt.PoolHealth.Cooldown == 0 {
		opt.PoolHealth.Cooldown = 30 * time.Second
	}
	if opt.PoolHealth.HalfOpenProbes == 0 {
		opt.PoolHealth.HalfOpenProbes = 1
	}
	if opt.PoolHealth.SuccessesToRecover == 0 {
		opt.PoolHealth.SuccessesToRecover = 2
	}
}

func newAdminSurfaceWithOptions(
	server *admin.Server,
	next http.Handler,
	token, dashboardDir string,
	disableDashboard, strict bool,
) http.Handler {
	authorized := adminSessionMiddleware(server, token, mergedAdminAuthorization(server, next, token, strict), strict)
	ready := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/readyz" {
			if server == nil || !adminStoreReady(r.Context(), server.Store) {
				writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
				return
			}
			writeAppJSON(w, http.StatusOK, map[string]string{"status": "ready"})
			return
		}
		authorized.ServeHTTP(w, r)
	})
	assets, ok := resolveDashboardFS(dashboardDir, disableDashboard)
	if !ok {
		return ready
	}
	files := http.FileServerFS(assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			writeAppJSON(w, http.StatusOK, map[string]string{"status": "ok"})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/readyz" {
			ready.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			authorized.ServeHTTP(w, r)
			return
		}
		path := pathpkg.Clean("/" + r.URL.Path)
		if path == "/statusz" || path == "/admin" || strings.HasPrefix(path, "/admin/") {
			authorized.ServeHTTP(w, r)
			return
		}
		relative := strings.TrimPrefix(path, "/")
		if relative != "" && !strings.HasSuffix(relative, "/") && relative != "index.html" {
			if info, statErr := fs.Stat(assets, relative); statErr == nil && !info.IsDir() {
				files.ServeHTTP(w, r)
				return
			}
		}
		if relative != "" && relative != "index.html" && strings.Contains(pathpkg.Base(relative), ".") {
			http.NotFound(w, r)
			return
		}
		// Serve the SPA shell directly without FileServer's /index.html -> ./ redirect.
		indexBytes, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(indexBytes)
		}
	})
}

func resolveDashboardFS(dashboardDir string, disableDashboard bool) (fs.FS, bool) {
	if disableDashboard {
		return nil, false
	}
	if dir := strings.TrimSpace(dashboardDir); dir != "" {
		return os.DirFS(dir), true
	}
	return dashboard.Assets()
}

func mergedDataHandler(base http.Handler, runtime *mergedRuntime, strict bool) http.Handler {
	return withSameHostCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/readyz":
			status := runtime.status()
			ready, _ := status["ready"].(bool)
			if strict {
				if !ready {
					writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
					return
				}
				writeAppJSON(w, http.StatusOK, map[string]string{"status": "ready"})
				return
			}
			code := http.StatusOK
			if !ready {
				code = http.StatusServiceUnavailable
			}
			writeAppJSON(w, code, status)
		case r.Method == http.MethodGet && r.URL.Path == "/statusz":
			if strict {
				http.NotFound(w, r)
				return
			}
			writeAppJSON(w, http.StatusOK, runtime.status())
		default:
			base.ServeHTTP(w, r)
		}
	}))
}

func withSameHostCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" && isSameHostOrigin(origin, r.Host) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isSameHostOrigin(origin, requestHost string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	originHost := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	reqHost := requestHost
	if h, _, splitErr := net.SplitHostPort(requestHost); splitErr == nil {
		reqHost = h
	}
	reqHost = strings.ToLower(strings.TrimSuffix(strings.Trim(reqHost, "[]"), "."))
	return originHost != "" && originHost == reqHost
}

func adminStoreReady(ctx context.Context, st storeapi.Store) bool {
	if st == nil {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := st.Txn(probeCtx, func(tx storeapi.Txn) error {
		_, err := tx.Get(probeCtx, storeapi.Key{Namespace: "system", Kind: "readiness", Name: "store"})
		if errors.Is(err, storeapi.ErrNotFound) {
			return nil
		}
		return err
	})
	return err == nil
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
