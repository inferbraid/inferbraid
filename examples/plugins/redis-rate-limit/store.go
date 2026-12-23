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
// (resource, idempotency key) pair. It returns the active lease ID and its
// effective expiry in Unix milliseconds, or one of "expired", "released",
// "rpm_exceeded", "concurrent_exceeded" with expires = 0.
//
// Replays and renewals never shorten an existing lease expiry, and the owner
// key's TTL is synchronized with the stored expiry so a short-TTL instance
// cannot drop a longer lease owned by another instance.
type backend interface {
	apply(context.Context, operation) (string, int64, error)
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

func (m *memoryBackend) apply(ctx context.Context, op operation) (string, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", 0, err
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
		return "released", 0, nil
	}
	if op.action == "renew" && current.id != op.id {
		return "expired", 0, nil
	}
	if !ok {
		if w.rpm >= op.cfg.MaxRPM {
			return "rpm_exceeded", 0, nil
		}
		if len(w.active) >= op.cfg.MaxConcurrent {
			return "concurrent_exceeded", 0, nil
		}
		w.rpm++
		current.id = op.id
	}
	expires := now + op.cfg.LeaseTTLMS
	if ok && current.expires > expires {
		expires = current.expires
	}
	current.expires = expires
	w.active[op.key] = current
	return current.id, expires, nil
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
local score=id and redis.call('ZSCORE',active,id) or nil
if id and not score then id=nil end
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
  score=nil
end
local expires=now+ttl
if score and tonumber(score)>expires then expires=tonumber(score) end
local remaining=expires-now
redis.call('ZADD',active,expires,id)
if redis.call('PTTL',active)<remaining then redis.call('PEXPIRE',active,remaining) end
redis.call('SET',owner,id,'PX',remaining)
redis.call('SET',KEYS[4],policy,'PX',math.max(redis.call('PTTL',active),redis.call('PTTL',rpm),1))
return redis.status_reply(id..'@'..expires)
`

type redisBackend struct{ addr string }

func (r redisBackend) apply(ctx context.Context, op operation) (string, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", r.addr)
	if err != nil {
		return "", 0, err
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
		return "", 0, err
	}
	line, err := bufio.NewReader(conn).ReadSlice('\n')
	if err != nil {
		return "", 0, err
	}
	if !bytes.HasPrefix(line, []byte("+")) || !bytes.HasSuffix(line, []byte("\r\n")) {
		return "", 0, errors.New("unexpected quota reply")
	}
	value := string(line[1 : len(line)-2])
	switch value {
	case "expired", "released", "rpm_exceeded", "concurrent_exceeded":
		return value, 0, nil
	default:
		id, expiresStr, ok := strings.Cut(value, "@")
		if !ok || !strings.HasPrefix(id, "rrl-") {
			return "", 0, errors.New("invalid lease ID")
		}
		expires, err := strconv.ParseInt(expiresStr, 10, 64)
		if err != nil {
			return "", 0, errors.New("invalid lease expiry")
		}
		return id, expires, nil
	}
}
