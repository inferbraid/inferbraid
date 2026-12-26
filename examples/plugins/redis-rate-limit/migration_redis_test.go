package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

// TestRedisMigrationWindow exercises the operator's waiting rule with two
// sequential instances of the same build. No gateway or legacy writer runs.
func TestRedisMigrationWindow(t *testing.T) {
	if os.Getenv("INFERBRAID_TEST_REDIS_MIGRATION") != "1" {
		t.Skip("set INFERBRAID_TEST_REDIS_MIGRATION=1 for the real 60-second window")
	}
	for _, tool := range []string{"redis-server", "redis-cli"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal(err)
		}
	}
	store, _ := startIsolatedRedis(t)
	host, port, err := net.SplitHostPort(store.addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected disposable loopback Redis")
	}
	read := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		switch args[0] {
		case "INFO", "DBSIZE", "GET", "ZCARD", "ZSCORE", "EXISTS", "ZRANGE":
		default:
			t.Fatalf("invalid Redis inspection command %q", args[0])
		}
		// #nosec G204 -- Test-owned loopback endpoint and read-only operations, no shell.
		cmd := exec.CommandContext(ctx, "redis-cli", append([]string{"-h", host, "-p", port, "--raw", "-e"}, args...)...)
		cmd.Env = []string{"LC_ALL=C"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Redis %s: %v %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	expect := func(want string, args ...string) {
		t.Helper()
		if got := read(args...); got != want {
			t.Fatalf("%s=%q, want %q", args[0], got, want)
		}
	}
	evals := func(want int) {
		t.Helper()
		m := regexp.MustCompile(`(?m)^cmdstat_eval:calls=(\d+),`).FindStringSubmatch(read("INFO", "commandstats"))
		if len(m) != 2 || m[1] != strconv.Itoa(want) {
			t.Fatalf("Redis EVAL count %v, want %d", m, want)
		}
	}
	expect("0", "DBSIZE")
	dir, err := os.MkdirTemp("/tmp", "ib-drain-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	binary := filepath.Join(dir, "limiter")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	const ttl = 8 * time.Second
	cfg := fmt.Sprintf(`{"redis":%q,"namespace":"migration","maxRpm":2,"maxConcurrent":2,"leaseTtlMs":%d}`, store.addr, ttl.Milliseconds())
	configPath := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func(name string) (pluginv1.L1Client, func()) {
		t.Helper()
		socket := filepath.Join(dir, name+".sock")
		cmd := exec.CommandContext(t.Context(), binary, "--socket", socket, "--config", configPath)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stop := sync.OnceFunc(func() {
			_ = cmd.Process.Signal(os.Interrupt)
			if err := cmd.Wait(); err != nil {
				t.Errorf("stop %s: %v", name, err)
			}
		})
		t.Cleanup(stop)
		conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return pluginv1.NewL1Client(conn), stop
	}
	admitOne := func(client pluginv1.L1Client, key string) *pluginv1.Lease {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		res, err := client.RequestAdmit(ctx, &pluginv1.AdmitRequest{IdempotencyKey: key, Subject: &pluginv1.Subject{Id: "fixture", AuthDomain: "drill"}, Call: &pluginv1.CallContext{Mode: "live"}}, grpc.WaitForReady(true))
		if err != nil || res.GetLease().GetId() == "" || res.GetRejected() {
			t.Fatalf("admit %s: %v %v", key, err, res)
		}
		return res.GetLease()
	}
	outgoing, stop := start("outgoing")
	held := admitOne(outgoing, "held")
	first := time.Now()
	prefix := "inferbraid:quota:{" + held.GetResourceId() + "}:"
	active, rpm, policy := prefix+"active", prefix+"rpm", prefix+"policy"
	owner := func(l *pluginv1.Lease) string {
		return fmt.Sprintf("%s%x", prefix, sha256.Sum256([]byte(l.GetIdempotencyKey())))
	}
	expect("1", "GET", rpm)
	time.Sleep(3 * time.Second)
	orphan := admitOne(outgoing, "unclaimed")
	last := time.Now() // Conservative bound after the last successful response.
	expect("2", "GET", rpm)
	expect("2", "ZCARD", active)
	expect(orphan.GetId(), "GET", owner(orphan))
	expect(fmt.Sprint(orphan.GetExpiresUnixMs()), "ZSCORE", active, orphan.GetId())
	evals(2)

	// The operator stops sending new work. Only cleanup and renewal remain.
	renewed, err := outgoing.RenewLease(t.Context(), &pluginv1.LeaseRequest{Lease: held})
	if err != nil || renewed.GetLease().GetId() != held.GetId() || renewed.GetLease().GetExpiresUnixMs() <= held.GetExpiresUnixMs() {
		t.Fatalf("renewal failed: %v", err)
	}
	time.Sleep(time.Until(first.Add(ttl + 250*time.Millisecond)))
	expect(held.GetId(), "GET", owner(held))
	expect(fmt.Sprint(renewed.GetLease().GetExpiresUnixMs()), "ZSCORE", active, held.GetId())
	if _, err := outgoing.ReleaseLease(t.Context(), &pluginv1.LeaseRequest{Lease: held}); err != nil {
		t.Fatal(err)
	}
	expect("0", "EXISTS", owner(held))
	expect(orphan.GetId(), "ZRANGE", active, "0", "-1")
	expect("2", "GET", rpm)
	evals(4)
	t.Logf("outgoing admits=2 renew=1 release=1 remaining=1 RPM=2 PTTL=%dms", redisPTTL(t, store.addr, rpm))

	// No Redis writes from the fixture. Let the unclaimed lease expire.
	time.Sleep(time.Until(last.Add(ttl + time.Second)))
	expect("0", "EXISTS", active, owner(held), owner(orphan))
	expect("2", "GET", rpm)
	expect("2:2", "GET", policy)
	stop()
	evals(4)
	t.Logf("outgoing stopped, leases=0 RPM=2 PTTL=%dms", redisPTTL(t, store.addr, rpm))

	// A fixed window starts at the FIRST admission. Even an empty database
	// is insufficient until a full minute has passed since the LAST one.
	canSwitch := func() bool {
		empty := read("EXISTS", active, owner(held), owner(orphan), rpm, policy) == "0" && read("DBSIZE") == "0"
		return empty && time.Since(last) >= time.Minute
	}
	if canSwitch() {
		t.Fatal("switch with live RPM")
	}
	time.Sleep(time.Until(first.Add(time.Minute + 500*time.Millisecond)))
	if canSwitch() || time.Since(last) >= time.Minute {
		t.Fatal("missed the empty-but-too-early checkpoint")
	}
	expect("0", "DBSIZE")
	evals(4)
	t.Logf("empty keyspace after %s since last admission, switch withheld", time.Since(last))
	time.Sleep(time.Until(last.Add(time.Minute + 100*time.Millisecond)))
	if !canSwitch() {
		t.Fatal("window or occupancy still active")
	}
	evals(4)
	t.Logf("switch after %s since last admission, keys=0 EVAL=4", time.Since(last))
	incoming, stopIncoming := start("incoming")
	next := admitOne(incoming, "new")
	if next.GetResourceId() != held.GetResourceId() {
		t.Fatal("successor used a different quota bucket")
	}
	expect(next.GetId(), "GET", owner(next))
	expect(next.GetId(), "ZRANGE", active, "0", "-1")
	expect("1", "GET", rpm)
	if _, err := incoming.OnFinish(t.Context(), &pluginv1.FinishRequest{Lease: next, Reason: "completed"}); err != nil {
		t.Fatal(err)
	}
	expect("0", "EXISTS", active, owner(next))
	expect("1", "GET", rpm)
	evals(6)
	stopIncoming()
	t.Log("incoming admits=1 finish=1 leases=0 RPM=1 total EVAL=6")
}
