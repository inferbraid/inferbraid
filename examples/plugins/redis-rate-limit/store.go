package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

type operation struct {
	action, resource, id, key string
	cfg                       config
}

// backend atomically coordinates admission, renewal and release for one
// (resource, idempotency key) pair. It returns the active lease ID, or one of
// "expired", "released", "rpm_exceeded", "concurrent_exceeded".
type backend interface {
	apply(context.Context, operation) (string, error)
}

type activeLease struct {
	id      string
	expires int64
}

type window struct {
	start  int64
	rpm    int
	active map[string]activeLease
}

type memoryBackend struct {
	mu      sync.Mutex
	windows map[string]*window
}

func newMemoryBackend() *memoryBackend { return &memoryBackend{windows: map[string]*window{}} }

func (m *memoryBackend) apply(ctx context.Context, op operation) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := time.Now().UnixMilli()
	w := m.windows[op.resource]
	if w == nil {
		w = &window{active: map[string]activeLease{}}
		m.windows[op.resource] = w
	}
	if now-w.start >= 60000 {
		w.start = now
		w.rpm = 0
	}
	for key, lease := range w.active {
		if lease.expires <= now {
			delete(w.active, key)
		}
	}
	current, ok := w.active[op.key]
	if op.action == "release" {
		if current.id == op.id {
			delete(w.active, op.key)
		}
		return "released", nil
	}
	if op.action == "renew" && current.id != op.id {
		return "expired", nil
	}
	if !ok {
		if w.rpm >= op.cfg.MaxRPM {
			return "rpm_exceeded", nil
		}
		if len(w.active) >= op.cfg.MaxConcurrent {
			return "concurrent_exceeded", nil
		}
		w.rpm++
		current.id = op.id
	}
	current.expires = now + op.cfg.LeaseTTLMS
	w.active[op.key] = current
	return current.id, nil
}

// One atomic script owns the subject window, expiry queue and request identity.
// Redis time determines expiry. An old release cannot remove a replacement lease.
const transition = `
local t=redis.call('TIME')
local now=tonumber(t[1])*1000+math.floor(tonumber(t[2])/1000)
local ttl=tonumber(ARGV[3])
local active,rpm,owner=KEYS[1],KEYS[2],KEYS[3]
redis.call('ZREMRANGEBYSCORE',active,'-inf',now)
local id=redis.call('GET',owner)
if id and not redis.call('ZSCORE',active,id) then id=nil end
if ARGV[1]=='release' then
  if id==ARGV[2] then redis.call('ZREM',active,id) redis.call('DEL',owner) end
  return redis.status_reply('released')
end
if ARGV[1]=='renew' and id~=ARGV[2] then return redis.status_reply('expired') end
local policy=ARGV[4]..':'..ARGV[5]
local existing=redis.call('GET',KEYS[4])
if existing and existing~=policy then return redis.error_reply('inconsistent quota policy') end
if not id then
  if tonumber(redis.call('GET',rpm) or '0')>=tonumber(ARGV[4]) then return redis.status_reply('rpm_exceeded') end
  if redis.call('ZCARD',active)>=tonumber(ARGV[5]) then return redis.status_reply('concurrent_exceeded') end
  if redis.call('INCR',rpm)==1 then redis.call('PEXPIRE',rpm,60000) end
  id=ARGV[2]
end
redis.call('ZADD',active,now+ttl,id)
if redis.call('PTTL',active)<ttl then redis.call('PEXPIRE',active,ttl) end
redis.call('SET',owner,id,'PX',ttl)
redis.call('SET',KEYS[4],policy,'PX',math.max(redis.call('PTTL',active),redis.call('PTTL',rpm),1))
return redis.status_reply(id)
`

type redisBackend struct{ addr string }

func (r redisBackend) apply(ctx context.Context, op operation) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", r.addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	prefix := "inferbraid:quota:{" + op.resource + "}:"
	args := []string{"EVAL", transition, "4", prefix + "active", prefix + "rpm", prefix + op.key, prefix + "policy", op.action, op.id, strconv.FormatInt(op.cfg.LeaseTTLMS, 10), strconv.Itoa(op.cfg.MaxRPM), strconv.Itoa(op.cfg.MaxConcurrent)}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&buf, "$%d\r\n%s\r\n", len(arg), arg)
	}
	if _, err := buf.WriteTo(conn); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(conn).ReadSlice('\n')
	if err != nil {
		return "", err
	}
	if !bytes.HasPrefix(line, []byte("+")) || !bytes.HasSuffix(line, []byte("\r\n")) {
		return "", errors.New("unexpected quota reply")
	}
	value := string(line[1 : len(line)-2])
	switch value {
	case "expired", "released", "rpm_exceeded", "concurrent_exceeded":
		return value, nil
	default:
		if !strings.HasPrefix(value, "rrl-") {
			return "", errors.New("invalid lease ID")
		}
		return value, nil
	}
}
