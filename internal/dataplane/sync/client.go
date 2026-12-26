// Package sync implements the data-plane side of the control-sync lifecycle.
package sync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
)

var (
	// ErrNotAdmitted prevents request scheduling before ingress authorization.
	ErrNotAdmitted = errors.New("data plane is not admitted")
	// ErrNoCurrentPlan indicates that no execution plan can be pinned.
	ErrNoCurrentPlan = errors.New("data plane has no current plan")
	// ErrStaleSession indicates that a reply belongs to a replaced control session.
	ErrStaleSession = errors.New("stale control session")
	// ErrNegotiation indicates an invalid Hello/HelloAck negotiation result.
	ErrNegotiation = errors.New("control session negotiation failed")
	// ErrPlanMismatch indicates that a reply does not match the applied plan.
	ErrPlanMismatch = errors.New("control message does not match the applied plan")
	// ErrDraining indicates that instance ingress is being drained.
	ErrDraining = errors.New("data plane instance is draining")
	// ErrRevocationViewUnavailable prevents new use when no local revocation
	// view is installed. Missing views always fail closed.
	ErrRevocationViewUnavailable = errors.New("data plane revocation view is unavailable")
)

// RevocationSink is the local, Store-free revocation view consumed by the sync
// client. Implementations must fail closed when freshness cannot be proven.
type RevocationSink interface {
	BeginSession(string)
	Session() string
	BeginRefresh(string) (syncv1.Refresh, error)
	ApplyRefresh(syncv1.RefreshResult) error
	ApplySnapshot(syncv1.Snapshot) error
	FreshForSession(string) bool
	RejectRefresh(string)
	CheckNewUse(syncv1.RevocationKind, string) error
	Track(context.Context, syncv1.RevocationKind, string) (context.Context, func())
	TrackCancellation(syncv1.RevocationKind, string, context.CancelCauseFunc) func()
}

// WarmupHook prepares one class of immutable plan dependency.
type WarmupHook func(context.Context, planv1.Plan) error

// WarmupHooks contains the dependency-specific plan warmup operations.
type WarmupHooks struct {
	Adapters      WarmupHook
	Plugins       WarmupHook
	Credentials   WarmupHook
	RequiredViews WarmupHook
}

// Config configures a data-plane control-sync client.
type Config struct {
	// AdmissionCheck optionally enforces a local split-mode lease under the client lock.
	AdmissionCheck  func(syncv1.AdmissionGranted) bool
	InstanceID      string
	SyncVersions    []string
	PlanVersions    []string
	Capabilities    []string
	BuiltinVersions []syncv1.ImplementationVersion
	Holder          *plan.Holder
	Warmup          WarmupHooks
	PrepareRuntime  func(context.Context, planv1.Plan, bool) (PreparedRuntime, error)
	Revocations     RevocationSink
}

// PreparedRuntime owns the dependencies warmed for one candidate. Activate
// transfers their ownership to the published plan; Discard abandons a candidate.
type PreparedRuntime interface {
	Activate() (value any, reclaim func(), err error)
	Discard()
}

// Client owns the applied plan, admission gate, and one current control session.
type Client struct {
	admissionCheck  func(syncv1.AdmissionGranted) bool
	instanceID      string
	syncVersions    []string
	planVersions    []string
	capabilities    []string
	builtinVersions []syncv1.ImplementationVersion
	holder          *plan.Holder
	warmup          WarmupHooks
	prepareRuntime  func(context.Context, planv1.Plan, bool) (PreparedRuntime, error)
	revocations     RevocationSink

	transition sync.Mutex
	mu         sync.Mutex

	nextSession         uint64
	currentSession      uint64
	closed              bool
	releaseGroup        string
	sessionGeneration   string
	prepareSequence     uint64
	staged              *stagedPlan
	activated           map[string]string
	admitted            bool
	admissionGeneration string
	draining            *instanceDrain
	pendingDrained      []plan.Identity
	pendingInstances    []string
	demoRequests        int
	nextRefresh         uint64
	pendingRevocation   []syncv1.ControlMessage
}

type stagedPlan struct {
	command  syncv1.Prepare
	plan     planv1.Plan
	sequence uint64
	runtime  PreparedRuntime
}

type instanceDrain struct {
	withdrawalID string
}

// Session is a handle bound to one local control connection attempt.
type Session struct {
	client *Client
	id     uint64
}

// NewClient creates a data-plane sync client.
func NewClient(cfg Config) (*Client, error) {
	if cfg.InstanceID == "" {
		return nil, fmt.Errorf("dataplane sync: instance ID is required")
	}
	if len(cfg.SyncVersions) == 0 {
		return nil, fmt.Errorf("dataplane sync: at least one sync version is required")
	}
	if len(cfg.PlanVersions) == 0 {
		return nil, fmt.Errorf("dataplane sync: at least one plan version is required")
	}
	holder := cfg.Holder
	if holder == nil {
		holder = &plan.Holder{}
	}
	client := &Client{
		admissionCheck:  cfg.AdmissionCheck,
		instanceID:      cfg.InstanceID,
		syncVersions:    append([]string(nil), cfg.SyncVersions...),
		planVersions:    append([]string(nil), cfg.PlanVersions...),
		capabilities:    append([]string(nil), cfg.Capabilities...),
		builtinVersions: append([]syncv1.ImplementationVersion(nil), cfg.BuiltinVersions...),
		holder:          holder,
		warmup:          cfg.Warmup,
		prepareRuntime:  cfg.PrepareRuntime,
		revocations:     cfg.Revocations,
		activated:       make(map[string]string),
	}
	holder.AddReclaimHook(client.planReclaimed)
	holder.AddIdleHook(client.pinsIdle)
	return client, nil
}

// BeginSession replaces the prior control connection. It preserves the applied
// plan and an already-live instance's admission state.
func (c *Client) BeginSession() *Session {
	c.transition.Lock()
	defer c.transition.Unlock()
	c.mu.Lock()
	c.nextSession++
	c.currentSession = c.nextSession
	if c.admissionCheck != nil {
		c.admitted = false
	}
	c.releaseGroup = ""
	c.sessionGeneration = ""
	c.pendingRevocation = nil
	if c.revocations != nil {
		c.revocations.BeginSession("")
	}
	previous := c.staged
	c.staged = nil
	c.prepareSequence++
	session := &Session{client: c, id: c.currentSession}
	c.mu.Unlock()
	previous.discard()
	return session
}

// Hello returns the negotiation inputs for this session.
func (s *Session) Hello() syncv1.Hello {
	if s == nil || s.client == nil {
		return syncv1.Hello{}
	}
	applied, _ := s.client.holder.Load()
	return syncv1.Hello{
		InstanceID:      s.client.instanceID,
		AppliedRevision: applied.Revision,
		SyncVersions:    append([]string(nil), s.client.syncVersions...),
		PlanVersions:    append([]string(nil), s.client.planVersions...),
		Capabilities:    append([]string(nil), s.client.capabilities...),
		BuiltinVersions: append([]syncv1.ImplementationVersion(nil), s.client.builtinVersions...),
	}
}

// AcceptHello validates HelloAck and establishes the authoritative session generation.
func (s *Session) AcceptHello(ack syncv1.HelloAck) error {
	if s == nil || s.client == nil {
		return ErrStaleSession
	}
	c := s.client
	c.transition.Lock()
	defer c.transition.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentSession != s.id {
		return ErrStaleSession
	}
	if ack.ReleaseGroup == "" || ack.SessionGeneration == "" ||
		!contains(c.syncVersions, ack.SelectedSyncVersion) {
		return ErrNegotiation
	}
	if current, ok := c.holder.Load(); ok &&
		current.ReleaseGroup != "" && current.ReleaseGroup != ack.ReleaseGroup {
		return fmt.Errorf("%w: release group changed from %q to %q",
			ErrNegotiation, current.ReleaseGroup, ack.ReleaseGroup)
	}
	c.releaseGroup = ack.ReleaseGroup
	c.sessionGeneration = ack.SessionGeneration
	if c.revocations != nil {
		c.revocations.BeginSession(ack.SessionGeneration)
		c.nextRefresh++
		refresh, err := c.revocations.BeginRefresh(
			fmt.Sprintf("revocations-%d-%d", s.id, c.nextRefresh))
		if err != nil {
			return fmt.Errorf("dataplane sync: begin revocation refresh: %w", err)
		}
		c.pendingRevocation = append(c.pendingRevocation,
			syncv1.ControlMessage{Refresh: &refresh})
	}
	return nil
}

// RevocationMessages returns the authoritative refresh started by AcceptHello
// and any follow-up resync requests. Callers send these on the control stream.
func (s *Session) RevocationMessages() []syncv1.ControlMessage {
	if s == nil || s.client == nil {
		return nil
	}
	c := s.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentSession != s.id {
		return nil
	}
	out := c.pendingRevocation
	c.pendingRevocation = nil
	return out
}

type revocationFreshness interface {
	NeedsRefresh(time.Duration) bool
	BeginRefresh(string) (syncv1.Refresh, error)
}

// BeginRevocationRefreshIfNeeded starts one authoritative refresh when the
// local view is missing or near expiry. Callers must send the returned
// messages on the control stream.
func (s *Session) BeginRevocationRefreshIfNeeded(leeway time.Duration) ([]syncv1.ControlMessage, error) {
	if s == nil || s.client == nil {
		return nil, ErrStaleSession
	}
	c := s.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentSession != s.id || c.sessionGeneration == "" {
		return nil, ErrStaleSession
	}
	freshness, ok := c.revocations.(revocationFreshness)
	if !ok || !freshness.NeedsRefresh(leeway) {
		return nil, nil
	}
	c.nextRefresh++
	refresh, err := freshness.BeginRefresh(fmt.Sprintf("revocations-%d-%d", s.id, c.nextRefresh))
	if err != nil {
		return nil, fmt.Errorf("dataplane sync: begin revocation refresh: %w", err)
	}
	return []syncv1.ControlMessage{{Refresh: &refresh}}, nil
}

// HandleRevocationMessage consumes revocation-scoped stream messages and
// returns resync requests when freshness or identity cannot be proven.
func (s *Session) HandleRevocationMessage(msg syncv1.ControlMessage) ([]syncv1.ControlMessage, error) {
	if s == nil || s.client == nil {
		return nil, ErrStaleSession
	}
	c := s.client
	c.mu.Lock()
	generation := c.sessionGeneration
	valid := c.currentSession == s.id && generation != ""
	c.mu.Unlock()
	if !valid {
		return nil, ErrStaleSession
	}
	if c.revocations == nil {
		return nil, ErrRevocationViewUnavailable
	}
	switch {
	case msg.Snapshot != nil && msg.Snapshot.Scope.Kind == syncv1.StreamRevocations:
		if err := c.revocations.ApplySnapshot(*msg.Snapshot); err != nil {
			return []syncv1.ControlMessage{c.revocationResync("snapshot_rejected")}, nil
		}
	case msg.RefreshResult != nil && msg.RefreshResult.Scope.Kind == syncv1.StreamRevocations:
		if err := c.revocations.ApplyRefresh(*msg.RefreshResult); err != nil {
			return []syncv1.ControlMessage{c.revocationResync("refresh_rejected")}, nil
		}
	case msg.Delta != nil && msg.Delta.Scope.Kind == syncv1.StreamRevocations:
		return []syncv1.ControlMessage{c.revocationResync("delta_not_supported")}, nil
	case msg.Nack != nil && msg.Nack.Stage == "refresh":
		c.revocations.RejectRefresh(generation)
	}
	return nil, nil
}

func (c *Client) revocationResync(reason string) syncv1.ControlMessage {
	c.mu.Lock()
	generation := c.sessionGeneration
	group := c.releaseGroup
	c.mu.Unlock()
	return syncv1.ControlMessage{Resync: &syncv1.Resync{
		Scope: syncv1.StreamScope{
			Kind:         syncv1.StreamRevocations,
			ReleaseGroup: group,
		},
		Reason:            reason,
		SessionGeneration: generation,
	}}
}

// CheckNewUse is the request-path revocation gate. A missing or expired local
// view fails closed; no Store or control-plane lookup occurs on this path.
func (c *Client) CheckNewUse(kind syncv1.RevocationKind, versionID string) error {
	if c == nil || c.revocations == nil {
		return ErrRevocationViewUnavailable
	}
	return c.revocations.CheckNewUse(kind, versionID)
}

// TrackStream pins in-flight work to one immutable version for targeted hard
// revocation cancellation.
func (c *Client) TrackStream(
	parent context.Context,
	kind syncv1.RevocationKind,
	versionID string,
) (streamCtx context.Context, release func()) {
	if c == nil || c.revocations == nil {
		return context.WithCancel(parent)
	}
	return c.revocations.Track(parent, kind, versionID)
}

// RevocationsPending reports whether the configured view cannot support warmup yet.
func (c *Client) RevocationsPending() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.revocationsReadyLocked()
}

func (c *Client) revocationsReadyLocked() bool {
	return c.revocations == nil || c.revocations.FreshForSession(c.sessionGeneration)
}

// TrackCancellation links one already-owned work context to a revocable version.
func (c *Client) TrackCancellation(kind syncv1.RevocationKind, versionID string, cancel context.CancelCauseFunc) func() {
	if c == nil || c.revocations == nil {
		return func() {}
	}
	return c.revocations.TrackCancellation(kind, versionID, cancel)
}

// Prepare validates and warms a full candidate plan without changing request traffic.
func (s *Session) Prepare(
	ctx context.Context,
	command syncv1.Prepare,
	candidate planv1.Plan,
) syncv1.ControlMessage {
	if s == nil || s.client == nil {
		return nack(command.ReleaseID, "prepare", "stale_session")
	}
	return s.prepare(ctx, command, candidate, false)
}

// PrepareCommitted warms a committed plan when an Activate arrives without a
// local prepared candidate (for example after startup or reconnection).
func (s *Session) PrepareCommitted(ctx context.Context, command syncv1.Activate, candidate planv1.Plan) syncv1.ControlMessage {
	if s == nil || s.client == nil {
		return nack(command.ReleaseID, "prepare", "stale_session")
	}
	return s.prepare(ctx, syncv1.Prepare{
		ReleaseID: command.ReleaseID, ReleaseGroup: command.ReleaseGroup,
		CandidateRevision: command.Revision, PlanDigest: command.PlanDigest,
		SessionGeneration: command.SessionGeneration,
	}, candidate, true)
}

func (s *Session) prepare(ctx context.Context, command syncv1.Prepare, candidate planv1.Plan, committed bool) syncv1.ControlMessage {
	c := s.client
	c.mu.Lock()
	reason := c.validateCommandLocked(s.id, command.ReleaseGroup, command.SessionGeneration)
	if reason == "" && command.ReleaseID == "" {
		reason = "missing_release_id"
	}
	if reason == "" && !committed && c.admitted && command.AdmissionGeneration != c.admissionGeneration {
		reason = "stale_admission"
	}
	if reason == "" && !c.revocationsReadyLocked() {
		reason = "revocations_refresh_pending"
	}
	if reason == "" && !c.supportsPlanVersion(candidate.SchemaVersion) {
		reason = "unsupported_plan_version"
	}
	if reason != "" {
		c.mu.Unlock()
		return nack(command.ReleaseID, "prepare", reason)
	}
	if c.staged != nil && samePrepare(c.staged.command, command) {
		prepared := preparedFrom(command)
		c.mu.Unlock()
		return syncv1.ControlMessage{Prepared: &prepared}
	}
	c.prepareSequence++
	sequence := c.prepareSequence
	c.mu.Unlock()

	validated, reason := c.validatePlan(command, candidate)
	if reason != "" {
		return nack(command.ReleaseID, "prepare", reason)
	}
	for _, step := range []struct {
		name string
		hook WarmupHook
	}{
		{name: "adapters", hook: c.warmup.Adapters},
		{name: "plugins", hook: c.warmup.Plugins},
		{name: "credentials", hook: c.warmup.Credentials},
		{name: "required_views", hook: c.warmup.RequiredViews},
	} {
		if err := ctx.Err(); err != nil {
			return nack(command.ReleaseID, "prepare", "warmup_canceled")
		}
		if step.hook == nil {
			continue
		}
		if err := step.hook(ctx, plan.Clone(validated)); err != nil {
			return nack(command.ReleaseID, "prepare",
				fmt.Sprintf("warmup_%s: %v", step.name, err))
		}
	}

	next := &stagedPlan{command: command, plan: validated, sequence: sequence}
	if c.prepareRuntime != nil {
		runtime, err := c.prepareRuntime(ctx, plan.Clone(validated), committed)
		if err != nil {
			return nack(command.ReleaseID, "prepare", fmt.Sprintf("warmup_runtime: %v", err))
		}
		next.runtime = runtime
	}
	// On success, discard the previous candidate; otherwise discard this one.
	discard := next
	defer func() { discard.discard() }()
	c.mu.Lock()
	defer c.mu.Unlock()
	if reason := c.validateCommandLocked(s.id, command.ReleaseGroup, command.SessionGeneration); reason != "" {
		return nack(command.ReleaseID, "prepare", reason)
	}
	if !c.revocationsReadyLocked() {
		return nack(command.ReleaseID, "prepare", "revocations_refresh_pending")
	}
	if sequence != c.prepareSequence {
		return nack(command.ReleaseID, "prepare", "superseded_prepare")
	}
	if digest, exists := c.activated[validated.Revision]; exists {
		current, _ := c.holder.Load()
		if current.Revision != validated.Revision || digest != validated.Digest {
			return nack(command.ReleaseID, "prepare", "non_regressing_revision")
		}
	}
	discard = c.staged
	c.staged = next
	prepared := preparedFrom(command)
	return syncv1.ControlMessage{Prepared: &prepared}
}

func (s *stagedPlan) discard() {
	if s != nil && s.runtime != nil {
		s.runtime.Discard()
	}
}

// DiscardPrepared retires only the named candidate in this session.
// A committed plan and its existing request pins are owned by the holder.
func (s *Session) DiscardPrepared(releaseID string) {
	c := s.client
	c.mu.Lock()
	staged := c.staged
	if c.currentSession != s.id || staged == nil || staged.command.ReleaseID != releaseID {
		c.mu.Unlock()
		return
	}
	c.staged = nil
	c.mu.Unlock()
	staged.discard()
}

// Activate atomically switches new request pins to the latest prepared plan.
// The command is trusted as the control plane's committed-plan notification.
func (s *Session) Activate(command syncv1.Activate) []syncv1.ControlMessage {
	if s == nil || s.client == nil {
		return []syncv1.ControlMessage{nack("", "activate", "stale_session")}
	}
	c := s.client
	c.transition.Lock()
	defer c.transition.Unlock()

	c.mu.Lock()
	reason := c.validateCommandLocked(s.id, command.ReleaseGroup, command.SessionGeneration)
	if reason != "" {
		c.mu.Unlock()
		return []syncv1.ControlMessage{nack(command.ReleaseID, "activate", reason)}
	}
	if !c.revocationsReadyLocked() {
		c.mu.Unlock()
		return []syncv1.ControlMessage{nack(command.ReleaseID, "activate", "revocations_refresh_pending")}
	}
	current, hasCurrent := c.holder.Load()
	if hasCurrent && current.Revision == command.Revision && current.Digest == command.PlanDigest {
		if !c.supportsPlanVersion(current.SchemaVersion) {
			c.mu.Unlock()
			return []syncv1.ControlMessage{nack(command.ReleaseID, "activate", "unsupported_plan_version")}
		}
		output := c.appliedMessagesLocked(command)
		c.mu.Unlock()
		return output
	}
	if c.staged == nil ||
		c.staged.command.ReleaseID != command.ReleaseID ||
		c.staged.command.ReleaseGroup != command.ReleaseGroup ||
		c.staged.plan.Revision != command.Revision ||
		c.staged.plan.Digest != command.PlanDigest {
		c.mu.Unlock()
		return []syncv1.ControlMessage{nack(command.ReleaseID, "activate", "candidate_not_prepared")}
	}
	if digest, exists := c.activated[command.Revision]; exists &&
		(!hasCurrent || current.Revision != command.Revision || digest != command.PlanDigest) {
		c.mu.Unlock()
		return []syncv1.ControlMessage{nack(command.ReleaseID, "activate", "non_regressing_revision")}
	}
	staged := c.staged
	next := staged.plan
	c.staged = nil
	c.mu.Unlock()

	var value any
	var closeRuntime func()
	if staged.runtime != nil {
		var err error
		value, closeRuntime, err = staged.runtime.Activate()
		if err != nil {
			staged.discard()
			return []syncv1.ControlMessage{nack(command.ReleaseID, "activate", fmt.Sprintf("runtime_activation: %v", err))}
		}
	}
	c.holder.StoreRuntime(next, value, closeRuntime)

	c.mu.Lock()
	c.activated[next.Revision] = next.Digest
	output := c.appliedMessagesLocked(command)
	c.mu.Unlock()
	return output
}

// GrantAdmission opens ingress only for the current session and applied plan.
func (s *Session) GrantAdmission(grant syncv1.AdmissionGranted) error {
	if s == nil || s.client == nil {
		return ErrStaleSession
	}
	c := s.client
	c.transition.Lock()
	defer c.transition.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.currentSession != s.id ||
		c.sessionGeneration == "" ||
		grant.SessionGeneration != c.sessionGeneration {
		return ErrStaleSession
	}
	if c.draining != nil {
		return ErrDraining
	}
	current, ok := c.holder.Load()
	if !ok ||
		!c.supportsPlanVersion(current.SchemaVersion) ||
		grant.AdmissionGeneration == "" ||
		grant.Revision != current.Revision ||
		grant.PlanDigest != current.Digest {
		return ErrPlanMismatch
	}
	c.admissionGeneration = grant.AdmissionGeneration
	c.admitted = true
	return nil
}

// Drain stops new request admission and reports instance drain separately from
// retired-plan reclamation.
func (s *Session) Drain(command syncv1.Drain) []syncv1.ControlMessage {
	if s == nil || s.client == nil {
		return []syncv1.ControlMessage{nack("", "drain", "stale_session")}
	}
	c := s.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if reason := c.validateCommandLocked(s.id, c.releaseGroup, command.SessionGeneration); reason != "" {
		return []syncv1.ControlMessage{nack("", "drain", reason)}
	}
	if command.InstanceID != c.instanceID ||
		command.WithdrawalID == "" ||
		command.AdmissionGeneration == "" ||
		command.AdmissionGeneration != c.admissionGeneration {
		return []syncv1.ControlMessage{nack("", "drain", "drain_identity_mismatch")}
	}
	if c.draining != nil && c.draining.withdrawalID != command.WithdrawalID {
		return []syncv1.ControlMessage{nack("", "drain", "withdrawal_mismatch")}
	}
	c.admitted = false
	c.draining = &instanceDrain{withdrawalID: command.WithdrawalID}
	output := []syncv1.ControlMessage{{Draining: &syncv1.Draining{
		WithdrawalID:      command.WithdrawalID,
		SessionGeneration: c.sessionGeneration,
	}}}
	if c.holder.ActivePins() == 0 && c.demoRequests == 0 {
		output = append(output, syncv1.ControlMessage{InstanceDrained: &syncv1.InstanceDrained{
			WithdrawalID:      command.WithdrawalID,
			SessionGeneration: c.sessionGeneration,
		}})
	}
	return output
}

// IsAdmitted reports whether the instance may accept a new logical request.
func (c *Client) IsAdmitted() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.admitted || c.draining != nil || c.closed {
		return false
	}
	if c.admissionCheck == nil {
		return true
	}
	p, ok := c.holder.Load()
	return ok && c.authorizedLocked(p.Revision, p.Digest)
}

func (c *Client) authorizedLocked(revision, digest string) bool {
	return c.admissionCheck == nil || c.admissionCheck(syncv1.AdmissionGranted{
		SessionGeneration: c.sessionGeneration, AdmissionGeneration: c.admissionGeneration,
		Revision: revision, PlanDigest: digest,
	})
}

// NeedsAdmission distinguishes an unadmitted instance from a withdrawn one.
func (c *Client) NeedsAdmission() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && !c.admitted && c.draining == nil
}

// RequestAdmissionIfNeeded retries ingress admission for a local plan after a
// transient refusal. It does not change ingress state or replace an Apply.
func (s *Session) RequestAdmissionIfNeeded() *syncv1.RequestAdmission {
	if s == nil || s.client == nil {
		return nil
	}
	c := s.client
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.admitted || c.draining != nil || c.currentSession != s.id ||
		c.sessionGeneration == "" || !c.revocationsReadyLocked() {
		return nil
	}
	current, ok := c.holder.Load()
	if !ok || !c.supportsPlanVersion(current.SchemaVersion) {
		return nil
	}
	return &syncv1.RequestAdmission{
		ReleaseGroup:      current.ReleaseGroup,
		Revision:          current.Revision,
		PlanDigest:        current.Digest,
		SessionGeneration: c.sessionGeneration,
	}
}

// CurrentPlan returns an isolated copy of the applied plan.
func (c *Client) CurrentPlan() (planv1.Plan, bool) {
	if c == nil {
		return planv1.Plan{}, false
	}
	return c.holder.Load()
}

// PinForRequest verifies ingress authorization and pins the current plan.
func (c *Client) PinForRequest() (*plan.PinnedPlan, error) {
	pinned, _, err := c.PinHTTP(false)
	return pinned, err
}

// PinHTTP combines the admission check and request accounting. A demo may
// accept requests only before the first configured plan is applied.
func (c *Client) PinHTTP(allowDemo bool) (*plan.PinnedPlan, func(), error) {
	if c == nil {
		return nil, nil, ErrNotAdmitted
	}
	c.mu.Lock()
	var rejected *plan.PinnedPlan
	defer func() {
		c.mu.Unlock()
		// Release can invoke idle hooks which acquire c.mu.
		if rejected != nil {
			rejected.Release()
		}
	}()
	if c.closed || c.draining != nil {
		return nil, nil, ErrNotAdmitted
	}
	if !c.admitted {
		if _, applied := c.holder.Load(); c.admissionCheck == nil && allowDemo && !applied {
			c.demoRequests++
			var once sync.Once
			return nil, func() { once.Do(c.releaseDemo) }, nil
		}
		return nil, nil, ErrNotAdmitted
	}
	pinned, ok := c.holder.PinForRequest()
	if !ok {
		return nil, nil, ErrNoCurrentPlan
	}
	id := pinned.Identity()
	if !c.authorizedLocked(id.Revision, id.Digest) {
		rejected = pinned
		return nil, nil, ErrNotAdmitted
	}
	pinned.InstanceID, pinned.SessionGeneration = c.instanceID, c.sessionGeneration
	return pinned, pinned.Release, nil
}

// Close stops admission and releases owned dependencies after existing pins.
func (c *Client) Close() {
	c.transition.Lock()
	defer c.transition.Unlock()
	c.mu.Lock()
	c.closed = true
	c.admitted = false
	c.pendingRevocation = nil
	staged := c.staged
	c.staged = nil
	c.mu.Unlock()
	staged.discard()
	c.holder.Clear()
}

func (c *Client) releaseDemo() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.demoRequests--
	c.recordIdleLocked()
}

// DrainReports returns asynchronous Drained and InstanceDrained reports ready
// for the current established session.
func (c *Client) DrainReports() []syncv1.ControlMessage {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionGeneration == "" {
		return nil
	}
	output := make([]syncv1.ControlMessage, 0,
		len(c.pendingDrained)+len(c.pendingInstances))
	for _, identity := range c.pendingDrained {
		output = append(output, syncv1.ControlMessage{Drained: &syncv1.Drained{
			ReleaseGroup:      identity.ReleaseGroup,
			Revision:          identity.Revision,
			PlanDigest:        identity.Digest,
			SessionGeneration: c.sessionGeneration,
		}})
	}
	for _, withdrawalID := range c.pendingInstances {
		output = append(output, syncv1.ControlMessage{InstanceDrained: &syncv1.InstanceDrained{
			WithdrawalID:      withdrawalID,
			SessionGeneration: c.sessionGeneration,
		}})
	}
	c.pendingDrained = nil
	c.pendingInstances = nil
	return output
}

// RetryRetiredReports preserves plan reclamation reports after a failed exchange.
// Instance drain is driven separately by replay of the durable Drain command.
func (c *Client) RetryRetiredReports(messages []syncv1.ControlMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, message := range messages {
		if report := message.Drained; report != nil {
			c.pendingDrained = append(c.pendingDrained, plan.Identity{
				ReleaseGroup: report.ReleaseGroup, Revision: report.Revision, Digest: report.PlanDigest,
			})
		}
	}
}

func (c *Client) validatePlan(
	command syncv1.Prepare,
	candidate planv1.Plan,
) (validated planv1.Plan, reason string) {
	candidate = plan.Clone(candidate)
	if candidate.ReleaseGroup == "" ||
		candidate.ReleaseGroup != command.ReleaseGroup ||
		candidate.Revision == "" ||
		candidate.Revision != command.CandidateRevision {
		return planv1.Plan{}, "plan_identity_mismatch"
	}
	if candidate.Digest == "" || candidate.Digest != command.PlanDigest {
		return planv1.Plan{}, "plan_digest_mismatch"
	}
	computed, err := candidate.ComputeDigest()
	if err != nil || computed != candidate.Digest {
		return planv1.Plan{}, "plan_digest_mismatch"
	}
	for _, requirement := range candidate.RequiredCapabilities {
		if requirement.Name == "" || !supportsCapability(c.capabilities, requirement) {
			return planv1.Plan{}, "required_capability_missing"
		}
	}
	return candidate, ""
}

func (c *Client) supportsPlanVersion(version string) bool {
	return version != "" && contains(c.planVersions, version)
}

func (c *Client) validateCommandLocked(sessionID uint64, group, generation string) string {
	if c.closed || c.currentSession != sessionID ||
		c.sessionGeneration == "" ||
		generation != c.sessionGeneration {
		return "stale_session"
	}
	if group == "" || group != c.releaseGroup {
		return "release_group_mismatch"
	}
	return ""
}

func (c *Client) appliedMessagesLocked(command syncv1.Activate) []syncv1.ControlMessage {
	output := []syncv1.ControlMessage{{Applied: &syncv1.Applied{
		ReleaseID:         command.ReleaseID,
		ReleaseGroup:      command.ReleaseGroup,
		Revision:          command.Revision,
		PlanDigest:        command.PlanDigest,
		SessionGeneration: c.sessionGeneration,
	}}}
	if !c.admitted && c.draining == nil {
		output = append(output, syncv1.ControlMessage{RequestAdmission: &syncv1.RequestAdmission{
			ReleaseID:         command.ReleaseID,
			ReleaseGroup:      command.ReleaseGroup,
			Revision:          command.Revision,
			PlanDigest:        command.PlanDigest,
			SessionGeneration: c.sessionGeneration,
		}})
	}
	return output
}

func (c *Client) planReclaimed(identity plan.Identity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pendingDrained = append(c.pendingDrained, identity)
}

func (c *Client) pinsIdle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recordIdleLocked()
}

func (c *Client) recordIdleLocked() {
	if c.draining == nil || c.holder.ActivePins() != 0 || c.demoRequests != 0 {
		return
	}
	if !slices.Contains(c.pendingInstances, c.draining.withdrawalID) {
		c.pendingInstances = append(c.pendingInstances, c.draining.withdrawalID)
	}
}

func preparedFrom(command syncv1.Prepare) syncv1.Prepared {
	return syncv1.Prepared{
		ReleaseID:           command.ReleaseID,
		CandidateRevision:   command.CandidateRevision,
		PlanDigest:          command.PlanDigest,
		AdmissionGeneration: command.AdmissionGeneration,
		SessionGeneration:   command.SessionGeneration,
	}
}

func samePrepare(left, right syncv1.Prepare) bool {
	return left.ReleaseID == right.ReleaseID &&
		left.ReleaseGroup == right.ReleaseGroup &&
		left.CandidateRevision == right.CandidateRevision &&
		left.PlanDigest == right.PlanDigest &&
		left.AdmissionGeneration == right.AdmissionGeneration &&
		left.SessionGeneration == right.SessionGeneration
}

func nack(releaseID, stage, reason string) syncv1.ControlMessage {
	return syncv1.ControlMessage{Nack: &syncv1.Nack{
		ReleaseID: releaseID,
		Stage:     stage,
		Reason:    reason,
	}}
}

func supportsCapability(available []string, requirement planv1.CapabilityRequirement) bool {
	return slices.ContainsFunc(available, func(token string) bool {
		return capabilities.MatchToken(token, requirement)
	})
}

func contains(values []string, target string) bool {
	return slices.Contains(values, target)
}

// MatchesAdmission checks the active plan and its local admission under one lock.
func (c *Client) MatchesAdmission(instance, group string, grant syncv1.AdmissionGranted) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.draining != nil || !c.admitted || c.instanceID != instance || c.releaseGroup != group || c.sessionGeneration != grant.SessionGeneration || c.admissionGeneration != grant.AdmissionGeneration {
		return false
	}
	p, ok := c.holder.Load()
	return ok && p.ReleaseGroup == group && p.Revision == grant.Revision && p.Digest == grant.PlanDigest
}
