package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	dpcallerkeys "github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
	dpdiscovery "github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	dprev "github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	dpsignals "github.com/inferbraid/inferbraid/internal/dataplane/signals"
	dpsync "github.com/inferbraid/inferbraid/internal/dataplane/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	observerprom "github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/prometheus"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type planAssembly struct {
	total  int
	digest string
	parts  map[int][]byte
}

// dataPlaneRuntime owns only the request engine and local runtime services.
// Both deployment modes supply credential delivery through the sync boundary.
type dataPlaneRuntime struct {
	host        *pluginruntime.Host
	runner      *pipeline.Runner
	signalStore *dpsignals.Store
	useGuard    revocationUseGuard
	caps        capabilities.Core
}

func newDataPlaneRuntime(host *pluginruntime.Host, runner *pipeline.Runner, signalStore *dpsignals.Store) *dataPlaneRuntime {
	return &dataPlaneRuntime{
		host: host, runner: runner, signalStore: signalStore,
		caps: capabilities.NewCore(builtin.CoreCapabilityManifests(host.RegisteredManifests()), runner != nil && runner.Endpoints != nil),
	}
}

type splitDataPlane struct {
	ingress         splitIngress
	options         ServeOptions
	urls            []string
	client          *dpsync.Client
	session         *dpsync.Session
	engine          *dataPlaneRuntime
	view            *dpdiscovery.View
	discoveryBridge *dpdiscovery.Bridge
	callerKeys      *dpcallerkeys.View
	metrics         *observerprom.Registry
	signals         *dpsignals.Store

	mu              sync.RWMutex
	connectionID    string
	activeURL       string
	nextURL         int
	sessionGen      string
	lastErr         error
	callerKeySync   string
	assemblies      map[string]*planAssembly
	plans           map[string]planv1.Plan
	partitionMarks  map[string]string
	activeDiscovery map[string]syncv1.StreamScope
}

func serveDataPlane(ctx context.Context, opt ServeOptions) error {
	setSplitDefaults(&opt)
	applyRequestBudgetDefaults(&opt)
	if err := validateSplitOptions(opt, false); err != nil {
		return err
	}
	urls, err := parseControlURLs(opt.ControlURL)
	if err != nil {
		return err
	}

	runtime, err := newSplitDataPlane(opt, urls)
	if err != nil {
		return err
	}
	syncCtx, stopSync := context.WithCancel(ctx)
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		runtime.run(syncCtx)
	}()
	defer func() {
		stopSync()
		<-syncDone
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runtime.client.Close()
		_ = runtime.engine.host.Close(closeCtx)
	}()

	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: opt.RequestTimeout,
		AllowLoopback:  opt.AllowLoopback,
	})
	if opt.EnableTelemetry {
		startEvidence(ctx, &opt, runtime)
	}
	telRuntime, err := startTelemetryRuntime(ctx, opt, runtime)
	if err != nil {
		return err
	}
	defer func() {
		if telRuntime != nil {
			telRuntime.close(context.Background())
		}
	}()
	// At most 64 concurrent proxy streams, each with 1 MiB pending SSE data.
	if opt.MaxConcurrent <= 0 || opt.MaxConcurrent > splitMaxConcurrent {
		opt.MaxConcurrent = splitMaxConcurrent
	}
	if opt.WriteTimeout <= 0 || opt.WriteTimeout > 5*time.Second {
		opt.WriteTimeout = 5 * time.Second
	}
	dataOptions := httpserver.Options{
		Attribution:  opt.Attribution,
		Pin:          runtime.client.PinHTTP,
		PlanRequired: opt.Upstream == "",
		Listener:     "data", Upstream: opt.Upstream,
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
		UseGuard:             runtime.engine.useGuard,
		UseGuardRequired:     true,
		AccessLog:            os.Stdout,
	}
	if telRuntime != nil {
		dataOptions.HostObservers = []plugin.Observer{telRuntime.observer}
	}
	dataServer := httpserver.NewWithOptions(runtime.engine.runner, dataOptions)
	dataHTTP := &http.Server{
		Addr:        opt.Listen,
		Handler:     proxy.WithWriteBudget(splitDataHandler(dataServer.Handler(), runtime, opt.Production), opt.WriteTimeout),
		ReadTimeout: opt.ReadTimeout,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	errCh := make(chan error, 2)
	go func() { errCh <- listenAndServe(dataHTTP) }()
	if strings.TrimSpace(opt.MetricsAddr) != "" {
		go func() {
			errCh <- serveMetrics(ctx, opt.MetricsAddr, opt.AdminToken,
				runtime.metrics.HandlerWithDeliveryStats(func() observerprom.DeliveryStats { return observerprom.DeliveryStats(dataServer.ObserverAckStats()) }))
		}()
	}
	shutdown := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if dataHTTP.Shutdown(shutdownCtx) == nil {
			_ = dataServer.WaitObservers(shutdownCtx)
		}
	}
	select {
	case <-ctx.Done():
		shutdown()
		return nil
	case err := <-errCh:
		shutdown()
		return err
	}
}

func newSplitDataPlane(
	opt ServeOptions,
	urls []string,
) (*splitDataPlane, error) {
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
		return nil, err
	}
	if err := registerExternalPlugins(reg, opt); err != nil {
		return nil, err
	}
	host := pluginruntime.NewHost(reg)
	bridge := dpdiscovery.NewBridge(nil, defaultDiscoveryValidityCap, defaultDiscoveryRefreshAhead)
	runner := pipeline.New()
	runner.Endpoints = dpdiscovery.ViewResolver{View: bridge.View, Mode: dpdiscovery.Strict}
	runner.Transport = transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: opt.RequestTimeout,
		AllowLoopback:  opt.AllowLoopback,
	})
	engine := newDataPlaneRuntime(host, runner, signalStore)
	runtime := &splitDataPlane{
		options: opt, urls: append([]string(nil), urls...), engine: engine,
		view:            bridge.View,
		discoveryBridge: bridge,
		callerKeys:      callerKeyView,
		metrics:         metricsRegistry,
		signals:         signalStore,
		assemblies:      make(map[string]*planAssembly),
		plans:           make(map[string]planv1.Plan),
		partitionMarks:  make(map[string]string),
		activeDiscovery: make(map[string]syncv1.StreamScope),
	}
	runtime.ingress.timerLead = splitTimerLead
	runtime.ingress.view = dprev.NewStrictView(opt.ReleaseGroup, nil, 5*time.Second)
	dpClient, err := dpsync.NewClient(dpsync.Config{
		AdmissionCheck: runtime.ingress.allowed,
		InstanceID:     opt.ServiceID,
		SyncVersions:   []string{"sync/v1"},
		PlanVersions:   []string{planv1.SchemaVersion},
		Capabilities:   append(engine.caps.Hello(), splitIngressCapability),
		Revocations:    runtime.ingress.view,
		PrepareRuntime: func(ctx context.Context, plan planv1.Plan, restoring bool) (dpsync.PreparedRuntime, error) {
			return engine.prepareRuntime(ctx, plan, runtime.warmCredentials, restoring)
		},
	})
	if err != nil {
		return nil, err
	}
	runtime.client = dpClient
	engine.useGuard = revocationUseGuard{client: dpClient}
	return runtime, nil
}

func (d *splitDataPlane) run(ctx context.Context) {
	backoff := 50 * time.Millisecond
	for ctx.Err() == nil {
		if err := d.runSession(ctx); err != nil && ctx.Err() == nil {
			d.setError(err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, 2*time.Second)
	}
}

func (d *splitDataPlane) runSession(ctx context.Context) error {
	d.session = d.client.BeginSession()
	defer d.ingress.update(nil, time.Time{})
	d.mu.Lock()
	d.connectionID = ""
	d.sessionGen = ""
	d.callerKeySync = "awaiting_authority"
	d.activeURL = d.urls[d.nextURL%len(d.urls)]
	d.nextURL++
	d.mu.Unlock()
	hello := d.session.Hello()
	outbound := []syncv1.ControlMessage{{Hello: &hello}}
	var orderedCallerKeys bool
	var legacyCallerKeyVersion uint64
	var lastAdmissionRequest time.Time
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		callerKeyVersion := legacyCallerKeyVersion
		var callerKeyGeneration *uint64
		if orderedCallerKeys {
			version, generation := d.callerKeys.Versions()
			callerKeyVersion, callerKeyGeneration = version, &generation
		}
		// A delayed response cannot extend authorization past the freshness
		// window measured from the start of this local check.
		checkedAt := time.Now()
		response, err := d.exchange(ctx, outbound, callerKeyVersion, callerKeyGeneration)
		if err != nil {
			d.client.RetryRetiredReports(outbound)
			return err
		}
		d.ingress.update(response.Admission, checkedAt)
		outbound = nil
		var callerKeyStatus string
		orderedCallerKeys, callerKeyStatus = applyCallerKeyUpdate(d.callerKeys, response, checkedAt, orderedCallerKeys)
		d.ingress.updateKeys(d.callerKeys.Proof())
		if !orderedCallerKeys && response.CallerKeys != nil {
			// Suppress legacy retransmits without installing or acknowledging
			// them as an ordered authorization view.
			legacyCallerKeyVersion = response.CallerKeys.Version
		}
		if err := d.acceptShards(response.PlanShards); err != nil {
			return err
		}
		d.mu.Lock()
		d.connectionID = response.ConnectionID
		d.callerKeySync = callerKeyStatus
		d.mu.Unlock()
		replies, err := d.process(ctx, response.Messages)
		if err != nil {
			return err
		}
		outbound = append(outbound, replies...)
		admissionSent := false
		for _, reply := range replies {
			admissionSent = admissionSent || reply.RequestAdmission != nil
		}
		if !admissionSent && time.Since(lastAdmissionRequest) >= 250*time.Millisecond {
			if request := d.session.RequestAdmissionIfNeeded(); request != nil {
				outbound = append(outbound, syncv1.ControlMessage{RequestAdmission: request})
				admissionSent = true
			}
		}
		if admissionSent {
			lastAdmissionRequest = time.Now()
		}
		outbound = append(outbound, d.client.DrainReports()...)
		refresh, refreshErr := d.session.BeginRevocationRefreshIfNeeded(4 * time.Second)
		if refreshErr != nil {
			return refreshErr
		}
		outbound = append(outbound, refresh...)
		if d.discoveryBridge != nil {
			for _, due := range d.discoveryBridge.DueRefreshes() {
				r := due
				outbound = append(outbound, syncv1.ControlMessage{Refresh: &r})
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (d *splitDataPlane) exchange(
	ctx context.Context,
	messages []syncv1.ControlMessage,
	callerKeyVersion uint64,
	callerKeyGeneration *uint64,
) (controlExchangeResponse, error) {
	d.mu.RLock()
	connectionID := d.connectionID
	d.mu.RUnlock()
	payload, err := json.Marshal(controlExchangeRequest{
		ConnectionID:        connectionID,
		Messages:            messages,
		CallerKeyVersion:    callerKeyVersion,
		CallerKeyGeneration: callerKeyGeneration,
	})
	if err != nil {
		return controlExchangeResponse{}, err
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		strings.TrimRight(d.controlBaseURL(), "/")+controlExchangePath,
		bytes.NewReader(payload),
	)
	if err != nil {
		return controlExchangeResponse{}, err
	}
	d.addRuntimeHeaders(request)
	client, err := d.newControlHTTPClient()
	if err != nil {
		return controlExchangeResponse{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return controlExchangeResponse{}, fmt.Errorf("control exchange: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return controlExchangeResponse{}, fmt.Errorf(
			"control exchange returned %s: %s",
			response.Status,
			strings.TrimSpace(string(body)),
		)
	}
	var result controlExchangeResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxControlBody)).Decode(&result); err != nil {
		return controlExchangeResponse{}, fmt.Errorf("decode control exchange: %w", err)
	}
	if result.ConnectionID == "" || (connectionID != "" && result.ConnectionID != connectionID) {
		return controlExchangeResponse{}, fmt.Errorf("control exchange missing or mismatched connection identity")
	}
	return result, nil
}

func (d *splitDataPlane) newControlHTTPClient() (*http.Client, error) {
	parsed, _ := url.Parse(d.controlBaseURL())
	tlsConfig, err := loadClientTLSConfig(
		d.options.TLSCertFile,
		d.options.TLSKeyFile,
		d.options.TLSCAFile,
		parsed.Hostname(),
	)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout: d.options.WriteTimeout,
		Transport: &http.Transport{
			TLSClientConfig:   tlsConfig,
			DisableKeepAlives: true,
		},
	}, nil
}

func (d *splitDataPlane) addRuntimeHeaders(request *http.Request) {
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-InferBraid-Service-ID", d.options.ServiceID)
	request.Header.Set("X-InferBraid-Release-Group", d.options.ReleaseGroup)
}

func (d *splitDataPlane) process(
	ctx context.Context,
	messages []syncv1.ControlMessage,
) ([]syncv1.ControlMessage, error) {
	var replies []syncv1.ControlMessage
	var obsolete []string
	session := d.session
	defer func() {
		for _, id := range slices.Backward(obsolete) {
			session.DiscardPrepared(id)
		}
	}()
	for _, message := range prioritizeControlMessages(messages) {
		switch {
		case message.HelloAck != nil:
			if message.HelloAck.ReleaseGroup != d.options.ReleaseGroup {
				return nil, fmt.Errorf("control plane assigned wrong release group")
			}
			if err := d.session.AcceptHello(*message.HelloAck); err != nil {
				return nil, err
			}
			if d.discoveryBridge != nil {
				d.discoveryBridge.BeginSession(message.HelloAck.SessionGeneration)
			} else {
				d.view.BeginSession(message.HelloAck.SessionGeneration)
			}
			d.mu.Lock()
			d.sessionGen = message.HelloAck.SessionGeneration
			d.lastErr = nil
			d.mu.Unlock()
			replies = append(replies, d.session.RevocationMessages()...)
		case message.Prepare != nil:
			plan, ok := d.planFor(message.Prepare.ReleaseID)
			if !ok || d.client.RevocationsPending() {
				// Split exchanges resend current commands. Do not retain
				// one that may be superseded before refresh or shard delivery.
				continue
			}
			d.trackWarmupDiscovery(plan)
			replies = append(replies, d.session.Prepare(ctx, *message.Prepare, plan))
		case message.Activate != nil:
			if d.client.RevocationsPending() {
				continue
			}
			next, err := d.activate(ctx, *message.Activate)
			if errors.Is(err, errPlanPending) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if plan, ok := d.planFor(message.Activate.ReleaseID); ok {
				d.trackActiveDiscovery(plan)
			}
			replies = append(replies, next...)
		case message.AdmissionGranted != nil:
			if err := d.session.GrantAdmission(*message.AdmissionGranted); err != nil {
				if errors.Is(err, dpsync.ErrDraining) || errors.Is(err, dpsync.ErrPlanMismatch) {
					continue
				}
				return nil, err
			}
			d.mu.Lock()
			d.lastErr = nil
			d.mu.Unlock()
		case message.Drain != nil:
			replies = append(replies, d.session.Drain(*message.Drain)...)
		case message.Snapshot != nil && message.Snapshot.Scope.Kind == syncv1.StreamRevocations,
			message.RefreshResult != nil && message.RefreshResult.Scope.Kind == syncv1.StreamRevocations,
			message.Delta != nil && message.Delta.Scope.Kind == syncv1.StreamRevocations,
			message.Nack != nil && (message.Nack.Stage == "refresh" || message.Nack.Stage == "resync"):
			next, err := d.session.HandleRevocationMessage(message)
			if err != nil {
				return nil, fmt.Errorf("split revocation update: %w", err)
			}
			if message.RefreshResult != nil && len(next) == 0 {
				d.ingress.renewStreams()
			}
			replies = append(replies, next...)
		case message.RefreshResult != nil && message.RefreshResult.Scope.Kind == syncv1.StreamEndpoints:
			if message.RefreshResult.Scope.ReleaseGroup != d.options.ReleaseGroup {
				return nil, fmt.Errorf("endpoint refresh release group mismatch")
			}
			if d.discoveryBridge != nil {
				if err := d.discoveryBridge.ApplyRefresh(*message.RefreshResult); err == nil {
					d.recordPartition(message.RefreshResult.Scope, message.RefreshResult.Version)
				}
			}
		case message.Delta != nil && message.Delta.Scope.Kind == syncv1.StreamEndpoints:
			if message.Delta.Scope.ReleaseGroup != d.options.ReleaseGroup {
				return nil, fmt.Errorf("endpoint delta release group mismatch")
			}
			if d.discoveryBridge != nil {
				resync, err := d.discoveryBridge.Delta(*message.Delta)
				if resync != nil {
					replies = append(replies, syncv1.ControlMessage{Resync: resync})
				}
				if err == nil {
					d.recordPartition(message.Delta.Scope, message.Delta.Version)
				}
			}
		case message.Snapshot != nil:
			if message.Snapshot.Scope.ReleaseGroup != d.options.ReleaseGroup {
				return nil, fmt.Errorf("snapshot release group mismatch")
			}
			var (
				resync *syncv1.Resync
				err    error
			)
			if d.discoveryBridge != nil {
				resync, err = d.discoveryBridge.Snapshot(*message.Snapshot)
			} else {
				resync, err = d.view.ApplySnapshot(*message.Snapshot)
			}
			if resync != nil {
				replies = append(replies, syncv1.ControlMessage{Resync: resync})
			}
			if errors.Is(err, dpdiscovery.ErrStaleInventory) {
				// The accepted partition and its cursor are unchanged. Keep
				// the session and process the rest of the exchange.
				continue
			}
			if err != nil {
				return nil, err
			}
			d.recordPartition(message.Snapshot.Scope, message.Snapshot.Version)
		case message.Nack != nil:
			// A sibling can fail or commit the candidate while Prepared is in
			// flight. Keep the session and process any co-delivered Activate
			// before discarding an obsolete candidate.
			if n := message.Nack; n.Stage == "prepare" && n.ReleaseID != "" &&
				(n.Reason == "no_active_warming" || n.Reason == "release_id_mismatch") {
				obsolete = append(obsolete, n.ReleaseID)
				continue
			}
			if message.Nack.Stage == "discovery" {
				if d.discoveryBridge != nil {
					if message.Nack.Reason == "writer_handoff" {
						d.discoveryBridge.Planner.SessionRotated()
					} else if message.Nack.ReleaseID != "" {
						d.discoveryBridge.Planner.Failed(message.Nack.ReleaseID)
					}
				}
				continue
			}
			if message.Nack.Stage == "admission" &&
				(admissionPending(message.Nack.Reason) || !d.client.NeedsAdmission()) {
				continue
			}
			return nil, fmt.Errorf("control %s rejected: %s", message.Nack.Stage, message.Nack.Reason)
		}
	}
	return replies, nil
}

func admissionPending(reason string) bool {
	switch reason {
	case "refresh_required", "warming_in_progress", "apply_first", "plan_mismatch", "withdrawal_pending":
		return true
	default:
		return false
	}
}

var errPlanPending = errors.New("plan snapshot is pending")

func (d *splitDataPlane) activate(
	ctx context.Context,
	command syncv1.Activate,
) ([]syncv1.ControlMessage, error) {
	replies := d.session.Activate(command)
	if needsCommittedPlan(replies) {
		plan, ok := d.planFor(command.ReleaseID)
		if !ok {
			return nil, errPlanPending
		}
		result := d.session.PrepareCommitted(ctx, command, plan)
		if result.Nack != nil {
			return []syncv1.ControlMessage{result}, nil
		}
		replies = d.session.Activate(command)
	}
	return replies, nil
}

func (d *splitDataPlane) warmCredentials(
	ctx context.Context,
	plan planv1.Plan,
) (map[string]transport.Credential, error) {
	if len(plan.CredentialVersions) == 0 {
		return nil, nil
	}
	d.mu.RLock()
	connectionID := d.connectionID
	generation := d.sessionGen
	d.mu.RUnlock()
	versionIDs := make([]string, 0, len(plan.CredentialVersions))
	for _, version := range plan.CredentialVersions {
		versionIDs = append(versionIDs, credentials.VersionID(
			version.Namespace, version.Name, version.Version,
		))
	}
	payload, err := json.Marshal(syncv1.GetVersionsRequest{
		PlanIdentity:       plan.Revision,
		CredentialVersions: versionIDs,
		SessionGeneration:  generation,
	})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		strings.TrimRight(d.controlBaseURL(), "/")+credentialDeliveryPath,
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, err
	}
	d.addRuntimeHeaders(request)
	request.Header.Set("X-InferBraid-Connection-ID", connectionID)
	client, err := d.newControlHTTPClient()
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("credential delivery returned %s", response.Status)
	}
	var result syncv1.GetVersionsResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxCredentialBody)).Decode(&result); err != nil {
		return nil, err
	}
	return deliveredCredentials(versionIDs, result)
}

func (d *splitDataPlane) acceptShards(shards []planShard) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, shard := range shards {
		if shard.ReleaseID == "" || shard.Total <= 0 ||
			shard.Index < 0 || shard.Index >= shard.Total || shard.Digest == "" {
			return fmt.Errorf("invalid plan shard")
		}
		assembly := d.assemblies[shard.ReleaseID]
		if assembly == nil {
			assembly = &planAssembly{
				total:  shard.Total,
				digest: shard.Digest,
				parts:  make(map[int][]byte, shard.Total),
			}
			d.assemblies[shard.ReleaseID] = assembly
		}
		if assembly.total != shard.Total || assembly.digest != shard.Digest {
			return fmt.Errorf("plan shard identity changed")
		}
		assembly.parts[shard.Index] = append([]byte(nil), shard.Payload...)
		if len(assembly.parts) != assembly.total {
			continue
		}
		var payload []byte
		for index := 0; index < assembly.total; index++ {
			part, ok := assembly.parts[index]
			if !ok {
				return fmt.Errorf("plan shard set is incomplete")
			}
			payload = append(payload, part...)
		}
		sum := sha256.Sum256(payload)
		if "sha256:"+hex.EncodeToString(sum[:]) != assembly.digest {
			return fmt.Errorf("plan snapshot shard digest mismatch")
		}
		plan, err := planv1.DecodeJSON(payload)
		if err != nil {
			return fmt.Errorf("decode plan snapshot: %w", err)
		}
		computed, err := plan.ComputeDigest()
		if err != nil || computed != plan.Digest {
			return fmt.Errorf("plan snapshot plan digest mismatch")
		}
		d.plans[shard.ReleaseID] = plan
		delete(d.assemblies, shard.ReleaseID)
	}
	return nil
}

func (d *splitDataPlane) planFor(releaseID string) (planv1.Plan, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	plan, ok := d.plans[releaseID]
	return plan, ok
}

func (d *splitDataPlane) recordPartition(scope syncv1.StreamScope, version string) {
	key := string(scope.Kind) + "/" + scope.ReleaseGroup + "/" + scope.PoolUID + "/" + scope.BindingID
	d.mu.Lock()
	d.partitionMarks[key] = version
	d.mu.Unlock()
}

func (d *splitDataPlane) trackWarmupDiscovery(plan planv1.Plan) {
	if d.discoveryBridge == nil {
		return
	}
	for _, pool := range plan.Pools {
		if pool.DiscoveryBindingID == "" || pool.UID == "" {
			continue
		}
		d.discoveryBridge.Need(syncv1.StreamScope{
			Kind:         syncv1.StreamEndpoints,
			ReleaseGroup: plan.ReleaseGroup,
			PoolUID:      pool.UID,
			BindingID:    pool.DiscoveryBindingID,
		}, dpdiscovery.NeedWarmup, true)
	}
}

func (d *splitDataPlane) trackActiveDiscovery(plan planv1.Plan) {
	if d.discoveryBridge == nil {
		return
	}
	d.mu.Lock()
	d.activeDiscovery = syncPlanDiscoveryNeeds(d.discoveryBridge, d.activeDiscovery, plan)
	for _, scope := range d.activeDiscovery {
		d.discoveryBridge.Need(scope, dpdiscovery.NeedWarmup, false)
	}
	d.mu.Unlock()
}

func (d *splitDataPlane) setError(err error) {
	d.mu.Lock()
	d.lastErr = err
	d.mu.Unlock()
}

func (d *splitDataPlane) status() map[string]any {
	current, applied := d.client.CurrentPlan()
	d.mu.RLock()
	lastErr := d.lastErr
	connectionID := d.connectionID
	callerKeySync := d.callerKeySync
	d.mu.RUnlock()
	admitted := d.client.IsAdmitted()
	status := map[string]any{
		"live":            true,
		"ready":           applied && admitted && lastErr == nil,
		"releaseGroup":    d.options.ReleaseGroup,
		"connected":       connectionID != "",
		"applied":         applied,
		"appliedRevision": "",
		"admitted":        admitted,
		"callerKeySync":   callerKeySync,
		"callerKeysFresh": d.callerKeys.Fresh(),
	}
	if applied {
		status["appliedRevision"] = current.Revision
	}
	if lastErr != nil {
		status["error"] = "runtime unavailable"
	}
	return status
}

func splitDataHandler(base http.Handler, runtime *splitDataPlane, strict bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			if r.URL.Path != "/healthz" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				ctx, done := runtime.ingress.track(r.Context())
				defer done()
				if ctx.Err() != nil {
					writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "request_not_admitted", "reason": "request_not_admitted"})
					return
				}
				r = r.WithContext(ctx)
			}
			base.ServeHTTP(w, r)
		}
	})
}

func parseControlURLs(value string) ([]string, error) {
	values := strings.Split(value, ",")
	result := make([]string, 0, len(values))
	for _, current := range values {
		current = strings.TrimSpace(current)
		parsed, err := url.Parse(current)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return nil, fmt.Errorf("data-plane control URL must contain only https URLs")
		}
		result = append(result, strings.TrimRight(current, "/"))
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("data-plane control URL is required")
	}
	return result, nil
}

func (d *splitDataPlane) controlBaseURL() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.activeURL != "" {
		return d.activeURL
	}
	if len(d.urls) != 0 {
		return d.urls[0]
	}
	return ""
}
