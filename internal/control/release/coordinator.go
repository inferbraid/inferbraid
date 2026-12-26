// Package release coordinates durable per-group publish, activation, and admission.
package release

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/ownership"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Status is the durable state of a release.
type Status string

const (
	StatusAccepted   Status = "Accepted"
	StatusValidated  Status = "Validated"
	StatusWarming    Status = "Warming"
	StatusCommitted  Status = "Committed"
	StatusConverged  Status = "Converged"
	StatusFailed     Status = "Failed"
	StatusSuperseded Status = "Superseded"
)

// MemberState is the coordinator's durable view of a data-plane member.
type MemberState string

const (
	MemberPending  MemberState = "Pending"
	MemberReady    MemberState = "Ready"
	MemberUnknown  MemberState = "Unknown"
	MemberDraining MemberState = "Draining"
)

// MemberRecord is the durable registry entry for one runtime instance.
type MemberRecord struct {
	InstanceID        string `json:"instanceId"`
	SessionGeneration string `json:"sessionGeneration"`
	AppliedRevision   string `json:"appliedRevision"`
	AppliedPlanDigest string `json:"appliedPlanDigest"`
	// AwaitingApply marks a session without the last confirmed local plan.
	// Keep the last applied revision for old traffic and retention accounting.
	AwaitingApply       bool        `json:"awaitingApply,omitempty"`
	AdmissionGeneration string      `json:"admissionGeneration"`
	AdmissionRevision   string      `json:"admissionRevision"`
	State               MemberState `json:"state"`
	SelectedSyncVersion string      `json:"selectedSyncVersion"`
	PlanVersions        []string    `json:"planVersions,omitempty"`
	// Capabilities belong only to SessionGeneration. Absence and an empty
	// advertisement both mean no proof of any runtime capability.
	Capabilities []string `json:"capabilities,omitempty"`
}

// ReleaseRequest contains immutable candidate identity and warm constraints.
type ReleaseRequest struct { //nolint:revive // Preserve the established exported API name.
	ReleaseID string
	RequestID string
	// InputFingerprint binds the normalized Admin submission to this release.
	// Retrying the same key and content must reuse the original record.
	InputFingerprint         string
	IntentDigest             string
	AuthorizationFingerprint string
	BaseRevision             string
	CandidateRevision        string
	PlanDigest               string
	Plan                     []byte
	WarmDeadline             time.Time
	RevocationWatermark      uint64
	WriterGeneration         uint64
	// Authorize runs under the group lock, before replay and acceptance.
	Authorize func(context.Context, store.Txn) error
	// FenceBindings runs only for a new candidate, inside the acceptance transaction.
	FenceBindings func(context.Context, store.Txn) error
}

// StatusEvent preserves the state transition history for Admin status.
type StatusEvent struct {
	Status Status    `json:"status"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
}

// GateMember binds a warm acknowledgement to current admission and session generations.
type GateMember struct {
	InstanceID          string `json:"instanceId"`
	SessionGeneration   string `json:"sessionGeneration"`
	AdmissionGeneration string `json:"admissionGeneration"`
}

// ReleaseRecord is the durable authoritative release record.
type ReleaseRecord struct { //nolint:revive // Preserve the established exported API name.
	ReleaseID                string                     `json:"releaseId"`
	WriterGeneration         uint64                     `json:"writerGeneration,omitempty"`
	RequestID                string                     `json:"requestId,omitempty"`
	InputFingerprint         string                     `json:"inputFingerprint,omitempty"`
	IntentDigest             string                     `json:"intentDigest,omitempty"`
	AuthorizationFingerprint string                     `json:"authorizationFingerprint,omitempty"`
	ReleaseGroup             string                     `json:"releaseGroup"`
	BaseRevision             string                     `json:"baseRevision"`
	CandidateRevision        string                     `json:"candidateRevision"`
	PlanDigest               string                     `json:"planDigest"`
	Plan                     []byte                     `json:"plan,omitempty"`
	WarmDeadline             time.Time                  `json:"warmDeadline"`
	RevocationWatermark      uint64                     `json:"revocationWatermark"`
	Status                   Status                     `json:"status"`
	FailureReason            string                     `json:"failureReason,omitempty"`
	Gate                     map[string]GateMember      `json:"gate"`
	PreparedACKs             map[string]syncv1.Prepared `json:"preparedAcks"`
	History                  []StatusEvent              `json:"history"`
	CommittedAt              *time.Time                 `json:"committedAt,omitempty"`

	// Derived from the immutable Plan bytes; never separately persisted.
	compatibility planCompatibility
}

// CommitRecord is an immutable audit record for a desired-pointer advance.
type CommitRecord struct {
	ReleaseID           string    `json:"releaseId"`
	BaseRevision        string    `json:"baseRevision"`
	DesiredRevision     string    `json:"desiredRevision"`
	PlanDigest          string    `json:"planDigest"`
	CommittedAt         time.Time `json:"committedAt"`
	RevocationWatermark uint64    `json:"revocationWatermark"`
}

// WarmingState is the compatibility view of the current in-flight candidate.
type WarmingState struct {
	Prepare      syncv1.Prepare             `json:"prepare"`
	GateMembers  []string                   `json:"gateMembers"`
	PreparedACKs map[string]syncv1.Prepared `json:"preparedAcks"`
	Committed    bool                       `json:"committed"`
}

// Snapshot is the current durable release-group view.
type Snapshot struct {
	ReleaseGroup        string                   `json:"releaseGroup"`
	CommittedRevision   string                   `json:"committedRevision"`
	CommittedPlanDigest string                   `json:"committedPlanDigest"`
	RevocationWatermark uint64                   `json:"revocationWatermark"`
	Members             map[string]MemberRecord  `json:"members"`
	Releases            map[string]ReleaseRecord `json:"releases"`
	CommitRecords       []CommitRecord           `json:"commitRecords"`
	PlanReferences      map[string][]string      `json:"planReferences"`
	Warming             *WarmingState            `json:"warming,omitempty"`
	Error               string                   `json:"error,omitempty"`
}

type groupState struct {
	ReleaseGroup        string                     `json:"releaseGroup"`
	StateRevision       uint64                     `json:"stateRevision"`
	NextSessionGen      uint64                     `json:"nextSessionGeneration"`
	NextAdmissionGen    uint64                     `json:"nextAdmissionGeneration"`
	DesiredRevision     string                     `json:"desiredRevision"`
	DesiredPlanDigest   string                     `json:"desiredPlanDigest"`
	DesiredReleaseID    string                     `json:"desiredReleaseId"`
	RevocationWatermark uint64                     `json:"revocationWatermark"`
	WarmingReleaseID    string                     `json:"warmingReleaseId"`
	Members             map[string]*MemberRecord   `json:"members"`
	Releases            map[string]*ReleaseRecord  `json:"releases"`
	CommitRecords       []CommitRecord             `json:"commitRecords"`
	PlanReferences      map[string]map[string]bool `json:"planReferences"`
}

// DispatchFunc receives commands only after their authoritative transaction commits.
type DispatchFunc func(instanceID string, messages []syncv1.ControlMessage)

// Coordinator owns one release group's authoritative state.
type Coordinator struct {
	ReleaseGroup          string
	Store                 store.Store
	SupportedSyncVersions []string
	supportedPlanVersions []string

	mu         sync.Mutex
	state      *groupState
	loadErr    error
	dispatcher DispatchFunc
}

// OpenCoordinator restores a release group from the authoritative Store.
func OpenCoordinator(ctx context.Context, group string, st store.Store, supportedSync []string) (*Coordinator, error) {
	if group == "" {
		return nil, fmt.Errorf("release: empty release group")
	}
	if supportedSync == nil {
		supportedSync = []string{"sync/v1"}
	}
	c := &Coordinator{
		ReleaseGroup:          group,
		Store:                 st,
		SupportedSyncVersions: append([]string(nil), supportedSync...),
		supportedPlanVersions: []string{planv1.SchemaVersion},
		state:                 newGroupState(group),
	}
	if st == nil {
		return c, nil
	}
	obj, err := st.Snapshot(ctx, groupStateKey(group))
	if errors.Is(err, store.ErrNotFound) {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("release: restore group %q: %w", group, err)
	}
	state, err := decodeGroupState(group, obj.Payload)
	if err != nil {
		return nil, err
	}
	c.state = state
	return c, nil
}

// NewCoordinator preserves the foundation constructor. Callers that need to
// surface restoration errors should use OpenCoordinator.
func NewCoordinator(group string, st store.Store, supportedSync []string) *Coordinator {
	c, err := OpenCoordinator(context.Background(), group, st, supportedSync)
	if err == nil {
		return c
	}
	if supportedSync == nil {
		supportedSync = []string{"sync/v1"}
	}
	return &Coordinator{
		ReleaseGroup:          group,
		Store:                 st,
		SupportedSyncVersions: append([]string(nil), supportedSync...),
		supportedPlanVersions: []string{planv1.SchemaVersion},
		state:                 newGroupState(group),
		loadErr:               err,
	}
}

// SetDispatcher installs the in-process command dispatcher.
func (c *Coordinator) SetDispatcher(dispatch DispatchFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dispatcher = dispatch
}

// Snapshot returns a deep copy of the current authoritative view.
func (c *Coordinator) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := Snapshot{
		ReleaseGroup:        c.ReleaseGroup,
		CommittedRevision:   c.state.DesiredRevision,
		CommittedPlanDigest: c.state.DesiredPlanDigest,
		RevocationWatermark: c.state.RevocationWatermark,
		Members:             make(map[string]MemberRecord, len(c.state.Members)),
		Releases:            make(map[string]ReleaseRecord, len(c.state.Releases)),
		CommitRecords:       append([]CommitRecord(nil), c.state.CommitRecords...),
		PlanReferences:      make(map[string][]string, len(c.state.PlanReferences)),
	}
	if c.loadErr != nil {
		out.Error = c.loadErr.Error()
	}
	for id, member := range c.state.Members {
		cloned := *member
		cloned.PlanVersions = slices.Clone(member.PlanVersions)
		cloned.Capabilities = slices.Clone(member.Capabilities)
		out.Members[id] = cloned
	}
	for id, record := range c.state.Releases {
		out.Releases[id] = cloneReleaseRecord(record)
	}
	for revision, refs := range c.state.PlanReferences {
		for ref := range refs {
			out.PlanReferences[revision] = append(out.PlanReferences[revision], ref)
		}
		sort.Strings(out.PlanReferences[revision])
	}
	out.Warming = warmingView(c.state)
	return out
}

// BeginRelease durably records an immutable candidate, its original deadline,
// gate, and plan before any Prepare is dispatched.
func (c *Coordinator) BeginRelease(ctx context.Context, req ReleaseRequest) (ReleaseRecord, error) {
	req.WarmDeadline = req.WarmDeadline.UTC().Round(0)
	if err := validateReleaseRequest(c.ReleaseGroup, req); err != nil {
		return ReleaseRecord{}, err
	}
	compatibility, planErr := readPlanCompatibility(req.Plan)
	var checkedWatermark *uint64
	var checkErr error
	if planErr == nil && c.supportsPlanVersion(compatibility.Version) {
		checkedWatermark, checkErr = c.checkCandidateRevocations(ctx, req.Plan)
	}
	var result ReleaseRecord
	var dispatchIDs []string
	err := c.mutate(ctx, func(state *groupState, tx store.Txn) error {
		if err := ownership.Check(ctx, tx, c.ReleaseGroup, req.WriterGeneration); err != nil {
			return err
		}
		if req.WriterGeneration != 0 && req.Authorize == nil {
			return store.ErrConflict
		}
		if req.Authorize != nil {
			if err := req.Authorize(ctx, tx); err != nil {
				return err
			}
		}
		if existing := state.Releases[req.ReleaseID]; existing != nil {
			if existing.WriterGeneration != req.WriterGeneration || !sameReleaseContent(existing, req) {
				return store.ErrConflict
			}
			result = cloneReleaseRecord(existing)
			return nil
		}
		if planErr != nil {
			return planErr
		}
		if !c.supportsPlanVersion(compatibility.Version) {
			return fmt.Errorf("release: control plane does not support plan schema %q", compatibility.Version)
		}
		if checkErr != nil {
			return checkErr
		}
		if checkedWatermark != nil && *checkedWatermark != state.RevocationWatermark {
			return fmt.Errorf("release: revocation changed during submission: %w", store.ErrConflict)
		}
		if req.RevocationWatermark == 0 {
			req.RevocationWatermark = state.RevocationWatermark
		}
		if state.WarmingReleaseID != "" {
			return fmt.Errorf("release: warming already in progress")
		}
		for _, member := range state.Members {
			if member.State == MemberUnknown {
				return fmt.Errorf("release: member %q is Unknown", member.InstanceID)
			}
		}
		if req.BaseRevision != state.DesiredRevision {
			return store.ErrConflict
		}
		now := time.Now().UTC()
		record := &ReleaseRecord{
			ReleaseID:                req.ReleaseID,
			WriterGeneration:         req.WriterGeneration,
			RequestID:                req.RequestID,
			InputFingerprint:         req.InputFingerprint,
			IntentDigest:             req.IntentDigest,
			AuthorizationFingerprint: req.AuthorizationFingerprint,
			ReleaseGroup:             c.ReleaseGroup,
			BaseRevision:             req.BaseRevision,
			CandidateRevision:        req.CandidateRevision,
			PlanDigest:               req.PlanDigest,
			Plan:                     append([]byte(nil), req.Plan...),
			compatibility:            compatibility,
			WarmDeadline:             req.WarmDeadline,
			RevocationWatermark:      req.RevocationWatermark,
			Status:                   StatusWarming,
			Gate:                     make(map[string]GateMember),
			PreparedACKs:             make(map[string]syncv1.Prepared),
			History: []StatusEvent{
				{Status: StatusAccepted, At: now},
				{Status: StatusValidated, At: now},
				{Status: StatusWarming, At: now},
			},
		}
		dispatchIDs = currentMemberIDs(state)
		for _, id := range dispatchIDs {
			member := state.Members[id]
			if member.State != MemberReady || member.AdmissionGeneration == "" {
				continue
			}
			switch reason, requirement := c.planIncompatibility(member, record); reason {
			case unsupportedPlanVersion:
				return fmt.Errorf("release: admitted member %q does not support plan schema %q", id, compatibility.Version)
			case unsupportedPlanCapability:
				return fmt.Errorf("release: admitted member %q lacks required plan capability %q (version %q)",
					id, requirement.Name, requirement.Version)
			}
			record.Gate[id] = GateMember{
				InstanceID:          id,
				SessionGeneration:   member.SessionGeneration,
				AdmissionGeneration: member.AdmissionGeneration,
			}
		}
		if req.FenceBindings != nil {
			if err := req.FenceBindings(ctx, tx); err != nil {
				return err
			}
		}
		if err := putImmutablePlan(ctx, tx, c.ReleaseGroup, req); err != nil {
			return err
		}
		state.Releases[req.ReleaseID] = record
		state.WarmingReleaseID = req.ReleaseID
		if len(record.Gate) == 0 {
			if err := c.commitLocked(state, record, now); err != nil {
				return err
			}
		}
		result = cloneReleaseRecord(record)
		return nil
	})
	if err != nil {
		return ReleaseRecord{}, err
	}
	c.dispatch(dispatchIDs)
	return result, nil
}

func (c *Coordinator) checkCandidateRevocations(ctx context.Context, data []byte) (*uint64, error) {
	if c.Store == nil || len(data) == 0 {
		return nil, nil
	}
	var plan planv1.Plan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, fmt.Errorf("release: decode candidate plan: %w", err)
	}
	// The revocation writer locks its facts before the group state. Read the
	// facts outside mutate so submission does not take those locks in reverse.
	return revocations.NewAuthority(c.Store).CheckPlan(ctx, c.ReleaseGroup, plan)
}

// HandleHello registers a new current control session. It never grants admission.
func (c *Coordinator) HandleHello(ctx context.Context, h syncv1.Hello) (syncv1.HelloAck, *syncv1.Nack, error) {
	return c.handleHello(ctx, h, false)
}

// HandleSplitHello retains withdrawal and release gates but requires a new
// admission for every split session, even when restoring the same plan.
func (c *Coordinator) HandleSplitHello(ctx context.Context, h syncv1.Hello) (syncv1.HelloAck, *syncv1.Nack, error) {
	return c.handleHello(ctx, h, true)
}

func (c *Coordinator) handleHello(ctx context.Context, h syncv1.Hello, split bool) (syncv1.HelloAck, *syncv1.Nack, error) {
	if h.InstanceID == "" {
		return syncv1.HelloAck{}, &syncv1.Nack{Stage: "hello", Reason: "missing_instance_id"}, nil
	}
	selected := negotiateSyncVersion(c.SupportedSyncVersions, h.SyncVersions)
	if selected == "" {
		return syncv1.HelloAck{}, &syncv1.Nack{Stage: "hello", Reason: "no_common_sync_version"}, nil
	}
	planVersions := normalizePlanVersions(h.PlanVersions)
	if !slices.ContainsFunc(planVersions, c.supportsPlanVersion) {
		return syncv1.HelloAck{}, &syncv1.Nack{Stage: "hello", Reason: "no_common_plan_version"}, nil
	}
	advertised := capabilities.NormalizeHello(h.Capabilities)
	var ack syncv1.HelloAck
	err := c.mutateGroup(ctx, true, func(state *groupState, _ store.Txn) error {
		state.NextSessionGen++
		session := strconv.FormatUint(state.NextSessionGen, 10)
		member := state.Members[h.InstanceID]
		if member == nil {
			member = &MemberRecord{InstanceID: h.InstanceID, State: MemberPending}
			state.Members[h.InstanceID] = member
		}
		member.SessionGeneration = session
		if split {
			member.AdmissionRevision = ""
		}
		member.SelectedSyncVersion = selected
		member.PlanVersions = planVersions
		member.Capabilities = advertised
		member.AwaitingApply = h.AppliedRevision == "" ||
			h.AppliedRevision != member.AppliedRevision || member.AppliedPlanDigest == ""
		if state.DesiredRevision != "" && !c.canUsePlan(member, state.Releases[state.DesiredReleaseID]) {
			member.AwaitingApply = true
		}
		if member.State == MemberUnknown &&
			member.AdmissionGeneration != "" &&
			!member.AwaitingApply && member.AppliedRevision == state.DesiredRevision &&
			member.AppliedPlanDigest == state.DesiredPlanDigest {
			member.State = MemberReady
		}
		if warming := state.Releases[state.WarmingReleaseID]; warming != nil {
			delete(warming.PreparedACKs, h.InstanceID)
			if gate, ok := warming.Gate[h.InstanceID]; ok {
				if reason, _ := c.planIncompatibility(member, warming); reason != "" {
					// A replacement is not isolation. Keep the existing
					// admission and fail the release, not the member.
					failReleaseLocked(state, warming, reason, time.Now().UTC())
				} else {
					gate.SessionGeneration = session
					gate.AdmissionGeneration = member.AdmissionGeneration
					warming.Gate[h.InstanceID] = gate
				}
			}
		}
		ack = syncv1.HelloAck{
			ReleaseGroup:        c.ReleaseGroup,
			SelectedSyncVersion: selected,
			SessionGeneration:   session,
		}
		return nil
	})
	if err != nil {
		return syncv1.HelloAck{}, nil, err
	}
	return ack, nil, nil
}

// CommandsForMember returns the candidate and committed commands applicable
// to the member's current session.
func (c *Coordinator) CommandsForMember(instanceID string) []syncv1.ControlMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.commandsForMemberLocked(c.state.Members[instanceID])
}

// CommandsForSession binds delivery to the same current generation that
// advertised support for the plan's schema and capabilities.
func (c *Coordinator) CommandsForSession(instanceID, generation string) []syncv1.ControlMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	member := c.state.Members[instanceID]
	if member == nil || generation == "" || member.SessionGeneration != generation {
		return nil
	}
	return c.commandsForMemberLocked(member)
}

func (c *Coordinator) commandsForMemberLocked(member *MemberRecord) []syncv1.ControlMessage {
	if member == nil || member.State == MemberDraining {
		return nil
	}
	var messages []syncv1.ControlMessage
	if warming := c.state.Releases[c.state.WarmingReleaseID]; c.canUsePlan(member, warming) {
		gate, required := warming.Gate[member.InstanceID]
		if !required || (gate.SessionGeneration == member.SessionGeneration && gate.AdmissionGeneration == member.AdmissionGeneration) {
			messages = append(messages, syncv1.ControlMessage{Prepare: &syncv1.Prepare{
				ReleaseID:           warming.ReleaseID,
				ReleaseGroup:        c.ReleaseGroup,
				CandidateRevision:   warming.CandidateRevision,
				PlanDigest:          warming.PlanDigest,
				AdmissionGeneration: member.AdmissionGeneration,
				SessionGeneration:   member.SessionGeneration,
			}})
		}
	}
	if c.state.DesiredRevision != "" && c.canUsePlan(member, c.state.Releases[c.state.DesiredReleaseID]) &&
		(member.AwaitingApply || member.AppliedRevision != c.state.DesiredRevision ||
			member.AppliedPlanDigest != c.state.DesiredPlanDigest) {
		messages = append(messages, syncv1.ControlMessage{Activate: &syncv1.Activate{
			ReleaseID:         c.state.DesiredReleaseID,
			ReleaseGroup:      c.ReleaseGroup,
			Revision:          c.state.DesiredRevision,
			PlanDigest:        c.state.DesiredPlanDigest,
			SessionGeneration: member.SessionGeneration,
		}})
	}
	return messages
}

// HandlePrepared records an acknowledgement and atomically commits once the
// complete current-generation gate has acknowledged.
func (c *Coordinator) HandlePrepared(ctx context.Context, instanceID string, prepared syncv1.Prepared) (*syncv1.Nack, error) {
	var nack *syncv1.Nack
	var committed bool
	var dispatchIDs []string
	err := c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		member := state.Members[instanceID]
		if member == nil {
			nack = prepareNack(prepared.ReleaseID, "unknown_member")
			return nil
		}
		if prepared.SessionGeneration != member.SessionGeneration {
			nack = prepareNack(prepared.ReleaseID, "stale_session")
			return nil
		}
		record := state.Releases[state.WarmingReleaseID]
		if record == nil || record.Status != StatusWarming {
			nack = prepareNack(prepared.ReleaseID, "no_active_warming")
			return nil
		}
		if prepared.ReleaseID != record.ReleaseID {
			nack = prepareNack(prepared.ReleaseID, "release_id_mismatch")
			return nil
		}
		if prepared.CandidateRevision != record.CandidateRevision {
			nack = prepareNack(prepared.ReleaseID, "revision_mismatch")
			return nil
		}
		if prepared.PlanDigest != record.PlanDigest {
			nack = prepareNack(prepared.ReleaseID, "plan_digest_mismatch")
			return nil
		}
		if reason, _ := c.planIncompatibility(member, record); reason != "" {
			nack = prepareNack(prepared.ReleaseID, reason)
			return nil
		}
		gate, ok := record.Gate[instanceID]
		if !ok {
			if prepared.AdmissionGeneration != member.AdmissionGeneration {
				nack = prepareNack(prepared.ReleaseID, "stale_admission")
				return nil
			}
			record.PreparedACKs[instanceID] = prepared
			return nil
		}
		if gate.SessionGeneration != member.SessionGeneration {
			nack = prepareNack(prepared.ReleaseID, "stale_session")
			return nil
		}
		if prepared.AdmissionGeneration != gate.AdmissionGeneration ||
			member.AdmissionGeneration != gate.AdmissionGeneration {
			nack = prepareNack(prepared.ReleaseID, "stale_admission")
			return nil
		}
		now := time.Now().UTC()
		if now.After(record.WarmDeadline) {
			failReleaseLocked(state, record, "warm_deadline_exceeded", now)
			nack = prepareNack(prepared.ReleaseID, "warm_deadline_exceeded")
			return nil
		}
		if record.RevocationWatermark != state.RevocationWatermark {
			failReleaseLocked(state, record, "revocation_changed", now)
			nack = prepareNack(prepared.ReleaseID, "revocation_changed")
			return nil
		}
		record.PreparedACKs[instanceID] = prepared
		if !allGatePreparedLocked(state, record) {
			return nil
		}
		if err := c.commitLocked(state, record, now); err != nil {
			nack = &syncv1.Nack{ReleaseID: prepared.ReleaseID, Stage: "commit", Reason: commitReason(err)}
			return nil
		}
		committed = true
		dispatchIDs = currentMemberIDs(state)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if committed {
		c.dispatch(dispatchIDs)
	}
	return nack, nil
}

// HandleNack fails the current candidate without changing the desired pointer.
func (c *Coordinator) HandleNack(ctx context.Context, instanceID string, nack syncv1.Nack) error {
	c.mu.Lock()
	session := ""
	if member := c.state.Members[instanceID]; member != nil {
		session = member.SessionGeneration
	}
	c.mu.Unlock()
	return c.HandleNackForSession(ctx, instanceID, session, nack)
}

// HandleNackForSession rejects stale-session NACKs and fails a current warm candidate.
func (c *Coordinator) HandleNackForSession(ctx context.Context, instanceID, session string, nack syncv1.Nack) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		member := state.Members[instanceID]
		if member == nil || member.SessionGeneration != session {
			return nil
		}
		record := state.Releases[state.WarmingReleaseID]
		if record == nil || record.Status != StatusWarming || record.ReleaseID != nack.ReleaseID {
			return nil
		}
		if _, ok := record.Gate[instanceID]; !ok {
			return nil
		}
		reason := nack.Reason
		if reason == "" {
			reason = "warm_nack"
		}
		failReleaseLocked(state, record, reason, time.Now().UTC())
		return nil
	})
}

// ExpireWarming fails an expired candidate and marks unacknowledged gate
// members Unknown. The original deadline is never extended.
func (c *Coordinator) ExpireWarming(ctx context.Context, now time.Time) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		record := state.Releases[state.WarmingReleaseID]
		if record == nil || !now.After(record.WarmDeadline) {
			return nil
		}
		for id := range record.Gate {
			if _, acknowledged := record.PreparedACKs[id]; acknowledged {
				continue
			}
			if member := state.Members[id]; member != nil {
				member.State = MemberUnknown
			}
		}
		failReleaseLocked(state, record, "warm_deadline_exceeded", now.UTC())
		return nil
	})
}

// ExpireWarmingAll advances every overdue warming candidate, including one
// restored from the Store after a coordinator takeover. It never changes the
// desired revision and accepts a late acknowledgement only through the
// current warming gate.
func (c *Coordinator) ExpireWarmingAll(ctx context.Context, now time.Time) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		ids := make([]string, 0, len(state.Releases))
		for id := range state.Releases {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			record := state.Releases[id]
			if record == nil || record.Status != StatusWarming || !now.After(record.WarmDeadline) {
				continue
			}
			for memberID := range record.Gate {
				if _, acknowledged := record.PreparedACKs[memberID]; acknowledged {
					continue
				}
				if member := state.Members[memberID]; member != nil {
					member.State = MemberUnknown
				}
			}
			failReleaseLocked(state, record, "warm_deadline_exceeded", now.UTC())
		}
		return nil
	})
}

// RunExpiryLoop drives deadline advancement without depending on data-plane
// reports. The caller owns process lifecycle and should start one loop for
// every release group in merged and split control-plane modes.
func (c *Coordinator) RunExpiryLoop(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-ticker.C:
			if err := c.ExpireWarmingAll(ctx, now.UTC()); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
}

// AdvanceRevocationWatermark durably advances the independent revocation generation.
func (c *Coordinator) AdvanceRevocationWatermark(ctx context.Context, watermark uint64) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		if watermark < state.RevocationWatermark {
			return store.ErrConflict
		}
		state.RevocationWatermark = watermark
		return nil
	})
}

// HandleAppliedForSession records activation only for the current session.
func (c *Coordinator) HandleAppliedForSession(ctx context.Context, instanceID string, applied syncv1.Applied) (*syncv1.Nack, error) {
	var nack *syncv1.Nack
	err := c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		member := state.Members[instanceID]
		if member == nil {
			nack = &syncv1.Nack{Stage: "applied", Reason: "unknown_member"}
			return nil
		}
		if applied.SessionGeneration != member.SessionGeneration {
			nack = &syncv1.Nack{Stage: "applied", Reason: "stale_session"}
			return nil
		}
		if applied.Revision != state.DesiredRevision {
			nack = &syncv1.Nack{Stage: "applied", Reason: "revision_mismatch"}
			return nil
		}
		if applied.PlanDigest != state.DesiredPlanDigest {
			nack = &syncv1.Nack{Stage: "applied", Reason: "plan_digest_mismatch"}
			return nil
		}
		if reason, _ := c.planIncompatibility(member, state.Releases[state.DesiredReleaseID]); reason != "" {
			nack = &syncv1.Nack{Stage: "applied", Reason: reason}
			return nil
		}
		member.AppliedRevision = applied.Revision
		member.AppliedPlanDigest = applied.PlanDigest
		member.AwaitingApply = false
		if member.State == MemberReady && member.AdmissionGeneration != "" && member.AdmissionRevision != "" {
			member.AdmissionRevision = applied.Revision
		}
		updateConvergenceLocked(state, time.Now().UTC())
		return nil
	})
	return nack, err
}

// HandleRequestAdmissionForSession atomically serializes admission with warming.
func (c *Coordinator) HandleRequestAdmissionForSession(ctx context.Context, instanceID string, request syncv1.RequestAdmission) (*syncv1.AdmissionGranted, *syncv1.Nack, error) {
	return c.HandleGuardedAdmission(ctx, instanceID, request, nil)
}

// HandleGuardedAdmission additionally checks for confirmed withdrawal in the
// same transaction as the release gate and session checks.
func (c *Coordinator) HandleGuardedAdmission(
	ctx context.Context,
	instanceID string,
	request syncv1.RequestAdmission,
	withdrawalPending func(store.Txn, string) (bool, error),
) (*syncv1.AdmissionGranted, *syncv1.Nack, error) {
	var grant *syncv1.AdmissionGranted
	var nack *syncv1.Nack
	err := c.mutate(ctx, func(state *groupState, tx store.Txn) error {
		member := state.Members[instanceID]
		if member == nil {
			nack = &syncv1.Nack{Stage: "admission", Reason: "unknown_member"}
			return nil
		}
		if request.SessionGeneration != member.SessionGeneration {
			nack = &syncv1.Nack{Stage: "admission", Reason: "stale_session"}
			return nil
		}
		if member.State == MemberDraining {
			nack = &syncv1.Nack{Stage: "admission", Reason: "withdrawal_pending"}
			return nil
		}
		if withdrawalPending != nil {
			pending, err := withdrawalPending(tx, member.AdmissionGeneration)
			if err != nil {
				return err
			}
			if pending {
				nack = &syncv1.Nack{Stage: "admission", Reason: "withdrawal_pending"}
				return nil
			}
		}
		if state.WarmingReleaseID != "" {
			nack = &syncv1.Nack{Stage: "admission", Reason: "warming_in_progress"}
			return nil
		}
		if state.DesiredRevision == "" {
			nack = &syncv1.Nack{Stage: "admission", Reason: "no_committed_plan"}
			return nil
		}
		if request.Revision != state.DesiredRevision || request.PlanDigest != state.DesiredPlanDigest {
			nack = &syncv1.Nack{Stage: "admission", Reason: "plan_mismatch"}
			return nil
		}
		if reason, _ := c.planIncompatibility(member, state.Releases[state.DesiredReleaseID]); reason != "" {
			nack = &syncv1.Nack{Stage: "admission", Reason: reason}
			return nil
		}
		if member.AwaitingApply || member.AppliedRevision != request.Revision || member.AppliedPlanDigest != request.PlanDigest {
			nack = &syncv1.Nack{Stage: "admission", Reason: "apply_first"}
			return nil
		}
		if member.State == MemberReady && member.AdmissionGeneration != "" {
			member.AdmissionRevision = request.Revision
			grant = admissionGrant(member)
			return nil
		}
		state.NextAdmissionGen++
		member.AdmissionGeneration = strconv.FormatUint(state.NextAdmissionGen, 10)
		member.AdmissionRevision = request.Revision
		member.State = MemberReady
		grant = admissionGrant(member)
		return nil
	})
	return grant, nack, err
}

// HandleSessionLoss marks an abnormally lost admitted member Unknown and fails
// any candidate whose safety gate includes that session.
func (c *Coordinator) HandleSessionLoss(ctx context.Context, instanceID, session string) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		member := state.Members[instanceID]
		if member == nil || member.SessionGeneration != session {
			return nil
		}
		if member.State == MemberReady {
			member.State = MemberUnknown
		}
		record := state.Releases[state.WarmingReleaseID]
		if record != nil {
			if gate, ok := record.Gate[instanceID]; ok && gate.SessionGeneration == session {
				failReleaseLocked(state, record, "member_lost", time.Now().UTC())
			}
		}
		return nil
	})
}

// HandleDrainedForSession releases one member's old-plan reference.
func (c *Coordinator) HandleDrainedForSession(ctx context.Context, instanceID string, drained syncv1.Drained) (*syncv1.Nack, error) {
	var nack *syncv1.Nack
	err := c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		member := state.Members[instanceID]
		if member == nil {
			nack = &syncv1.Nack{Stage: "drained", Reason: "unknown_member"}
			return nil
		}
		if drained.SessionGeneration != member.SessionGeneration {
			nack = &syncv1.Nack{Stage: "drained", Reason: "stale_session"}
			return nil
		}
		refs := state.PlanReferences[drained.Revision]
		delete(refs, "member:"+instanceID)
		if len(refs) == 0 {
			delete(state.PlanReferences, drained.Revision)
		}
		return nil
	})
	return nack, err
}

// AcquirePlanReference pins an old plan for an in-process request.
func (c *Coordinator) AcquirePlanReference(ctx context.Context, revision, referenceID string) error {
	if revision == "" || referenceID == "" {
		return fmt.Errorf("release: empty plan reference")
	}
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		refs := state.PlanReferences[revision]
		if refs == nil {
			refs = make(map[string]bool)
			state.PlanReferences[revision] = refs
		}
		refs["request:"+referenceID] = true
		return nil
	})
}

// ReleasePlanReference releases an in-process request reference.
func (c *Coordinator) ReleasePlanReference(ctx context.Context, revision, referenceID string) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		refs := state.PlanReferences[revision]
		delete(refs, "request:"+referenceID)
		if len(refs) == 0 {
			delete(state.PlanReferences, revision)
		}
		return nil
	})
}

// PlanDrained reports whether no member or request still references revision.
func (c *Coordinator) PlanDrained(revision string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.state.PlanReferences[revision]) == 0
}

func (c *Coordinator) mutate(ctx context.Context, fn func(*groupState, store.Txn) error) error {
	return c.mutateGroup(ctx, false, fn)
}

// Only Hello can replay its state-only registration after losing a group
// insert. Other mutations may issue additional transactional writes.
func (c *Coordinator) mutateGroup(ctx context.Context, retryFirstHello bool, fn func(*groupState, store.Txn) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loadErr != nil {
		return c.loadErr
	}
	if c.Store == nil {
		next, err := cloneGroupState(c.state)
		if err != nil {
			return err
		}
		if err := fn(next, nil); err != nil {
			return err
		}
		next.StateRevision++
		c.state = next
		return nil
	}

	var committed *groupState
	var insertConflict error
	write := func(tx store.Txn) error {
		obj, err := tx.Get(ctx, groupStateKey(c.ReleaseGroup))
		var current *groupState
		missing := errors.Is(err, store.ErrNotFound)
		expected := ""
		switch {
		case err == nil:
			expected = obj.Revision
			current, err = decodeGroupState(c.ReleaseGroup, obj.Payload)
			if err != nil {
				return err
			}
		case missing:
			if insertConflict != nil {
				// A retry can only join an existing winner, never create another group.
				return insertConflict
			}
			current = newGroupState(c.ReleaseGroup)
		default:
			return err
		}
		before := current.DesiredReleaseID
		if err := fn(current, tx); err != nil {
			return err
		}
		if before != current.DesiredReleaseID {
			record := current.Releases[current.DesiredReleaseID]
			if record == nil {
				return store.ErrConflict
			}
			if err := ownership.Check(ctx, tx, c.ReleaseGroup, record.WriterGeneration); err != nil {
				return err
			}
		}
		current.StateRevision++
		payload, err := json.Marshal(current)
		if err != nil {
			return fmt.Errorf("release: encode group state: %w", err)
		}
		revision := strconv.FormatUint(current.StateRevision, 10)
		if err := tx.Put(ctx, store.Object{
			Key:      groupStateKey(c.ReleaseGroup),
			Revision: revision,
			Payload:  payload,
		}, expected); err != nil {
			if missing && errors.Is(err, store.ErrConflict) {
				insertConflict = err
			}
			return err
		}
		committed = current
		return nil
	}
	err := c.Store.Txn(ctx, write)
	// SELECT FOR UPDATE cannot lock a missing row. Start a fresh transaction
	// after rollback so registration recalculates the generation from the winner.
	if retryFirstHello && insertConflict != nil && errors.Is(err, store.ErrConflict) && ctx.Err() == nil {
		err = c.Store.Txn(ctx, write)
	}
	if err != nil {
		return err
	}
	c.state = committed
	return nil
}

func (c *Coordinator) dispatch(instanceIDs []string) {
	c.mu.Lock()
	dispatcher := c.dispatcher
	c.mu.Unlock()
	if dispatcher == nil {
		return
	}
	seen := make(map[string]bool, len(instanceIDs))
	for _, id := range instanceIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		if messages := c.CommandsForMember(id); len(messages) > 0 {
			dispatcher(id, messages)
		}
	}
}

func (c *Coordinator) commitLocked(state *groupState, record *ReleaseRecord, now time.Time) error {
	if state.WarmingReleaseID != record.ReleaseID || record.Status != StatusWarming {
		return fmt.Errorf("candidate_not_warming")
	}
	if record.BaseRevision != state.DesiredRevision {
		return store.ErrConflict
	}
	if now.After(record.WarmDeadline) {
		failReleaseLocked(state, record, "warm_deadline_exceeded", now)
		return fmt.Errorf("warm_deadline_exceeded")
	}
	if record.RevocationWatermark != state.RevocationWatermark {
		failReleaseLocked(state, record, "revocation_changed", now)
		return fmt.Errorf("revocation_changed")
	}
	if !c.supportsPlanVersion(record.compatibility.Version) {
		failReleaseLocked(state, record, unsupportedPlanVersion, now)
		return errors.New(unsupportedPlanVersion)
	}
	for id, gate := range record.Gate {
		member := state.Members[id]
		if member == nil || member.State != MemberReady {
			return fmt.Errorf("gate_member_not_ready")
		}
		if member.SessionGeneration != gate.SessionGeneration {
			return fmt.Errorf("stale_session")
		}
		if member.AdmissionGeneration != gate.AdmissionGeneration {
			return fmt.Errorf("stale_admission")
		}
		if reason, _ := c.planIncompatibility(member, record); reason != "" {
			failReleaseLocked(state, record, reason, now)
			return errors.New(reason)
		}
		ack, ok := record.PreparedACKs[id]
		if !ok ||
			ack.SessionGeneration != gate.SessionGeneration ||
			ack.AdmissionGeneration != gate.AdmissionGeneration ||
			ack.PlanDigest != record.PlanDigest {
			return fmt.Errorf("missing_current_ack")
		}
	}
	if previous := state.Releases[state.DesiredReleaseID]; previous != nil &&
		previous.Status == StatusCommitted {
		transition(previous, StatusSuperseded, now, "newer_release_committed")
	}
	if oldRevision := state.DesiredRevision; oldRevision != "" && oldRevision != record.CandidateRevision {
		refs := state.PlanReferences[oldRevision]
		if refs == nil {
			refs = make(map[string]bool)
			state.PlanReferences[oldRevision] = refs
		}
		for id, member := range state.Members {
			if member.AdmissionGeneration != "" && member.AppliedRevision == oldRevision {
				refs["member:"+id] = true
			}
		}
		if len(refs) == 0 {
			delete(state.PlanReferences, oldRevision)
		}
	}
	state.DesiredRevision = record.CandidateRevision
	state.DesiredPlanDigest = record.PlanDigest
	state.DesiredReleaseID = record.ReleaseID
	state.WarmingReleaseID = ""
	committedAt := now.UTC()
	record.CommittedAt = &committedAt
	transition(record, StatusCommitted, committedAt, "")
	state.CommitRecords = append(state.CommitRecords, CommitRecord{
		ReleaseID:           record.ReleaseID,
		BaseRevision:        record.BaseRevision,
		DesiredRevision:     record.CandidateRevision,
		PlanDigest:          record.PlanDigest,
		CommittedAt:         committedAt,
		RevocationWatermark: state.RevocationWatermark,
	})
	if len(record.Gate) == 0 {
		transition(record, StatusConverged, committedAt, "")
	}
	return nil
}

func updateConvergenceLocked(state *groupState, now time.Time) {
	record := state.Releases[state.DesiredReleaseID]
	if record == nil || record.Status != StatusCommitted {
		return
	}
	for _, member := range state.Members {
		if member.State != MemberReady || member.AdmissionGeneration == "" {
			continue
		}
		if member.AwaitingApply || member.AppliedRevision != state.DesiredRevision ||
			member.AppliedPlanDigest != state.DesiredPlanDigest {
			return
		}
	}
	transition(record, StatusConverged, now, "")
}

func failReleaseLocked(state *groupState, record *ReleaseRecord, reason string, now time.Time) {
	record.FailureReason = reason
	transition(record, StatusFailed, now, reason)
	if state.WarmingReleaseID == record.ReleaseID {
		state.WarmingReleaseID = ""
	}
}

func transition(record *ReleaseRecord, status Status, at time.Time, reason string) {
	record.Status = status
	record.History = append(record.History, StatusEvent{Status: status, At: at.UTC(), Reason: reason})
}

func allGatePreparedLocked(state *groupState, record *ReleaseRecord) bool {
	for id, gate := range record.Gate {
		member := state.Members[id]
		ack, ok := record.PreparedACKs[id]
		if !ok || member == nil ||
			member.SessionGeneration != gate.SessionGeneration ||
			member.AdmissionGeneration != gate.AdmissionGeneration ||
			ack.SessionGeneration != gate.SessionGeneration ||
			ack.AdmissionGeneration != gate.AdmissionGeneration ||
			ack.PlanDigest != record.PlanDigest {
			return false
		}
	}
	return true
}

func warmingView(state *groupState) *WarmingState {
	record := state.Releases[state.WarmingReleaseID]
	if record == nil {
		return nil
	}
	ids := make([]string, 0, len(record.Gate))
	for id := range record.Gate {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	acks := make(map[string]syncv1.Prepared, len(record.PreparedACKs))
	maps.Copy(acks, record.PreparedACKs)
	return &WarmingState{
		Prepare: syncv1.Prepare{
			ReleaseID:         record.ReleaseID,
			ReleaseGroup:      record.ReleaseGroup,
			CandidateRevision: record.CandidateRevision,
			PlanDigest:        record.PlanDigest,
		},
		GateMembers:  ids,
		PreparedACKs: acks,
	}
}

func putImmutablePlan(ctx context.Context, tx store.Txn, group string, req ReleaseRequest) error {
	if tx == nil {
		return nil
	}
	key := immutablePlanKey(group, req.CandidateRevision)
	payload, err := json.Marshal(struct {
		ReleaseGroup string
		Revision     string
		Digest       string
		Payload      []byte
	}{
		ReleaseGroup: group,
		Revision:     req.CandidateRevision,
		Digest:       req.PlanDigest,
		Payload:      req.Plan,
	})
	if err != nil {
		return err
	}
	current, err := tx.Get(ctx, key)
	switch {
	case err == nil:
		if bytes.Equal(current.Payload, payload) {
			return nil
		}
		return store.ErrConflict
	case errors.Is(err, store.ErrNotFound):
		return tx.Put(ctx, store.Object{Key: key, Revision: "1", Payload: payload}, "")
	default:
		return err
	}
}

func validateReleaseRequest(group string, req ReleaseRequest) error {
	switch {
	case group == "":
		return fmt.Errorf("release: empty release group")
	case req.ReleaseID == "":
		return fmt.Errorf("release: empty release ID")
	case req.CandidateRevision == "":
		return fmt.Errorf("release: empty candidate revision")
	case req.PlanDigest == "":
		return fmt.Errorf("release: empty plan digest")
	case req.WarmDeadline.IsZero():
		return fmt.Errorf("release: empty warm deadline")
	default:
		return nil
	}
}

func sameReleaseContent(record *ReleaseRecord, req ReleaseRequest) bool {
	// WarmDeadline is server-generated, never caller input. A retry must reuse
	// the stored deadline instead of treating a freshly generated value as a
	// conflicting submission.
	return record.AuthorizationFingerprint == req.AuthorizationFingerprint && record.InputFingerprint == req.InputFingerprint &&
		record.BaseRevision == req.BaseRevision &&
		record.CandidateRevision == req.CandidateRevision &&
		record.PlanDigest == req.PlanDigest &&
		bytes.Equal(record.Plan, req.Plan) &&
		(req.RevocationWatermark == 0 || record.RevocationWatermark == req.RevocationWatermark)
}

func admissionGrant(member *MemberRecord) *syncv1.AdmissionGranted {
	return &syncv1.AdmissionGranted{
		AdmissionGeneration: member.AdmissionGeneration,
		Revision:            member.AdmissionRevision,
		PlanDigest:          member.AppliedPlanDigest,
		SessionGeneration:   member.SessionGeneration,
	}
}

func prepareNack(releaseID, reason string) *syncv1.Nack {
	return &syncv1.Nack{ReleaseID: releaseID, Stage: "prepare", Reason: reason}
}

func commitReason(err error) string {
	if errors.Is(err, store.ErrConflict) {
		return "base_revision_conflict"
	}
	return err.Error()
}

func currentMemberIDs(state *groupState) []string {
	ids := make([]string, 0, len(state.Members))
	for id := range state.Members {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func groupStateKey(group string) store.Key {
	return store.Key{Namespace: "_system", Kind: "release_group_state", Name: group}
}

func immutablePlanKey(group, revision string) store.Key {
	return store.Key{
		Namespace: "_system",
		Kind:      "immutable_plan",
		Name: base64.RawURLEncoding.EncodeToString([]byte(group)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte(revision)),
	}
}

func newGroupState(group string) *groupState {
	return &groupState{
		ReleaseGroup:   group,
		Members:        make(map[string]*MemberRecord),
		Releases:       make(map[string]*ReleaseRecord),
		PlanReferences: make(map[string]map[string]bool),
	}
}

func decodeGroupState(group string, payload []byte) (*groupState, error) {
	state := newGroupState(group)
	if err := json.Unmarshal(payload, state); err != nil {
		return nil, fmt.Errorf("release: decode group %q: %w", group, err)
	}
	if state.ReleaseGroup != "" && state.ReleaseGroup != group {
		return nil, fmt.Errorf("release: persisted group mismatch: %q", state.ReleaseGroup)
	}
	state.ReleaseGroup = group
	if state.Members == nil {
		state.Members = make(map[string]*MemberRecord)
	}
	if state.Releases == nil {
		state.Releases = make(map[string]*ReleaseRecord)
	}
	if state.PlanReferences == nil {
		state.PlanReferences = make(map[string]map[string]bool)
	}
	for _, member := range state.Members {
		if member.PlanVersions == nil {
			member.PlanVersions = normalizePlanVersions(nil)
		}
	}
	for _, record := range state.Releases {
		if record.Gate == nil {
			record.Gate = make(map[string]GateMember)
		}
		if record.PreparedACKs == nil {
			record.PreparedACKs = make(map[string]syncv1.Prepared)
		}
	}
	for _, id := range []string{state.WarmingReleaseID, state.DesiredReleaseID} {
		if record := state.Releases[id]; record != nil {
			// Corrupt payloads and unknown schemas are not dispatchable,
			// but do not prevent loading the group.
			record.compatibility, _ = readPlanCompatibility(record.Plan)
		}
	}
	return state, nil
}

func cloneGroupState(state *groupState) (*groupState, error) {
	payload, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return decodeGroupState(state.ReleaseGroup, payload)
}

func cloneReleaseRecord(record *ReleaseRecord) ReleaseRecord {
	clone := *record
	clone.compatibility.Requirements = slices.Clone(record.compatibility.Requirements)
	clone.Plan = append([]byte(nil), record.Plan...)
	clone.Gate = make(map[string]GateMember, len(record.Gate))
	maps.Copy(clone.Gate, record.Gate)
	clone.PreparedACKs = make(map[string]syncv1.Prepared, len(record.PreparedACKs))
	maps.Copy(clone.PreparedACKs, record.PreparedACKs)
	clone.History = append([]StatusEvent(nil), record.History...)
	return clone
}

func negotiateSyncVersion(cpVersions, dpVersions []string) string {
	allowed := make(map[string]struct{}, len(dpVersions))
	for _, version := range dpVersions {
		allowed[version] = struct{}{}
	}
	for _, version := range cpVersions {
		if _, ok := allowed[version]; ok {
			return version
		}
	}
	return ""
}

// VerifyStoredPlan checks the independent immutable copy before a historical
// plan is used as authority for a replacement. It never repairs missing data.
func VerifyStoredPlan(ctx context.Context, tx store.Txn, r ReleaseRecord) error {
	obj, err := tx.Get(ctx, immutablePlanKey(r.ReleaseGroup, r.CandidateRevision))
	if err != nil {
		return fmt.Errorf("read immutable release plan: %w", err)
	}
	var plan struct {
		ReleaseGroup, Revision, Digest string
		Payload                        []byte
	}
	if json.Unmarshal(obj.Payload, &plan) != nil || plan.ReleaseGroup != r.ReleaseGroup || plan.Revision != r.CandidateRevision || plan.Digest != r.PlanDigest || !bytes.Equal(plan.Payload, r.Plan) {
		return store.ErrConflict
	}
	return nil
}
