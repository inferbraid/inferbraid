// Package attribution captures bounded, host-only execution facts.
package attribution

import (
	"context"
	"strconv"
	"sync/atomic"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

// Record contains no request data, credentials, plugin output or raw errors.
// Empty fields mean unavailable. Receiver identity is separate from execution.
type Record struct {
	FailureKind                                                              string
	Observed                                                                 time.Time
	ImplementationID, ReceiverImplementationID                               string
	Namespace, ReleaseGroup, InstanceID, SessionGeneration, Revision, Digest string
	RequestID, AttemptID, EventID, EventType                                 string
	MountID, Stage, Implementation, Version, Carrier                         string
	ReceiverMount, ReceiverStage, Receiver, ReceiverVersion, ReceiverCarrier string
	Phase, Result, PoolID, EndpointID                                        string
	EndpointGeneration, SignalName, SignalSource                             string
	SignalAgeMillis                                                          int64
	SignalAgeKnown                                                           bool
}

// Buffer is a process-private, best-effort feed. Only a trusted host collector
// may drain it. It has no lookup API and cannot be closed by consumers.
type Buffer struct {
	records chan Record
	dropped atomic.Uint64
}

func New(capacity int) *Buffer {
	return &Buffer{records: make(chan Record, max(0, min(capacity, 4096)))}
}
func (b *Buffer) Records() <-chan Record { return b.records }
func (b *Buffer) Dropped() uint64        { return b.dropped.Load() }

// Trace is immutable after pinning. Each publication copies the record.
type Trace struct {
	Pins   []planv1.PinnedPluginVersion
	Buffer *Buffer
	Base   Record
}

func (t *Trace) Publish(r Record) {
	if t == nil {
		return
	}
	for _, v := range [...]string{
		r.ImplementationID, r.ReceiverImplementationID, r.Namespace, r.ReleaseGroup, r.InstanceID, r.SessionGeneration, r.Revision, r.Digest,
		r.RequestID, r.AttemptID, r.EventID, r.EventType, r.MountID, r.Stage, r.Implementation, r.Version, r.Carrier,
		r.ReceiverMount, r.ReceiverStage, r.Receiver, r.ReceiverVersion, r.ReceiverCarrier,
		r.FailureKind, r.Phase, r.Result, r.PoolID, r.EndpointID, r.EndpointGeneration, r.SignalName, r.SignalSource,
	} {
		if len(v) > 256 {
			t.Buffer.dropped.Add(1)
			return
		}
	}
	r.Observed = time.Now()
	select {
	case t.Buffer.records <- r:
	default:
		t.Buffer.dropped.Add(1)
	}
}

func (t *Trace) Stage(s planv1.Stage, attempt int, phase, result string) {
	if t == nil {
		return
	}
	r := t.Base
	if attempt > 0 {
		r.AttemptID = r.RequestID + "/attempt/" + strconv.Itoa(attempt)
	}
	r.MountID, r.Stage, r.Implementation, r.Version, r.Carrier = s.MountID, s.Stage, s.PluginName, s.PluginVersion, s.Carrier
	r.ImplementationID = t.ImplementationID(s)
	r.Phase, r.Result = phase, result
	t.Publish(r)
}

func Outcome(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// ImplementationID resolves only an exact, unambiguous pin. Older plans
// without implementation evidence remain unattributed.
func (t *Trace) ImplementationID(stage planv1.Stage) string {
	if stage.PluginName == "" || stage.PluginVersion == "" {
		return ""
	}
	id := ""
	found := false
	for _, pin := range t.Pins {
		namespace := pin.Namespace
		if namespace == "" {
			namespace = "default"
		}
		if namespace == stage.StageNamespace() && pin.Name == stage.PluginName && pin.Version == stage.PluginVersion {
			if found {
				return ""
			}
			id, found = pin.ImplementationID, true
		}
	}
	return id
}

type key struct{}
type invocation struct {
	trace                         *Trace
	attemptID, eventID, eventType string
}

// Context carries host correlation across the runtime governor. It does not
// extend the public plugin call context or event payload.
func (t *Trace) Context(ctx context.Context, attempt int, attemptID, eventID, eventType string) context.Context {
	if t == nil {
		return ctx
	}
	if attempt > 0 {
		attemptID = t.Base.RequestID + "/attempt/" + strconv.Itoa(attempt)
	}
	return context.WithValue(ctx, key{}, invocation{t, attemptID, eventID, eventType})
}

// Invocation returns a new record for the worker that passed the runtime gates.
func Invocation(ctx context.Context) (*Trace, Record) {
	v, ok := ctx.Value(key{}).(invocation)
	if !ok {
		return nil, Record{}
	}
	r := v.trace.Base
	r.AttemptID, r.EventID, r.EventType = v.attemptID, v.eventID, v.eventType
	return v.trace, r
}
