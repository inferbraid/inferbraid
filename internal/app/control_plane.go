package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	ctrlcallerkeys "github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	splitIngressCapability = "split-ingress@v1"
	controlExchangePath    = "/internal/control-sync/v1/exchange"
	credentialDeliveryPath = "/internal/credential-delivery/v1/get-versions"
	maxControlBody         = 4 << 20
	maxCredentialBody      = 1 << 20
	planShardSize          = 64 << 10
	sessionIdleLimit       = 2 * time.Minute
)

type controlExchangeRequest struct {
	ConnectionID        string                  `json:"connectionId,omitempty"`
	Messages            []syncv1.ControlMessage `json:"messages,omitempty"`
	CallerKeyVersion    uint64                  `json:"callerKeyVersion,omitempty"`
	CallerKeyGeneration *uint64                 `json:"callerKeyGeneration,omitempty"`
}

type admissionProof struct {
	Grant     syncv1.AdmissionGranted `json:"grant"`
	Watermark *uint64                 `json:"revocationWatermark"`
}

type controlExchangeResponse struct {
	Admission          *admissionProof            `json:"admission,omitempty"`
	ConnectionID       string                     `json:"connectionId"`
	Messages           []syncv1.ControlMessage    `json:"messages,omitempty"`
	PlanShards         []planShard                `json:"planShards,omitempty"`
	CallerKeys         *syncv1.CallerKeySnapshot  `json:"callerKeys,omitempty"`
	CallerKeyAuthority *syncv1.CallerKeyAuthority `json:"callerKeyAuthority,omitempty"`
}

type planShard struct {
	ReleaseID string `json:"releaseId"`
	Index     int    `json:"index"`
	Total     int    `json:"total"`
	Digest    string `json:"digest"`
	Payload   []byte `json:"payload"`
}

type remoteSession struct {
	exchangeMu       sync.Mutex
	connectionID     string
	instanceID       string
	group            string
	fingerprint      string
	generation       string
	lastSeen         time.Time
	pending          []planShard
	queuedPlans      map[string]bool
	discoveryTracker *discoverySessionTracker
	revocationSent   uint64
	refreshUntil     time.Time
	refreshWatermark uint64
}

type controlPlaneRuntime struct {
	evidence      *telemetry.ExecutionStore
	store         storeapi.Store
	group         string
	serviceID     string
	strictPeers   bool
	adminToken    string
	operatorToken string
	bindings      *credentials.MemoryBindings
	delivery      *credentials.DeliveryService
	submitter     *releaseSubmitter
	withdrawals   *withdrawal.Service
	revocations   *ctrlsync.Hub
	callerKeys    *ctrlcallerkeys.Authority
	discovery     *discovery.Authority

	mu       sync.Mutex
	sessions map[string]*remoteSession
}

func newSplitRevocationHub(st storeapi.Store, authority *revocations.Authority) *ctrlsync.Hub {
	hub := ctrlsync.NewHub(st, []string{"sync/v1"})
	hub.SetRevocations(authority)
	authority.SetPublisher(hub.PublishRevocations)
	return hub
}

func serveControlPlane(ctx context.Context, opt ServeOptions) error {
	setSplitDefaults(&opt)
	if err := validateSplitOptions(opt, true); err != nil {
		return err
	}
	st, err := openControlStore(ctx, opt.StoreDSN)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close(context.Background()) }()

	keys, err := loadWrappingKeyProvider(opt.WrappingKeyFile)
	if err != nil {
		return err
	}
	reg := registry.New()
	if err := builtin.RegisterAllWithHost(reg, builtin.HostInterfaces{
		HTTPTransport: unavailableExecutorTransport{},
	}); err != nil {
		return err
	}
	if err := registerExternalPlugins(reg, opt); err != nil {
		return err
	}
	coordinator, err := release.OpenCoordinator(ctx, opt.ReleaseGroup, st, []string{"sync/v1"})
	if err != nil {
		return err
	}
	submitter, err := newReleaseSubmitter(coordinator, st, opt.ReleaseGroup)
	if err != nil {
		return err
	}
	bindings := credentials.NewMemoryBindings()
	credentialStore := credentials.NewStore(st, keys)
	revocationAuthority := revocations.NewAuthority(st)
	admin.AttachRevocationAudit(revocationAuthority, st)
	revocationHub := newSplitRevocationHub(st, revocationAuthority)
	delivery := credentials.NewDeliveryService(
		credentialStore,
		bindings,
		revocationAuthority,
	)
	withdrawalSvc := newWithdrawalService(st, coordinator)
	proof, proofErr := recoveryProof(ctx, st, opt)
	callerKeyAuthority := ctrlcallerkeys.NewAuthority(st)
	discoveryAuthority := discovery.NewAuthority(st, discovery.Options{})
	runtime := &controlPlaneRuntime{
		store: st, group: opt.ReleaseGroup, serviceID: opt.ServiceID,
		strictPeers: opt.Production,
		adminToken:  opt.AdminToken, operatorToken: opt.operatorToken,
		bindings: bindings, delivery: delivery,
		submitter: submitter, withdrawals: withdrawalSvc,
		revocations: revocationHub, callerKeys: callerKeyAuthority,
		discovery: discoveryAuthority,
		sessions:  make(map[string]*remoteSession),
	}

	adminServer := admin.New(st, reg)
	adminServer.HostCapabilities = capabilities.NewCore(builtin.CoreCapabilityManifests(reg.List()), runtime.discovery != nil).Plan()
	adminServer.StrictEntryAuth = opt.Production
	if proofErr == nil && opt.operatorToken != "" {
		if err := adminServer.BindOperator(ctx, opt.operatorToken, adminv1.DefaultNamespace, opt.ReleaseGroup, admin.OperatorTokenGrant()); err != nil {
			return fmt.Errorf("bind operator: %w", err)
		}
	}
	adminServer.Coordinator = coordinator
	adminServer.LiveAdmissions = runtime.liveAdmissions
	adminServer.RequiredAdmissionCapability = splitIngressCapability
	adminServer.Revocations = revocationAuthority
	adminServer.CallerKeys = callerKeyAuthority
	adminServer.DiscoveryAuthority = discoveryAuthority
	revocationAuthority.SetWatermarkAdvancer(coordinator.AdvanceRevocationWatermarkTx)
	revocationAuthority.SetWatermarkObserver(coordinator.ObserveRevocationWatermark)
	versions := declarationVersions{store: st}
	adminServer.DeclarationVersions = versions
	adminServer.Credentials = credentialStore
	adminServer.CredentialVersions = credentialVersionOpener{store: credentialStore}
	adminServer.ProbeHTTP = transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: opt.RequestTimeout,
		AllowLoopback:  opt.AllowLoopback,
	})
	if err := bindRestricted(adminServer, opt); err != nil {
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
		adminServer.TelemetryStore = telRuntime.store
		runtime.evidence = &telemetry.ExecutionStore{}
		adminServer.Executions = runtime.evidence
	}
	adminServer.ReleaseSubmitter = submitter
	adminServer.Withdrawals = withdrawalSvc
	adminServer.ExplainUnavailableReason = splitExplainUnavailableReason

	adminTLS, err := loadServerTLSConfig(opt.TLSCertFile, opt.TLSKeyFile, opt.TLSCAFile)
	if err != nil {
		return err
	}
	controlTLS, err := loadServerTLSConfig(opt.TLSCertFile, opt.TLSKeyFile, opt.TLSCAFile)
	if err != nil {
		return err
	}
	adminHandler := newAdminSurfaceWithOptions(
		adminServer, cpAdminHandler(adminServer.Handler(), runtime, versions),
		opt.AdminToken, opt.DashboardDir, opt.DisableDashboard, opt.Production,
	)
	if opt.Production {
		adminHandler = splitAdminPeerHandler(adminHandler, opt.operatorToken)
	}
	adminHTTP := &http.Server{
		Addr:         opt.AdminListen,
		Handler:      adminHandler,
		TLSConfig:    adminTLS,
		ReadTimeout:  opt.ReadTimeout,
		WriteTimeout: opt.WriteTimeout,
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}
	controlMux := http.NewServeMux()
	controlMux.HandleFunc("POST "+controlExchangePath, runtime.handleExchange)
	controlMux.HandleFunc("POST "+credentialDeliveryPath, runtime.handleCredentialDelivery)
	if telRuntime != nil && telRuntime.store != nil {
		store := telRuntime.store
		controlMux.HandleFunc("POST "+telemetryIngestPath, func(w http.ResponseWriter, r *http.Request) {
			handleTelemetryIngest(w, r, store, runtime)
		})
	}
	controlMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if opt.Production && verifiedPeerIdentity(r.TLS) != peerProbe {
			writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "probe_peer_identity_denied"})
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	controlHTTP := &http.Server{
		Addr:         opt.ControlListen,
		Handler:      controlMux,
		TLSConfig:    controlTLS,
		ReadTimeout:  opt.ReadTimeout,
		WriteTimeout: opt.WriteTimeout,
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}
	if proofErr != nil || !proof.enable(ctx, st, opt, adminTLS, controlTLS) {
		adminHTTP.Handler = recoveryReadOnly(adminHTTP.Handler)
		controlHTTP.Handler = recoveryReadOnly(controlHTTP.Handler)
	} else {
		stopExpiry := startExpiryLoops(ctx, coordinator, withdrawalSvc)
		defer stopExpiry()
	}
	return serveHTTPSWithMetrics(ctx, opt, releaseMetricsHandler(runtime), adminHTTP, controlHTTP)
}

// Both process modes cancel and join their deadline workers before closing the Store.
func startExpiryLoops(ctx context.Context, coordinator *release.Coordinator, withdrawals *withdrawal.Service) func() {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	start := func(name string, run func(context.Context, time.Duration) error) {
		workers.Go(func() {
			if err := run(ctx, time.Second); !errors.Is(err, ctx.Err()) {
				slog.ErrorContext(ctx, "expiry loop stopped unexpectedly", "scan", name)
			}
		})
	}
	start("release", coordinator.RunExpiryLoop)
	start("withdrawal", withdrawals.RunExpiryLoop)
	return func() {
		cancel()
		workers.Wait()
	}
}

func setSplitDefaults(opt *ServeOptions) {
	if opt.ControlListen == "" {
		opt.ControlListen = ":9091"
	}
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
}

func validateSplitOptions(opt ServeOptions, controlPlane bool) error {
	if err := validateServiceCertificate(opt, controlPlane); err != nil {
		return err
	}
	if opt.TLSKeyFile == "" || opt.TLSCAFile == "" {
		return fmt.Errorf("TLS key and trusted CA files are required")
	}
	if opt.ReleaseGroup == "" {
		return fmt.Errorf("release group is required")
	}
	if controlPlane && opt.StoreDSN == "" {
		return fmt.Errorf("control-plane store is required")
	}
	if !controlPlane && opt.ControlURL == "" {
		return fmt.Errorf("data-plane control URL is required")
	}
	return nil
}

func serveHTTPSPair(ctx context.Context, servers ...*http.Server) error {
	errCh := make(chan error, len(servers))
	for _, server := range servers {
		go func(current *http.Server) {
			err := current.ListenAndServeTLS("", "")
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			errCh <- err
		}(server)
	}
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, server := range servers {
			_ = server.Shutdown(shutdownCtx)
		}
		return nil
	case err := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, server := range servers {
			_ = server.Shutdown(shutdownCtx)
		}
		if err == nil {
			return nil
		}
		return err
	}
}

func serveHTTPSWithMetrics(
	ctx context.Context,
	opt ServeOptions,
	metricsHandler http.Handler,
	servers ...*http.Server,
) error {
	runtimeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, len(servers)+1)
	pairDone := make(chan struct{})
	go func() {
		defer close(pairDone)
		errCh <- serveHTTPSPair(runtimeCtx, servers...)
	}()
	metricsDone := make(chan struct{})
	if strings.TrimSpace(opt.MetricsAddr) != "" {
		go func() {
			defer close(metricsDone)
			errCh <- serveMetrics(runtimeCtx, opt.MetricsAddr, opt.AdminToken, metricsHandler)
		}()
	} else {
		close(metricsDone)
	}
	select {
	case <-ctx.Done():
		cancel()
		<-pairDone
		<-metricsDone
		return nil
	case err := <-errCh:
		cancel()
		<-pairDone
		<-metricsDone
		return err
	}
}

func (c *controlPlaneRuntime) handleExchange(w http.ResponseWriter, r *http.Request) {
	identity, fingerprint, ok := c.authenticateRuntime(w, r)
	if !ok {
		return
	}
	var request controlExchangeRequest
	if !decodeLimitedJSON(w, r, maxControlBody, &request) {
		return
	}
	session, first, ok := c.resolveSession(
		r.Context(),
		w,
		request.ConnectionID,
		identity,
		fingerprint,
		request.Messages,
	)
	if !ok {
		return
	}
	session.exchangeMu.Lock()
	defer session.exchangeMu.Unlock()
	started := time.Now()

	coordinator, err := release.OpenCoordinator(
		r.Context(),
		c.group,
		c.store,
		[]string{"sync/v1"},
	)
	if err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store_unavailable"})
		return
	}
	var output []syncv1.ControlMessage
	if first {
		ack, nack, handleErr := coordinator.HandleSplitHello(r.Context(), *request.Messages[0].Hello)
		if handleErr != nil {
			writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hello_failed"})
			return
		}
		if nack != nil {
			c.mu.Lock()
			delete(c.sessions, session.connectionID)
			c.mu.Unlock()
			writeAppJSON(w, http.StatusOK, controlExchangeResponse{
				ConnectionID: session.connectionID, Messages: []syncv1.ControlMessage{{Nack: nack}},
			})
			return
		}
		c.mu.Lock()
		session.generation = ack.SessionGeneration
		c.mu.Unlock()
		if err := c.bindings.BindSession(identity, ack.SessionGeneration); err != nil {
			writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "session_bind_failed"})
			return
		}
		if c.revocations != nil {
			c.revocations.BindSession(c.group, session.instanceID, ack.SessionGeneration)
		}
		output = append(output, syncv1.ControlMessage{HelloAck: &ack})
	} else {
		if member, exists := coordinator.Snapshot().Members[session.instanceID]; exists &&
			member.SessionGeneration != session.generation {
			writeAppJSON(w, http.StatusConflict, map[string]string{"error": "stale_or_replayed_connection"})
			return
		}
		for _, message := range request.Messages {
			if err := message.Validate(); err != nil {
				writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_control_message"})
				return
			}
			next, handleErr := c.handleInbound(r.Context(), coordinator, session, message)
			if handleErr != nil {
				writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "control_update_failed"})
				return
			}
			output = append(output, next...)
			coordinator, err = release.OpenCoordinator(
				r.Context(), c.group, c.store, []string{"sync/v1"},
			)
			if err != nil {
				writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store_unavailable"})
				return
			}
		}
	}
	snapshot := coordinator.Snapshot()
	drain, err := pendingDrain(r.Context(), c.withdrawals, snapshot, session.instanceID, session.generation)
	if err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "withdrawal_unavailable"})
		return
	}
	if drain != nil {
		output = append(output, syncv1.ControlMessage{Drain: drain})
	}
	output, err = c.appendRevocationUpdates(r.Context(), session, snapshot.RevocationWatermark, output)
	if err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "revocations_unavailable"})
		return
	}
	if c.discovery != nil && session.generation != "" {
		output = append(output, pendingDiscoveryMessages(
			r.Context(), c.discovery, c.group, snapshot,
			session.instanceID, session.generation, session.discoveryTracker,
		)...)
	}
	member, sessionKnown := snapshot.Members[session.instanceID]
	sessionBound := sessionKnown && session.generation != "" && member.SessionGeneration == session.generation
	callerKeyProof, callerKeySnap := c.callerKeyUpdate(r.Context(), request, sessionBound)
	planCommands := coordinator.CommandsForSession(session.instanceID, session.generation)
	sendShards := true
	if len(planCommands) != 0 {
		// Another CP can replace the session or advance the release while
		// this exchange prepares its other updates. Select commands and
		// their shards from a fresh authoritative view before delivery.
		current, err := release.OpenCoordinator(r.Context(), c.group, c.store, []string{"sync/v1"})
		if err != nil {
			writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store_unavailable"})
			return
		}
		latest := current.Snapshot()
		if m, ok := latest.Members[session.instanceID]; !ok || m.SessionGeneration != session.generation {
			writeAppJSON(w, http.StatusConflict, map[string]string{"error": "stale_or_replayed_connection"})
			return
		}
		// If newer revocations appeared, the next exchange must deliver
		// them before sending the plan. Preserve already queued shards.
		sendShards = latest.RevocationWatermark == snapshot.RevocationWatermark
		planCommands = nil
		if sendShards {
			planCommands = current.CommandsForSession(session.instanceID, session.generation)
			snapshot = latest
		}
	}
	output = prioritizeControlMessages(append(output, planCommands...))
	var shards []planShard
	if sendShards {
		shards = c.nextCommandPlanShard(session, snapshot, output)
	}
	response := controlExchangeResponse{
		ConnectionID:       session.connectionID,
		Messages:           output,
		PlanShards:         shards,
		CallerKeys:         callerKeySnap,
		CallerKeyAuthority: callerKeyProof,
	}
	// Record only an authority result produced for this exchange. A refresh
	// request in the same batch cannot authorize an admission alongside it.
	for _, reply := range output {
		if result := reply.RefreshResult; result != nil && result.Scope.Kind == syncv1.StreamRevocations && result.SessionGeneration == session.generation {
			c.mu.Lock()
			session.refreshUntil = started.Add(5*time.Second - splitReserve - splitTimerLead)
			session.refreshWatermark = revocationMessageWatermark(reply)
			c.mu.Unlock()
		}
	}
	// Only durable session membership and confirmed Apply can renew ingress.
	if m, ok := snapshot.Members[session.instanceID]; ok && drain == nil && c.revocations != nil &&
		slices.Contains(m.Capabilities, splitIngressCapability) && session.freshRefresh(snapshot.RevocationWatermark) &&
		m.SessionGeneration == session.generation && m.State == release.MemberReady && !m.AwaitingApply &&
		m.AdmissionGeneration != "" && m.AdmissionRevision == m.AppliedRevision && m.AppliedPlanDigest != "" {
		response.Admission = &admissionProof{Watermark: &snapshot.RevocationWatermark, Grant: syncv1.AdmissionGranted{
			SessionGeneration: m.SessionGeneration, AdmissionGeneration: m.AdmissionGeneration,
			Revision: m.AppliedRevision, PlanDigest: m.AppliedPlanDigest,
		}}
	}
	writeAppJSON(w, http.StatusOK, response)
}

// appendRevocationUpdates uses the release state already read on each split
// exchange as the change signal, including writes made by a different CP.
// Send at most one ordinary push, and avoid rereading unchanged facts.
func (c *controlPlaneRuntime) appendRevocationUpdates(
	ctx context.Context,
	session *remoteSession,
	authorityWatermark uint64,
	messages []syncv1.ControlMessage,
) ([]syncv1.ControlMessage, error) {
	if c.revocations == nil || session.generation == "" {
		return messages, nil
	}
	sent := session.revocationSent
	for _, message := range messages {
		sent = max(sent, revocationMessageWatermark(message))
	}
	var push syncv1.ControlMessage
	for _, message := range c.revocations.PendingMessages(c.group, session.instanceID) {
		if message.Snapshot != nil && message.Snapshot.SessionGeneration == session.generation &&
			revocationMessageWatermark(message) > revocationMessageWatermark(push) {
			push = message
		}
	}
	if authorityWatermark > max(sent, revocationMessageWatermark(push)) {
		current, err := c.revocations.RevocationSnapshot(ctx, c.group, session.generation)
		if err != nil {
			return nil, err
		}
		if revocationMessageWatermark(current) < authorityWatermark {
			return nil, fmt.Errorf("revocation snapshot is behind the release watermark")
		}
		push = current
	}
	if watermark := revocationMessageWatermark(push); watermark > sent {
		sent = watermark
		messages = append(messages, push)
	}
	session.revocationSent = sent
	return messages, nil
}

func revocationMessageWatermark(message syncv1.ControlMessage) uint64 {
	var version string
	switch {
	case message.Snapshot != nil && message.Snapshot.Scope.Kind == syncv1.StreamRevocations:
		version = message.Snapshot.Version
	case message.RefreshResult != nil && message.RefreshResult.Scope.Kind == syncv1.StreamRevocations:
		version = message.RefreshResult.Version
	}
	watermark, _ := strconv.ParseUint(version, 10, 64)
	return watermark
}

func (c *controlPlaneRuntime) authenticateRuntime(
	w http.ResponseWriter,
	r *http.Request,
) (credentials.DeliveryIdentity, string, bool) {
	identity := credentials.DeliveryIdentity{
		InstanceID:   r.Header.Get("X-InferBraid-Service-ID"),
		ReleaseGroup: r.Header.Get("X-InferBraid-Release-Group"),
	}
	fingerprint := certificateFingerprint(r.TLS)
	verified := true
	if c.strictPeers {
		certificateIdentity, ok := dataPlanePeerIdentity(verifiedPeerIdentity(r.TLS))
		verified = ok && identity == certificateIdentity &&
			len(r.Header.Values("X-InferBraid-Service-ID")) == 1 &&
			len(r.Header.Values("X-InferBraid-Release-Group")) == 1
		identity = certificateIdentity
	}
	if !verified || fingerprint == "" || identity.InstanceID == "" || identity.ReleaseGroup != c.group {
		writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "runtime_identity_denied"})
		return credentials.DeliveryIdentity{}, "", false
	}
	return identity, fingerprint, true
}

func (c *controlPlaneRuntime) resolveSession(
	ctx context.Context,
	w http.ResponseWriter,
	connectionID string,
	identity credentials.DeliveryIdentity,
	fingerprint string,
	messages []syncv1.ControlMessage,
) (*remoteSession, bool, bool) {
	c.pruneSessions(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if connectionID == "" {
		if len(messages) != 1 || messages[0].Hello == nil ||
			messages[0].Hello.InstanceID != identity.InstanceID {
			writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "hello_required"})
			return nil, false, false
		}
		session := &remoteSession{
			connectionID: randomConnectionID(),
			instanceID:   identity.InstanceID, group: identity.ReleaseGroup,
			fingerprint: fingerprint, lastSeen: time.Now(),
			queuedPlans:      make(map[string]bool),
			discoveryTracker: newDiscoverySessionTracker(),
		}
		c.sessions[session.connectionID] = session
		return session, true, true
	}
	session := c.sessions[connectionID]
	if session == nil ||
		session.instanceID != identity.InstanceID ||
		session.group != identity.ReleaseGroup ||
		session.fingerprint != fingerprint {
		writeAppJSON(w, http.StatusConflict, map[string]string{"error": "stale_or_replayed_connection"})
		return nil, false, false
	}
	session.lastSeen = time.Now()
	return session, false, true
}

func (c *controlPlaneRuntime) handleInbound(
	ctx context.Context,
	coordinator *release.Coordinator,
	session *remoteSession,
	message syncv1.ControlMessage,
) ([]syncv1.ControlMessage, error) {
	var nack *syncv1.Nack
	var err error
	switch {
	case message.Prepared != nil:
		if message.Prepared.SessionGeneration != session.generation {
			return []syncv1.ControlMessage{{Nack: &syncv1.Nack{
				ReleaseID: message.Prepared.ReleaseID, Stage: "prepare", Reason: "stale_session",
			}}}, nil
		}
		nack, err = coordinator.HandlePrepared(ctx, session.instanceID, *message.Prepared)
	case message.Nack != nil:
		if message.Nack.Reason == "stale_session" {
			// A replay from a replaced local connection is not authoritative
			// evidence that the durable candidate is invalid. The current
			// generation will receive the command again.
			return nil, nil
		}
		return nil, coordinator.HandleNackForSession(
			ctx, session.instanceID, session.generation, *message.Nack,
		)
	case message.Applied != nil:
		if message.Applied.SessionGeneration != session.generation {
			return []syncv1.ControlMessage{{Nack: &syncv1.Nack{Stage: "applied", Reason: "stale_session"}}}, nil
		}
		nack, err = coordinator.HandleAppliedForSession(ctx, session.instanceID, *message.Applied)
	case message.RequestAdmission != nil:
		snapshot := coordinator.Snapshot()
		// A compatibility declaration can veto admission, never authorize it.
		if !slices.Contains(snapshot.Members[session.instanceID].Capabilities, splitIngressCapability) {
			return []syncv1.ControlMessage{{Nack: &syncv1.Nack{Stage: "admission", Reason: "split_ingress_required"}}}, nil
		}
		if !session.freshRefresh(snapshot.RevocationWatermark) {
			return []syncv1.ControlMessage{{Nack: &syncv1.Nack{Stage: "admission", Reason: "refresh_required"}}}, nil
		}
		return requestRuntimeAdmission(ctx, c.withdrawals, coordinator, session.instanceID, session.generation, *message.RequestAdmission)
	case message.Drained != nil:
		nack, err = coordinator.HandleDrainedForSession(ctx, session.instanceID, *message.Drained)
		if nack != nil && nack.Reason == "unknown_member" {
			nack = nil // Instance completion already cleared all of its plan references.
		}
	case message.Draining != nil, message.InstanceDrained != nil:
		return nil, recordRuntimeDrain(ctx, c.withdrawals, coordinator, session.instanceID, session.generation, message)
	case (message.Refresh != nil && message.Refresh.Scope.Kind == syncv1.StreamEndpoints) ||
		(message.Resync != nil && message.Resync.Scope.Kind == syncv1.StreamEndpoints):
		return handleInboundDiscoveryMessage(
			ctx, c.discovery, coordinator.Snapshot(),
			session.instanceID, session.generation, session.discoveryTracker, message,
		)
	case message.Refresh != nil, message.Resync != nil, message.Delta != nil:
		if c.revocations == nil {
			return []syncv1.ControlMessage{{Nack: &syncv1.Nack{
				Stage: "revocations", Reason: "revocations_unavailable",
			}}}, nil
		}
		return c.revocations.HandleRevocationMessage(
			ctx, c.group, session.instanceID, session.generation, message,
		)
	default:
		return []syncv1.ControlMessage{{Nack: &syncv1.Nack{
			Stage: "exchange", Reason: "unsupported_inbound_message",
		}}}, nil
	}
	if err != nil {
		return nil, err
	}
	if nack != nil {
		return []syncv1.ControlMessage{{Nack: nack}}, nil
	}
	return nil, nil
}

func (c *controlPlaneRuntime) nextCommandPlanShard(
	session *remoteSession,
	snapshot release.Snapshot,
	messages []syncv1.ControlMessage,
) []planShard {
	c.mu.Lock()
	defer c.mu.Unlock()
	allowed := make(map[string]bool)
	for _, message := range messages {
		releaseID := ""
		if message.Prepare != nil {
			releaseID = message.Prepare.ReleaseID
		} else if message.Activate != nil {
			releaseID = message.Activate.ReleaseID
		}
		if releaseID == "" {
			continue
		}
		allowed[releaseID] = true
		if session.queuedPlans[releaseID] {
			continue
		}
		record, ok := snapshot.Releases[releaseID]
		if !ok || len(record.Plan) == 0 {
			continue
		}
		plan, err := planv1.DecodeJSON(record.Plan)
		if err != nil {
			continue
		}
		shards := shardPlan(releaseID, record.Plan)
		session.pending = append(session.pending, shards...)
		session.queuedPlans[releaseID] = true
		_ = c.allocatePlan(session, plan)
	}
	// A later exchange may no longer authorize the candidate, even if its
	// shards were queued while Prepare was valid. Send only against commands
	// produced for this session on this exchange.
	for len(session.pending) != 0 {
		next := session.pending[0]
		session.pending[0] = planShard{}
		session.pending = session.pending[1:]
		if allowed[next.ReleaseID] {
			return []planShard{next}
		}
	}
	return nil
}

func (c *controlPlaneRuntime) allocatePlan(session *remoteSession, plan planv1.Plan) error {
	versions := make([]credentials.AllocatedVersion, 0, len(plan.CredentialVersions))
	for _, version := range plan.CredentialVersions {
		versions = append(versions, credentials.AllocatedVersion{
			VersionID: credentials.VersionID(version.Namespace, version.Name, version.Version),
			Scope:     credentials.ScopeUpstreamOutbound,
		})
	}
	return c.bindings.AllocatePlan(credentials.PlanAllocation{
		Identity: credentials.DeliveryIdentity{
			InstanceID: session.instanceID, ReleaseGroup: session.group,
		},
		SessionGeneration: session.generation,
		PlanIdentity:      plan.Revision,
		State:             credentials.PlanCandidate,
		Versions:          versions,
	})
}

func (c *controlPlaneRuntime) handleCredentialDelivery(w http.ResponseWriter, r *http.Request) {
	identity, fingerprint, ok := c.authenticateRuntime(w, r)
	if !ok {
		return
	}
	connectionID := r.Header.Get("X-InferBraid-Connection-ID")
	c.mu.Lock()
	session := c.sessions[connectionID]
	valid := session != nil &&
		session.instanceID == identity.InstanceID &&
		session.group == identity.ReleaseGroup &&
		session.fingerprint == fingerprint
	c.mu.Unlock()
	if !valid {
		writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "credential_identity_denied"})
		return
	}
	var request syncv1.GetVersionsRequest
	if !decodeLimitedJSON(w, r, maxCredentialBody, &request) {
		return
	}
	response, err := c.delivery.GetVersions(
		credentials.WithDeliveryIdentity(r.Context(), identity),
		request,
	)
	if err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "credential_delivery_failed"})
		return
	}
	writeAppJSON(w, http.StatusOK, response)
}

func (c *controlPlaneRuntime) pruneSessions(ctx context.Context) {
	now := time.Now()
	var expired []*remoteSession
	c.mu.Lock()
	for id, session := range c.sessions {
		if now.Sub(session.lastSeen) > sessionIdleLimit {
			expired = append(expired, session)
			delete(c.sessions, id)
		}
	}
	c.mu.Unlock()
	for _, session := range expired {
		session.exchangeMu.Lock()
		generation := session.generation
		session.exchangeMu.Unlock()
		coordinator, err := release.OpenCoordinator(
			ctx, c.group, c.store, []string{"sync/v1"},
		)
		if err == nil {
			_ = coordinator.HandleSessionLoss(ctx, session.instanceID, generation)
		}
	}
}

func cpAdminHandler(
	base http.Handler,
	runtime *controlPlaneRuntime,
	versions declarationVersions,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operatorStatus := r.Method == http.MethodGet &&
			r.URL.Path == "/admin/v1/status"
		protectedStatus := operatorStatus || (r.Method == http.MethodGet &&
			(r.URL.Path == "/admin/v1/diagnostics" || r.URL.Path == "/admin/v1/grpc-status"))
		operatorAuthorized := operatorStatus && appBearerMatches(r, runtime.operatorToken)
		if protectedStatus && !operatorAuthorized && !authorizeAppAdmin(w, r, runtime.adminToken) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/status":
			status, err := runtime.status(r.Context())
			if err != nil {
				writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "status_unavailable"})
				return
			}
			writeAppJSON(w, http.StatusOK, status)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/diagnostics":
			status, err := runtime.status(r.Context())
			if err != nil {
				writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "diagnostics_unavailable"})
				return
			}
			writeAppJSON(w, http.StatusOK, map[string]any{
				"status":      status,
				"limits":      map[string]int{"maxResponseBytes": 1 << 20},
				"sideEffects": []string{},
			})
			return
		case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/grpc-status":
			writeAppJSON(w, http.StatusNotImplemented, map[string]string{
				"status": "stub", "note": "Admin gRPC transport is not wired in I-02; REST uses the shared service DTOs",
			})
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
				if json.Unmarshal(buffer.body.Bytes(), &response) == nil {
					if err := versions.PutDeclarationVersion(
						r.Context(), key.Namespace, key.Kind, key.Name,
						response.Meta.Revision, buffer.body.Bytes(),
					); err != nil {
						writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{
							"error": "declaration_version_persist_failed",
						})
						return
					}
				}
			}
			buffer.copyTo(w)
			return
		}
		base.ServeHTTP(w, r)
	})
}

func (c *controlPlaneRuntime) status(ctx context.Context) (map[string]any, error) {
	coordinator, err := release.OpenCoordinator(ctx, c.group, c.store, []string{"sync/v1"})
	if err != nil {
		return nil, err
	}
	snapshot := coordinator.Snapshot()
	var candidate any
	if snapshot.Warming != nil {
		p := snapshot.Warming.Prepare
		candidate = map[string]string{"releaseId": p.ReleaseID, "releaseGroup": p.ReleaseGroup, "candidateRevision": p.CandidateRevision, "planDigest": p.PlanDigest}
	}
	progress := admin.GroupProgress(admin.AdmissionView(snapshot, splitIngressCapability))
	converged := snapshot.CommittedRevision != "" && progress.Applied == progress.Registered && progress.Admitted == progress.Registered
	var lastCommittedAt time.Time
	for _, record := range snapshot.CommitRecords {
		if record.DesiredRevision != snapshot.CommittedRevision ||
			record.PlanDigest != snapshot.CommittedPlanDigest {
			continue
		}
		if lastCommittedAt.IsZero() || record.CommittedAt.After(lastCommittedAt) {
			lastCommittedAt = record.CommittedAt
		}
	}
	unconvergedSeconds := 0.0
	if !converged && !lastCommittedAt.IsZero() {
		unconvergedSeconds = time.Since(lastCommittedAt).Seconds()
		if unconvergedSeconds < 0 {
			unconvergedSeconds = 0
		}
	}
	var committedAt string
	if !lastCommittedAt.IsZero() {
		committedAt = lastCommittedAt.UTC().Format(time.RFC3339Nano)
	}
	groups := []adminv1.ReleaseGroupStatus{{
		ReleaseGroup:    snapshot.ReleaseGroup,
		DesiredRevision: snapshot.CommittedRevision,
		Converged:       converged,
	}}
	return map[string]any{
		"serviceIdentity":       c.serviceID,
		"releaseGroup":          c.group,
		"candidate":             candidate,
		"committedRevision":     snapshot.CommittedRevision,
		"committedPlanDigest":   snapshot.CommittedPlanDigest,
		"committedAt":           committedAt,
		"converged":             converged,
		"unconvergedSeconds":    unconvergedSeconds,
		"releaseGroups":         groups,
		"memberSummary":         progress,
		"endpointWatermarks":    []any{},
		"observationWatermarks": []any{},
		"revocationWatermark":   snapshot.RevocationWatermark,
	}, nil
}

func decodeLimitedJSON(w http.ResponseWriter, r *http.Request, limit int64, output any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return false
	}
	return true
}

func randomConnectionID() string {
	value := make([]byte, 24)
	if _, err := rand.Read(value); err != nil {
		panic(err)
	}
	return hex.EncodeToString(value)
}

func shardPlan(releaseID string, payload []byte) []planShard {
	sum := sha256.Sum256(payload)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	total := (len(payload) + planShardSize - 1) / planShardSize
	if total == 0 {
		total = 1
	}
	shards := make([]planShard, 0, total)
	for index := 0; index < total; index++ {
		start := index * planShardSize
		end := min(start+planShardSize, len(payload))
		shards = append(shards, planShard{
			ReleaseID: releaseID,
			Index:     index, Total: total, Digest: digest,
			Payload: append([]byte(nil), payload[start:end]...),
		})
	}
	return shards
}

func prioritizeControlMessages(messages []syncv1.ControlMessage) []syncv1.ControlMessage {
	output := append([]syncv1.ControlMessage(nil), messages...)
	sort.SliceStable(output, func(i, j int) bool {
		return controlPriority(output[i]) < controlPriority(output[j])
	})
	return output
}

func controlPriority(message syncv1.ControlMessage) int {
	switch {
	case message.HelloAck != nil:
		return -1
	case message.Drain != nil:
		return 0
	case message.RefreshResult != nil && message.RefreshResult.Scope.Kind != syncv1.StreamEndpoints:
		return 0
	case message.Snapshot != nil && message.Snapshot.Scope.Kind == syncv1.StreamRevocations,
		message.Delta != nil && message.Delta.Scope.Kind == syncv1.StreamRevocations:
		return 0
	case message.Nack != nil && message.Nack.Stage == "refresh":
		return 0
	case message.Activate != nil, message.AdmissionGranted != nil:
		return 1
	case message.Prepare != nil:
		return 2
	case message.Snapshot != nil && message.Snapshot.Scope.Kind == syncv1.StreamEndpoints:
		return 3
	case message.RefreshResult != nil && message.RefreshResult.Scope.Kind == syncv1.StreamEndpoints:
		return 3
	case message.Snapshot != nil:
		return 4
	default:
		return 3
	}
}

// Only the CP authority response sets these values, never a peer cursor.
func (s *remoteSession) freshRefresh(watermark uint64) bool {
	return time.Now().Before(s.refreshUntil) && s.refreshWatermark >= watermark
}

// The durable coordinator owns grants. A local session proves freshness only
// for its exact generation. Other replicas' sessions remain unknown.
func (c *controlPlaneRuntime) liveAdmissions(s release.Snapshot) bool {
	if s.ReleaseGroup != c.group {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	seen := make(map[string]bool, len(s.Members))
	for _, session := range c.sessions {
		member, ok := s.Members[session.instanceID]
		if ok && member.AdmissionRevision != "" && slices.Contains(member.Capabilities, splitIngressCapability) &&
			session.freshRefresh(s.RevocationWatermark) && session.group == s.ReleaseGroup &&
			session.generation == member.SessionGeneration && !session.lastSeen.After(now) && now.Sub(session.lastSeen) <= sessionIdleLimit {
			seen[session.instanceID] = true
		}
	}
	return len(seen) == len(s.Members)
}
