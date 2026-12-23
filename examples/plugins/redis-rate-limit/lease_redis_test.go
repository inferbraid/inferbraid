package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

// isolatedRedis starts a disposable, loopback-only Redis server on a free port.
func startIsolatedRedis(t *testing.T) (redisBackend, func()) {
	t.Helper()
	path, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("redis-server not installed")
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), path, "--bind", "127.0.0.1", "--port", port, "--dir", t.TempDir(), "--save", "", "--appendonly", "no")
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(stop)
	deadline := time.Now().Add(4 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return redisBackend{addr}, stop
}

// TestRedisOutageFailsClosed ensures a store outage never falls open to admit.
func TestRedisOutageFailsClosed(t *testing.T) {
	store, stop := startIsolatedRedis(t)
	a, _ := newLeasePair(t, store, 10, 1, 900)
	if _, err := admit(a, "before-outage", "alice"); err != nil {
		t.Fatal(err)
	}
	stop()
	resp, err := admit(a, "during-outage", "alice")
	if status.Code(err) != codes.Unavailable || resp.GetLease() != nil {
		t.Fatalf("outage must fail closed: %v, %v", resp, err)
	}
}

func TestRedisMountAndSubjectIsolation(t *testing.T) {
	store, _ := startIsolatedRedis(t)
	a, b := newLeasePair(t, store, 10, 1, 900)
	if _, err := admit(a, "same-key", "alice"); err != nil {
		t.Fatal(err)
	}
	if got := admitMust(t, b, "same-key", "alice"); got.GetLease() == nil {
		t.Fatalf("replay must recover the active lease: %v", got)
	}
	if got := admitMust(t, b, "other-key", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
		t.Fatalf("shared subject/namespace must share quota: %v", got)
	}
	other := *a
	other.cfg.Namespace = "other-namespace"
	if got, err := admit(&other, "same-key", "alice"); err != nil || got.GetLease() == nil {
		t.Fatalf("namespace must be isolated: %v, %v", got, err)
	}
	otherSubject := *a
	if got, err := admit(&otherSubject, "same-key", "bob"); err != nil || got.GetLease() == nil {
		t.Fatalf("subject must be isolated: %v, %v", got, err)
	}
}

func TestRedisContextCancellation(t *testing.T) {
	store, _ := startIsolatedRedis(t)
	a, _ := newLeasePair(t, store, 10, 1, 900)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.RequestAdmit(ctx, &pluginv1.AdmitRequest{
		IdempotencyKey: "canceled", Subject: &pluginv1.Subject{Id: "alice"},
		Call: &pluginv1.CallContext{Mode: "live"},
	})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("canceled admission must not succeed: %v", err)
	}
}

// TestRedisOwnerTTLTracksEffectiveLease verifies that a short-TTL instance
// replaying a longer lease synchronizes the owner key's TTL atomically.
func TestRedisOwnerTTLTracksEffectiveLease(t *testing.T) {
	store, _ := startIsolatedRedis(t)
	a, b := newLeasePair(t, store, 100, 1, 3000)
	b.cfg.LeaseTTLMS = 100
	first := admitMust(t, a, "A", "alice").GetLease()
	replay := admitMust(t, b, "A", "alice").GetLease()
	if replay.GetId() != first.GetId() {
		t.Fatal("replay changed lease identity")
	}
	op := operation{resource: first.GetResourceId(), key: fmt.Sprintf("%x", sha256.Sum256([]byte(first.GetIdempotencyKey())))}
	ownerKey := "inferbraid:quota:{" + op.resource + "}:" + op.key
	ttl := redisPTTL(t, store.addr, ownerKey)
	if ttl < 2400 || ttl > 3000 {
		t.Fatalf("owner TTL=%dms, want ~3000ms", ttl)
	}
}

func redisPTTL(t *testing.T, addr, key string) int64 {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "*2\r\n$4\r\nPTTL\r\n$%d\r\n%s\r\n", len(key), key)
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	value, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, ":")), 10, 64)
	if err != nil {
		t.Fatalf("PTTL reply %q: %v", line, err)
	}
	return value
}
