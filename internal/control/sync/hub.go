// Package sync routes in-process control-sync messages to release coordinators.
package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Session is an in-process control connection for one data-plane instance.
type Session struct {
	ReleaseGroup string
	InstanceID   string
	Generation   string
	hub          *Hub

	mu                  sync.Mutex
	pending             []syncv1.ControlMessage
	revocationPush      *syncv1.Snapshot
	revocationWatermark uint64
}

// RevocationAuthority is the authoritative read boundary used by ControlSync.
type RevocationAuthority interface {
	Snapshot(context.Context, string) (syncv1.RevocationSnapshot, error)
	Refresh(context.Context, string, uint64) (syncv1.RevocationSnapshot, error)
}

// Hub routes typed sync messages to per-group coordinators (pre-gRPC testing).
type Hub struct {
	Store    store.Store
	SyncVers []string

	mu           sync.RWMutex
	coordinators map[string]*release.Coordinator
	sessions     map[string]map[string]*Session
	revocations  RevocationAuthority
}

// NewHub constructs a message hub backed by the given store.
func NewHub(st store.Store, supportedSyncVersions []string) *Hub {
	return &Hub{
		Store:        st,
		SyncVers:     supportedSyncVersions,
		coordinators: make(map[string]*release.Coordinator),
		sessions:     make(map[string]map[string]*Session),
	}
}

// SetRevocations installs the authoritative revocation reader used for
// Refresh, Resync, and reconnect catch-up.
func (h *Hub) SetRevocations(authority RevocationAuthority) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.revocations = authority
}

// PublishRevocations enqueues ordinary full-snapshot pushes to every current
// session in the affected release group. The authority calls it after commit.
func (h *Hub) PublishRevocations(snapshot syncv1.RevocationSnapshot) {
	h.mu.RLock()
	sessions := make([]*Session, 0, len(h.sessions[snapshot.ReleaseGroup]))
	for _, session := range h.sessions[snapshot.ReleaseGroup] {
		sessions = append(sessions, session)
	}
	h.mu.RUnlock()
	for _, session := range sessions {
		if session == nil {
			continue
		}
		session.mu.Lock()
		if snapshot.Watermark > session.revocationWatermark {
			session.revocationPush = revocationSnapshotMessage(snapshot, session.Generation).Snapshot
			session.revocationWatermark = snapshot.Watermark
		}
		session.mu.Unlock()
	}
}

// Coordinator returns the coordinator for a release group, creating it if needed.
func (h *Hub) Coordinator(group string) *release.Coordinator {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.coordinators[group]; ok {
		return c
	}
	c := release.NewCoordinator(group, h.Store, h.SyncVers)
	c.SetDispatcher(func(instanceID string, messages []syncv1.ControlMessage) {
		h.enqueue(group, instanceID, messages)
	})
	h.coordinators[group] = c
	return c
}

// BeginRelease persists and dispatches a candidate through the group's coordinator.
func (h *Hub) BeginRelease(ctx context.Context, group string, req release.ReleaseRequest) (release.ReleaseRecord, error) {
	return h.Coordinator(group).BeginRelease(ctx, req)
}

// Connect binds an instance to a release group for in-process message handling.
func (h *Hub) Connect(releaseGroup, instanceID string) *Session {
	return &Session{ReleaseGroup: releaseGroup, InstanceID: instanceID, hub: h}
}

// BindSession registers an already negotiated instance so ordinary revocation
// pushes can be queued for its next control exchange.
func (h *Hub) BindSession(releaseGroup, instanceID, generation string) *Session {
	s := h.Connect(releaseGroup, instanceID)
	s.Generation = generation
	h.setCurrentSession(s)
	return s
}

// UnbindSession removes a no-longer-current instance push target.
func (h *Hub) UnbindSession(releaseGroup, instanceID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions[releaseGroup], instanceID)
}

// PendingMessages returns queued ordinary pushes for one bound instance.
func (h *Hub) PendingMessages(releaseGroup, instanceID string) []syncv1.ControlMessage {
	h.mu.RLock()
	session := h.sessions[releaseGroup][instanceID]
	h.mu.RUnlock()
	return h.Drain(session)
}

// HandleRevocationMessage handles a revocation-scoped stream message with an
// explicit session generation. It is the split-CP wiring boundary.
func (h *Hub) HandleRevocationMessage(
	ctx context.Context,
	releaseGroup, instanceID, generation string,
	msg syncv1.ControlMessage,
) ([]syncv1.ControlMessage, error) {
	s := h.Connect(releaseGroup, instanceID)
	s.Generation = generation
	return h.Handle(ctx, s, msg)
}

// Drain returns commands asynchronously dispatched to this session.
func (h *Hub) Drain(s *Session) []syncv1.ControlMessage {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	out := s.pending
	if s.revocationPush != nil {
		out = append(out, syncv1.ControlMessage{Snapshot: s.revocationPush})
		s.revocationPush = nil
	}
	s.pending = nil
	s.mu.Unlock()
	if !slices.ContainsFunc(out, planCommand) {
		return out
	}
	// Dispatch can race a replacement Hello or a failed/superseded release.
	// Recheck queued plan commands against this exact current session.
	current := h.Coordinator(s.ReleaseGroup).CommandsForSession(s.InstanceID, s.Generation)
	return slices.DeleteFunc(out, func(message syncv1.ControlMessage) bool {
		return planCommand(message) && !slices.ContainsFunc(current, func(allowed syncv1.ControlMessage) bool {
			return (message.Prepare != nil && allowed.Prepare != nil && *message.Prepare == *allowed.Prepare) ||
				(message.Activate != nil && allowed.Activate != nil && *message.Activate == *allowed.Activate)
		})
	})
}

func planCommand(message syncv1.ControlMessage) bool {
	return message.Prepare != nil || message.Activate != nil
}

// Disconnect records abnormal loss for the current session.
func (h *Hub) Disconnect(ctx context.Context, s *Session) error {
	if s == nil {
		return nil
	}
	h.mu.Lock()
	if groupSessions := h.sessions[s.ReleaseGroup]; groupSessions != nil &&
		groupSessions[s.InstanceID] == s {
		delete(groupSessions, s.InstanceID)
	}
	h.mu.Unlock()
	return h.Coordinator(s.ReleaseGroup).HandleSessionLoss(ctx, s.InstanceID, s.Generation)
}

// Handle dispatches one inbound message for the session and returns outbound replies.
func (h *Hub) Handle(ctx context.Context, s *Session, msg syncv1.ControlMessage) ([]syncv1.ControlMessage, error) {
	if s == nil {
		return nil, fmt.Errorf("sync: nil session")
	}
	c := h.Coordinator(s.ReleaseGroup)
	var out []syncv1.ControlMessage

	switch {
	case msg.Hello != nil:
		if msg.Hello.InstanceID == "" {
			msg.Hello.InstanceID = s.InstanceID
		}
		if s.InstanceID != "" && msg.Hello.InstanceID != s.InstanceID {
			out = append(out, syncv1.ControlMessage{Nack: &syncv1.Nack{
				Stage:  "hello",
				Reason: "instance_id_mismatch",
			}})
			break
		}
		ack, nack, err := c.HandleHello(ctx, *msg.Hello)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		} else {
			s.InstanceID = msg.Hello.InstanceID
			s.Generation = ack.SessionGeneration
			h.setCurrentSession(s)
			out = append(out, syncv1.ControlMessage{HelloAck: &ack})
			out = append(out, c.CommandsForSession(s.InstanceID, s.Generation)...)
			if snapshot, err := h.RevocationSnapshot(ctx, s.ReleaseGroup, s.Generation); err == nil {
				out = append(out, snapshot)
			}
		}
	case msg.Prepared != nil:
		if !s.matchesGeneration(msg.Prepared.SessionGeneration) {
			out = append(out, syncv1.ControlMessage{Nack: &syncv1.Nack{
				ReleaseID: msg.Prepared.ReleaseID, Stage: "prepare", Reason: "stale_session",
			}})
			break
		}
		nack, err := c.HandlePrepared(ctx, s.InstanceID, *msg.Prepared)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		}
	case msg.Nack != nil:
		if err := c.HandleNackForSession(ctx, s.InstanceID, s.Generation, *msg.Nack); err != nil {
			return nil, err
		}
	case msg.Applied != nil:
		if !s.matchesGeneration(msg.Applied.SessionGeneration) {
			out = append(out, syncv1.ControlMessage{Nack: &syncv1.Nack{Stage: "applied", Reason: "stale_session"}})
			break
		}
		nack, err := c.HandleAppliedForSession(ctx, s.InstanceID, *msg.Applied)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		}
	case msg.RequestAdmission != nil:
		if !s.matchesGeneration(msg.RequestAdmission.SessionGeneration) {
			out = append(out, syncv1.ControlMessage{Nack: &syncv1.Nack{Stage: "admission", Reason: "stale_session"}})
			break
		}
		granted, nack, err := c.HandleRequestAdmissionForSession(ctx, s.InstanceID, *msg.RequestAdmission)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		} else if granted != nil {
			out = append(out, syncv1.ControlMessage{AdmissionGranted: granted})
		}
	case msg.Drained != nil:
		if !s.matchesGeneration(msg.Drained.SessionGeneration) {
			out = append(out, syncv1.ControlMessage{Nack: &syncv1.Nack{Stage: "drained", Reason: "stale_session"}})
			break
		}
		nack, err := c.HandleDrainedForSession(ctx, s.InstanceID, *msg.Drained)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		}
	case msg.Refresh != nil:
		reply, nack := h.handleRevocationRefresh(ctx, s, *msg.Refresh)
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		} else {
			out = append(out, reply)
		}
	case msg.Resync != nil:
		reply, nack := h.handleRevocationResync(ctx, s, *msg.Resync)
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		} else {
			out = append(out, reply)
		}
	case msg.Delta != nil:
		if msg.Delta.Scope.Kind != syncv1.StreamRevocations {
			return nil, fmt.Errorf("sync: unsupported delta stream")
		}
		reply, nack := h.handleRevocationResync(ctx, s, syncv1.Resync{
			Scope:             msg.Delta.Scope,
			KnownVersion:      msg.Delta.PreviousVersion,
			Reason:            "delta_not_supported",
			SessionGeneration: msg.Delta.SessionGeneration,
		})
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		} else {
			out = append(out, reply)
		}
	default:
		return nil, fmt.Errorf("sync: unsupported inbound message")
	}
	out = append(out, h.Drain(s)...)
	return out, nil
}

func (s *Session) matchesGeneration(generation string) bool {
	return generation != "" && generation == s.Generation
}

// HandleForGroup runs Handle with an ephemeral session (instance id from Hello when present).
func (h *Hub) HandleForGroup(ctx context.Context, releaseGroup, instanceID string, msg syncv1.ControlMessage) ([]syncv1.ControlMessage, error) {
	s := h.Connect(releaseGroup, instanceID)
	return h.Handle(ctx, s, msg)
}

func (h *Hub) setCurrentSession(s *Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	groupSessions := h.sessions[s.ReleaseGroup]
	if groupSessions == nil {
		groupSessions = make(map[string]*Session)
		h.sessions[s.ReleaseGroup] = groupSessions
	}
	groupSessions[s.InstanceID] = s
}

func (h *Hub) enqueue(group, instanceID string, messages []syncv1.ControlMessage) {
	h.mu.RLock()
	session := h.sessions[group][instanceID]
	h.mu.RUnlock()
	if session == nil {
		return
	}
	session.mu.Lock()
	session.pending = append(session.pending, messages...)
	session.mu.Unlock()
}

func (h *Hub) handleRevocationRefresh(
	ctx context.Context,
	s *Session,
	refresh syncv1.Refresh,
) (syncv1.ControlMessage, *syncv1.Nack) {
	if nack := validateRevocationScope(s, refresh.Scope, refresh.SessionGeneration, "refresh"); nack != nil {
		return syncv1.ControlMessage{}, nack
	}
	h.mu.RLock()
	authority := h.revocations
	h.mu.RUnlock()
	if authority == nil {
		return syncv1.ControlMessage{}, revocationNack("refresh", "revocations_unavailable")
	}
	minimum := uint64(0)
	if refresh.Version != "" {
		parsed, err := strconv.ParseUint(refresh.Version, 10, 64)
		if err != nil {
			return syncv1.ControlMessage{}, revocationNack("refresh", "invalid_version")
		}
		minimum = parsed
	}
	snapshot, err := authority.Refresh(ctx, s.ReleaseGroup, minimum)
	if err != nil {
		if errors.Is(err, controlrev.ErrStaleWatermark) {
			return syncv1.ControlMessage{}, revocationNack("refresh", "stale_watermark")
		}
		return syncv1.ControlMessage{}, revocationNack("refresh", "refresh_failed")
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return syncv1.ControlMessage{}, revocationNack("refresh", "encode_failed")
	}
	version := strconv.FormatUint(snapshot.Watermark, 10)
	return syncv1.ControlMessage{RefreshResult: &syncv1.RefreshResult{
		RefreshID:         refresh.RefreshID,
		Scope:             refresh.Scope,
		Version:           version,
		Digest:            syncv1.Digest(payload),
		Snapshot:          payload,
		SessionGeneration: s.Generation,
	}}, nil
}

func (h *Hub) handleRevocationResync(
	ctx context.Context,
	s *Session,
	resync syncv1.Resync,
) (syncv1.ControlMessage, *syncv1.Nack) {
	if nack := validateRevocationScope(s, resync.Scope, resync.SessionGeneration, "resync"); nack != nil {
		return syncv1.ControlMessage{}, nack
	}
	message, err := h.RevocationSnapshot(ctx, s.ReleaseGroup, s.Generation)
	if err != nil {
		return syncv1.ControlMessage{}, revocationNack("resync", "revocations_unavailable")
	}
	return message, nil
}

// RevocationSnapshot returns an ordinary (non-renewing) authoritative push.
func (h *Hub) RevocationSnapshot(
	ctx context.Context,
	group, generation string,
) (syncv1.ControlMessage, error) {
	h.mu.RLock()
	authority := h.revocations
	h.mu.RUnlock()
	if authority == nil {
		return syncv1.ControlMessage{}, fmt.Errorf("sync: revocation authority is not configured")
	}
	snapshot, err := authority.Snapshot(ctx, group)
	if err != nil {
		return syncv1.ControlMessage{}, err
	}
	return revocationSnapshotMessage(snapshot, generation), nil
}

func revocationSnapshotMessage(snapshot syncv1.RevocationSnapshot, generation string) syncv1.ControlMessage {
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return syncv1.ControlMessage{}
	}
	return syncv1.ControlMessage{Snapshot: &syncv1.Snapshot{
		Scope: syncv1.StreamScope{
			Kind:         syncv1.StreamRevocations,
			ReleaseGroup: snapshot.ReleaseGroup,
		},
		Version:           strconv.FormatUint(snapshot.Watermark, 10),
		Digest:            syncv1.Digest(payload),
		Payload:           payload,
		SessionGeneration: generation,
	}}
}

func validateRevocationScope(
	s *Session,
	scope syncv1.StreamScope,
	generation, stage string,
) *syncv1.Nack {
	if scope.Kind != syncv1.StreamRevocations {
		return revocationNack(stage, "unsupported_scope")
	}
	if s == nil || scope.ReleaseGroup != s.ReleaseGroup {
		return revocationNack(stage, "release_group_mismatch")
	}
	if s.Generation != "" && generation != s.Generation {
		return revocationNack(stage, "stale_session")
	}
	return nil
}

func revocationNack(stage, reason string) *syncv1.Nack {
	return &syncv1.Nack{Stage: stage, Reason: reason}
}
