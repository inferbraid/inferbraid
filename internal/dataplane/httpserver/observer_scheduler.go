package httpserver

import (
	"context"
	"strings"

	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Static shares guarantee progress even if every other target ignores cancellation.
// Charge the maximum bounded input (16 strings, failure JSON and correlation
// IDs) per slot, independent of plugin allocations and pinned plan size.
const (
	mountTargets      = 12
	hostTargets       = 4
	laneWorkers       = 4
	laneQueue         = (256<<10)/observerSlotBytes - laneWorkers
	observerSlotBytes = 8 << 10
)

type observerJob struct {
	observer    plugin.Observer
	hostSubject string // Per delivery, never shared by the lane or entry mounts.
	event       observerEvent
	id          string
	release     func()
	next        *observerJob
}

// Versions share a mount's quota. Each job retains its exact implementation.
type observerLane struct {
	workers, queued int
	head, tail      *observerJob
}

func (d *observerDelivery) enqueue(pin *plan.PinnedPlan, target observerTarget, event observerEvent, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	lane := d.lanes[target.id]
	host := strings.HasPrefix(target.id, "host/")
	if len(target.id) > maxObserverTextBytes+len("mount/") ||
		(lane == nil && ((host && d.hosts >= hostTargets) || (!host && len(d.lanes)-d.hosts >= mountTargets))) ||
		(lane != nil && lane.queued >= laneQueue) {
		d.dropped.Add(1)
		return
	}
	release := pin.RetainRuntime()
	if release == nil {
		d.dropped.Add(1)
		return
	}
	if lane == nil {
		if d.lanes == nil {
			d.lanes = make(map[string]*observerLane)
		}
		if len(d.lanes) == 0 {
			d.idle = make(chan struct{})
		}
		lane = &observerLane{}
		d.lanes[target.id] = lane
		if host {
			d.hosts++
		}
	}
	job := &observerJob{observer: target.Observer, event: event, id: id, release: release}
	if host {
		job.hostSubject = target.hostSubject
	}
	if lane.workers < laneWorkers {
		lane.workers++
		go d.runLane(target.id, lane, job)
		return
	}
	if lane.tail == nil {
		lane.head = job
	} else {
		lane.tail.next = job
	}
	lane.tail = job
	lane.queued++
}

func (d *observerDelivery) runLane(key string, lane *observerLane, job *observerJob) {
	for job != nil {
		d.consume(job)
		job.release()
		d.mu.Lock()
		job = lane.head
		if job != nil {
			lane.head = job.next
			job.next = nil
			lane.queued--
			if lane.head == nil {
				lane.tail = nil
			}
		} else {
			lane.workers--
			if lane.workers == 0 {
				delete(d.lanes, key)
				if strings.HasPrefix(key, "host/") {
					d.hosts--
				}
				if len(d.lanes) == 0 {
					close(d.idle)
					d.idle = nil
				}
			}
		}
		d.mu.Unlock()
	}
}

func (d *observerDelivery) consume(job *observerJob) {
	ctx, cancel := context.WithTimeout(context.Background(), observerTimeout)
	defer cancel()
	event := job.event
	ctx = plugin.WithCall(ctx, plugin.CallContext{RequestID: event.requestID, AttemptID: event.attemptID, Mode: plugin.CallModeLive})
	projected := event.project(job.id)
	if job.hostSubject != "" {
		projected.Payload["subject"] = job.hostSubject
	}
	batch := plugin.EventBatch{Events: []plugin.Event{projected}}
	ack, err := job.observer.ConsumeEvents(ctx, batch)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	d.recordAck(ack, 1, err)
}
