package testutil

import (
	"sync"
	"time"
)

// Clock is the time source used by lease and freshness test subjects.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
	NewTimer(time.Duration) Timer
}

// Timer is the minimal timer contract needed by deterministic tests.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(time.Duration) bool
}

// VirtualClock advances only when instructed by a test.
type VirtualClock struct {
	mu     sync.Mutex
	now    time.Time
	nextID uint64
	timers map[uint64]*virtualTimer
}

// NewVirtualClock creates a virtual clock at start.
func NewVirtualClock(start time.Time) *VirtualClock {
	return &VirtualClock{now: start, timers: make(map[uint64]*virtualTimer)}
}

// Now returns the current virtual time.
func (c *VirtualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// After returns a channel that fires after virtual time advances by duration.
func (c *VirtualClock) After(duration time.Duration) <-chan time.Time {
	return c.NewTimer(duration).C()
}

// NewTimer creates an active virtual timer.
func (c *VirtualClock) NewTimer(duration time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	timer := &virtualTimer{
		clock:    c,
		id:       c.nextID,
		deadline: c.now.Add(duration),
		channel:  make(chan time.Time, 1),
		active:   true,
	}
	c.timers[timer.id] = timer
	return timer
}

// Advance moves time forward and synchronously fires due timers.
func (c *VirtualClock) Advance(duration time.Duration) {
	if duration < 0 {
		panic("testutil: virtual clock cannot move backwards")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(duration)
	for id, timer := range c.timers {
		if !timer.active || timer.deadline.After(c.now) {
			continue
		}
		timer.active = false
		delete(c.timers, id)
		timer.channel <- timer.deadline
	}
}

type virtualTimer struct {
	clock    *VirtualClock
	id       uint64
	deadline time.Time
	channel  chan time.Time
	active   bool
}

func (t *virtualTimer) C() <-chan time.Time { return t.channel }

func (t *virtualTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	wasActive := t.active
	t.active = false
	delete(t.clock.timers, t.id)
	return wasActive
}

func (t *virtualTimer) Reset(duration time.Duration) bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	wasActive := t.active
	t.deadline = t.clock.now.Add(duration)
	t.active = true
	for {
		select {
		case <-t.channel:
		default:
			t.clock.timers[t.id] = t
			return wasActive
		}
	}
}
