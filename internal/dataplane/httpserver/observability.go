package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const (
	maxObserverDeliveries   = 64
	maxObserverTextBytes    = 256
	maxAttemptFailures      = 8
	maxAttemptFailuresBytes = 2048
	observerTimeout         = 2 * time.Second
)

type observerTarget struct {
	stage       *planv1.Stage
	id          string
	hostSubject string // Set only by the host telemetry dispatcher.
	plugin.Observer
}

func observerMounts(applied planv1.Plan, entry planv1.EntryMatch, observers map[string]plugin.Observer) []observerTarget {
	if len(observers) == 0 {
		return nil
	}
	namespace := entry.Namespace
	if namespace == "" {
		namespace = "default"
	}
	scope := "entry/" + entry.EntryID
	if namespace != "default" {
		scope = namespace + "/" + scope
	}
	var result []observerTarget
	for i := range applied.Stages {
		stage := &applied.Stages[i]
		if stage.StageNamespace() == namespace && stage.Scope == scope && stage.Category == string(plugin.CategoryObserver) &&
			stage.Stage == plugin.StageConsumeEvents {
			if observer := observers[stage.MountID]; observer != nil {
				result = append(result, observerTarget{stage: stage, id: "mount/" + stage.MountID, Observer: observer})
			}
		}
	}
	return result
}

// observerDelivery tracks the server-wide in-flight budget. The mutex only
// protects bookkeeping; observer code and waiters never hold it.
type observerDelivery struct {
	mu            sync.Mutex
	active        int
	byTarget      map[string]int
	idle          chan struct{}
	dropped       atomic.Uint64 // host-side, before the plugin is called
	pluginDropped atomic.Uint64 // reported by a valid EventAck
	invalidAcks   atomic.Uint64 // negative or non-matching ack counts
	timeouts      atomic.Uint64
	errors        atomic.Uint64 // plugin/transport failures
}

func (d *observerDelivery) tryStart(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active >= maxObserverDeliveries || d.byTarget[id] >= maxObserverDeliveries/2 {
		d.dropped.Add(1)
		return false
	}
	if d.active == 0 {
		d.idle = make(chan struct{})
	}
	if d.byTarget == nil {
		d.byTarget = make(map[string]int)
	}
	d.byTarget[id]++
	d.active++
	return true
}

func (d *observerDelivery) done(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.byTarget[id]--
	if d.byTarget[id] == 0 {
		delete(d.byTarget, id)
	}
	d.active--
	if d.active == 0 {
		close(d.idle)
		d.idle = nil
	}
}

// WaitObservers waits for the current deliveries to reach zero. To drain an
// entire shutdown, stop ingress and wait for request handlers before calling it.
func (s *Server) WaitObservers(ctx context.Context) error {
	d := &s.observerDelivery
	d.mu.Lock()
	idle := d.idle
	d.mu.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DroppedObserverDeliveries reports event/mount pairs discarded by the HTTP
// host before calling an observer. It does not include plugin failures or acks.
func (s *Server) DroppedObserverDeliveries() uint64 {
	return s.observerDelivery.dropped.Load()
}

// ObserverAckStats reports best-effort delivery outcomes without affecting
// the request path. The first release does not replay batches whose ack is
// unknown or invalid, so loss stays observable instead of being retried.
type ObserverAckStats struct {
	LocalDropped  uint64
	PluginDropped uint64
	InvalidAcks   uint64
	Timeouts      uint64
	Errors        uint64
}

func (s *Server) ObserverAckStats() ObserverAckStats {
	return ObserverAckStats{
		LocalDropped:  s.observerDelivery.dropped.Load(),
		PluginDropped: s.observerDelivery.pluginDropped.Load(),
		InvalidAcks:   s.observerDelivery.invalidAcks.Load(),
		Timeouts:      s.observerDelivery.timeouts.Load(),
		Errors:        s.observerDelivery.errors.Load(),
	}
}

func (s *Server) emitHostObservers(pinned *plan.PinnedPlan, event observerEvent, subject string) {
	if len(s.HostObservers) == 0 {
		return
	}
	if event.kind != requestCompleted && event.kind != requestFailed {
		return
	}
	if len(subject) > maxObserverTextBytes {
		s.observerDelivery.dropped.Add(uint64(len(s.HostObservers)))
		return
	}
	targets := make([]observerTarget, len(s.HostObservers))
	for i, o := range s.HostObservers {
		targets[i] = observerTarget{id: "host/" + strconv.Itoa(i), Observer: o, hostSubject: subject}
	}
	s.emitObservers(pinned, targets, event)
}

func (s *Server) emitObservers(pinned *plan.PinnedPlan, observers []observerTarget, event observerEvent) {
	if len(observers) == 0 {
		return
	}
	if !event.bounded() {
		s.observerDelivery.dropped.Add(uint64(len(observers)))
		return
	}
	if event.facts != nil {
		observers = event.trackTargets(observers)
	}
	id := event.id
	for _, observer := range observers {
		if !s.observerDelivery.tryStart(observer.id) {
			continue
		}
		release := pinned.RetainRuntime()
		if release == nil {
			s.observerDelivery.dropped.Add(1)
			s.observerDelivery.done(observer.id)
			continue
		}
		if id == "" {
			id = newHostRequestID()
		}
		go func(id string) {
			defer s.observerDelivery.done(observer.id)
			defer release()
			ctx, cancel := context.WithTimeout(context.Background(), observerTimeout)
			defer cancel()
			ctx = plugin.WithCall(ctx, plugin.CallContext{
				RequestID: event.requestID, AttemptID: event.attemptID, Mode: plugin.CallModeLive,
			})
			projected := event.project(id)
			if observer.hostSubject != "" {
				projected.Payload["subject"] = observer.hostSubject
			}
			batch := plugin.EventBatch{Events: []plugin.Event{projected}}
			ack, err := observer.ConsumeEvents(ctx, batch)
			s.observerDelivery.recordAck(ack, len(batch.Events), err)
		}(id)
	}
}

const (
	requestCompleted = "request.completed"
	requestFailed    = "request.failed"
	attemptFailed    = "attempt.failed"
	usageObserved    = "usage"
	streamFirstToken = "stream.first_token"
	streamAborted    = "stream.aborted"
)

// observerEvent is the host allowlist, not a general-purpose plugin event.
// Identities come from the matched plan and host-generated correlation IDs.
// Result and failure labels are host classifications, never raw errors.
type observerEvent struct {
	id                            string
	facts                         *attribution.Trace
	kind, requestID, attemptID    string
	namespace, entryID, routeKey  string
	operationID, poolID, listener string
	releaseGroup, endpointID      string
	result, failureKind           string
	attemptFailuresJSON           string
	durationMs, ttftMs, tsUnixMs  int64
	status, attempts              int
	stream                        bool
	usage                         meta.Usage
}

func (e observerEvent) bounded() bool {
	switch e.kind {
	case requestCompleted, requestFailed, attemptFailed, usageObserved, streamFirstToken, streamAborted:
	default:
		return false
	}
	// Every text field is checked before projection. An oversized field drops
	// the whole event (and emitObservers counts the drop); it is never
	// truncated into a smaller, potentially misleading observation.
	for _, text := range []string{
		e.kind, e.requestID, e.attemptID, e.namespace, e.entryID, e.routeKey,
		e.operationID, e.poolID, e.listener, e.result, e.failureKind,
		e.releaseGroup, e.endpointID,
		string(e.usage.Availability), e.usage.Semantics,
	} {
		if len(text) > maxObserverTextBytes {
			return false
		}
	}
	return validAttemptFailures(e.attemptFailuresJSON)
}

// validAttemptFailures accepts only bounded, well-formed compact JSON. Invalid
// or truncated JSON drops the event instead of reaching an observer.
func validAttemptFailures(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > maxAttemptFailuresBytes {
		return false
	}
	var items []attemptFailureSummary
	if err := json.Unmarshal([]byte(raw), &items); err != nil || len(items) > maxAttemptFailures {
		return false
	}
	for _, item := range items {
		if len(item.PoolID) > maxObserverTextBytes || len(item.FailureKind) > maxObserverTextBytes {
			return false
		}
	}
	return true
}

// project creates a fresh event and copies optional usage counts for each
// observer. A plugin cannot change what any other mount receives.
func (e observerEvent) project(id string) plugin.Event {
	payload := map[string]any{
		"event": e.kind, "namespace": e.namespace, "entryId": e.entryID,
		"poolId": e.poolID, "hostRequestId": e.requestID,
	}
	switch e.kind {
	case requestCompleted, requestFailed:
		payload["listener"], payload["status"], payload["durationMs"] = e.listener, e.status, e.durationMs
		if e.tsUnixMs > 0 {
			payload["tsUnixMs"] = e.tsUnixMs
		}
		payload["result"], payload["failureKind"], payload["attempts"] = e.result, e.failureKind, e.attempts
		if e.releaseGroup != "" {
			payload["releaseGroup"] = e.releaseGroup
		}
		if e.routeKey != "" {
			payload["routeKey"] = e.routeKey
		}
		if e.operationID != "" {
			payload["operationId"] = e.operationID
		}
		if e.endpointID != "" {
			payload["endpointId"] = e.endpointID
		}
		if e.ttftMs > 0 {
			payload["ttftMs"] = e.ttftMs
		}
		if e.stream {
			payload["stream"] = true
		}
		if failures := decodeAttemptFailuresJSON(e.attemptFailuresJSON); failures != nil {
			payload["attemptFailures"] = failures
		}
		if e.usage.Availability != "" {
			payload["usageAvailability"] = string(e.usage.Availability)
			payload["usageSemantics"] = e.usage.Semantics
			if e.usage.InputTokens != nil {
				payload["inputTokens"] = *e.usage.InputTokens
			}
			if e.usage.OutputTokens != nil {
				payload["outputTokens"] = *e.usage.OutputTokens
			}
			if e.usage.TotalTokens != nil {
				payload["totalTokens"] = *e.usage.TotalTokens
			}
		}
	default:
		payload["routeKey"], payload["operationId"], payload["attemptId"] = e.routeKey, e.operationID, e.attemptID
	}
	switch e.kind {
	case usageObserved:
		payload["result"] = e.result
		payload["clientVisible"] = e.result == "completed" && e.usage.Availability != meta.UsageNotApplicable
		payload["usage"] = meta.Usage{
			Availability: e.usage.Availability, Semantics: e.usage.Semantics,
			InputTokens:  cloneTokenCount(e.usage.InputTokens),
			OutputTokens: cloneTokenCount(e.usage.OutputTokens),
			TotalTokens:  cloneTokenCount(e.usage.TotalTokens),
		}
	case streamFirstToken:
		payload["durationMs"], payload["stream"] = e.durationMs, "sse"
	case streamAborted:
		payload["result"] = "aborted"
	case attemptFailed:
		payload["result"], payload["failureKind"] = "failed", e.failureKind
	}
	return plugin.Event{ID: id, RequestID: e.requestID, AttemptID: e.attemptID, Type: e.kind, Payload: payload}
}

func cloneTokenCount(count *int64) *int64 {
	if count == nil {
		return nil
	}
	value := *count
	return &value
}

func attemptEvent(kind, requestID, attemptID string, entry planv1.EntryMatch, route planv1.AuthorizedRoute, poolID string) observerEvent {
	return observerEvent{
		kind: kind, requestID: requestID, attemptID: attemptID, namespace: entry.Namespace, entryID: entry.EntryID,
		routeKey: route.RouteKey, operationID: route.OperationID, poolID: poolID,
	}
}

func emitUsage(
	emit func(observerEvent),
	requestID, attemptID string,
	entry planv1.EntryMatch, route planv1.AuthorizedRoute,
	poolID, result string, usage meta.Usage,
) {
	event := attemptEvent(usageObserved, requestID, attemptID, entry, route, poolID)
	event.result, event.usage = result, usage
	emit(event)
}

func emitFirstToken(
	emit func(observerEvent),
	requestID, attemptID string,
	entry planv1.EntryMatch, route planv1.AuthorizedRoute,
	poolID string, latency time.Duration,
) {
	event := attemptEvent(streamFirstToken, requestID, attemptID, entry, route, poolID)
	event.durationMs = latency.Milliseconds()
	emit(event)
}

func emitAttemptFailure(
	emit func(observerEvent),
	requestID, attemptID string,
	entry planv1.EntryMatch, route planv1.AuthorizedRoute,
	poolID, failureKind string,
) {
	event := attemptEvent(attemptFailed, requestID, attemptID, entry, route, poolID)
	event.failureKind = failureKind
	emit(event)
}

func stateObserverFailureKind(reason string) string {
	switch reason {
	case "state_store_unavailable", "incomplete_state_ref", "state_ref_expired",
		"state_domain_mismatch", "state_namespace_mismatch", "state_subject_mismatch", "state_route_mismatch",
		"state_resolve_unavailable", "state_validation_rejected", "state_ref_unknown", "state_owner_mismatch", "state_generation_mismatch":
		return reason
	default:
		return "state_ref_rejected"
	}
}

// recordAck distinguishes a carrier-rejected acknowledgement from a transport
// failure. Every attempted batch has one outcome, with no retry on uncertainty.
func (d *observerDelivery) recordAck(ack plugin.EventAck, count int, err error) {
	failure, _ := errors.AsType[*plugin.Error](err)
	switch {
	case failure != nil && failure.Kind == plugin.KindInvalidOutput && failure.Code == "invalid_event_ack":
		d.invalidAcks.Add(1)
	case errors.Is(err, context.DeadlineExceeded) || (failure != nil && failure.Kind == plugin.KindTimeout):
		d.timeouts.Add(1)
	case err != nil:
		d.errors.Add(1)
	case ack.Accepted < 0 || ack.Dropped < 0 || ack.Accepted > count || ack.Dropped != count-ack.Accepted:
		d.invalidAcks.Add(1)
	default:
		d.pluginDropped.Add(uint64(ack.Dropped)) //nolint:gosec // checked non-negative above
	}
}

func (e observerEvent) delivery(id string, target observerTarget, phase, result string) {
	if e.facts == nil {
		return
	}
	r := e.facts.Base
	r.EventID, r.EventType, r.AttemptID = id, e.kind, e.attemptID
	if target.stage != nil {
		r.ReceiverImplementationID = e.facts.ImplementationID(*target.stage)
		r.ReceiverMount, r.ReceiverStage = target.stage.MountID, target.stage.Stage
		r.Receiver, r.ReceiverVersion, r.ReceiverCarrier = target.stage.PluginName, target.stage.PluginVersion, target.stage.Carrier
	} else {
		r.ReceiverMount = target.id
		r.ReceiverStage = plugin.StageConsumeEvents
	}
	r.Phase, r.Result = phase, result
	e.facts.Publish(r)
}

// Wrap each selected recipient independently. A dropped job never dispatches.
func (e observerEvent) trackTargets(targets []observerTarget) []observerTarget {
	tracked := make([]observerTarget, len(targets))
	for i, target := range targets {
		e.delivery(e.id, target, "selected", "")
		tracked[i] = target
		tracked[i].Observer = &trackedObserver{Observer: target.Observer, target: target, event: e}
	}
	return tracked
}

type trackedObserver struct {
	plugin.Observer
	target observerTarget
	event  observerEvent
}

func (o *trackedObserver) ConsumeEvents(ctx context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	e := o.event
	ctx = e.facts.Context(ctx, 0, e.attemptID, e.id, e.kind)
	e.delivery(e.id, o.target, "dispatch", "")
	ack, err := o.Observer.ConsumeEvents(ctx, batch)
	result := attribution.Outcome(err)
	if err == nil && ack.Dropped == 1 && ack.Accepted == 0 {
		result = "dropped"
	} else if err == nil && (ack.Accepted != 1 || ack.Dropped != 0) {
		result = "invalid_ack"
	}
	e.delivery(e.id, o.target, "dispatch_result", result)
	return ack, err
}
