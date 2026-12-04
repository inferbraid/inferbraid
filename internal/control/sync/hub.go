// Package sync routes in-process control-sync messages to release coordinators.
package sync

import (
	"context"
	"fmt"
	"sync"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Session is an in-process control connection for one data-plane instance.
type Session struct {
	ReleaseGroup string
	InstanceID   string
	Generation   string
	hub          *Hub

	mu      sync.Mutex
	pending []syncv1.ControlMessage
}

// Hub routes typed sync messages to per-group coordinators (pre-gRPC testing).
type Hub struct {
	Store    store.Store
	SyncVers []string

	mu           sync.RWMutex
	coordinators map[string]*release.Coordinator
	sessions     map[string]map[string]*Session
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

// Drain returns commands asynchronously dispatched to this session.
func (h *Hub) Drain(s *Session) []syncv1.ControlMessage {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]syncv1.ControlMessage(nil), s.pending...)
	s.pending = nil
	return out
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
			out = append(out, c.CommandsForMember(s.InstanceID)...)
		}
	case msg.Prepared != nil:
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
		if msg.Applied.SessionGeneration == "" {
			msg.Applied.SessionGeneration = s.Generation
		}
		nack, err := c.HandleAppliedForSession(ctx, s.InstanceID, *msg.Applied)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		}
	case msg.RequestAdmission != nil:
		if msg.RequestAdmission.SessionGeneration == "" {
			msg.RequestAdmission.SessionGeneration = s.Generation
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
		if msg.Drained.SessionGeneration == "" {
			msg.Drained.SessionGeneration = s.Generation
		}
		nack, err := c.HandleDrainedForSession(ctx, s.InstanceID, *msg.Drained)
		if err != nil {
			return nil, err
		}
		if nack != nil {
			out = append(out, syncv1.ControlMessage{Nack: nack})
		}
	default:
		return nil, fmt.Errorf("sync: unsupported inbound message")
	}
	out = append(out, h.Drain(s)...)
	return out, nil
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
