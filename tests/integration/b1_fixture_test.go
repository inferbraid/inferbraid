package integration_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func b1Await(t *testing.T, ok func() bool) {
	t.Helper()
	end := time.Now().Add(6 * time.Second)
	for !ok() {
		if time.Now().After(end) {
			t.Fatal("fixture condition timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func b1Run(t *testing.T, program string, args ...string) {
	cmd := exec.CommandContext(t.Context(), program, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
}

func b1Plugins(t *testing.T, addr string, missing bool) (catalog string, startSecond func()) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "addr", []byte(addr))
	t.Setenv("IB_QUOTA_PROBE", dir)
	b1Run(t, "/fixture/probe", "-test.run=^TestGatewayProbe$")
	ready := func(name string) {
		b1Await(t, func() bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil })
	}
	ready("quota.sock")
	var entries []map[string]any
	add := func(name, v, id, category, stage, socket string) {
		entries = append(entries, map[string]any{"name": name, "version": v, "implementationId": id, "category": category, "stages": []string{stage}, "socket": filepath.Join(dir, socket)})
	}
	add("rrl", "v1", "example/rrl/v1", "l1", "RequestAdmit", "quota.sock")
	for _, v := range []string{"1", "2"} {
		add("stream-score", "v"+v, "example/stream-score/"+v, "l2", "Score", "score"+v+".sock")
	}
	start := func(v string) {
		name := "score" + v + ".sock"
		b1Run(t, "/fixture/scorer-"+v, "-socket", filepath.Join(dir, name))
		ready(name)
	}
	start("1")
	if !missing {
		start("2")
	}
	raw, err := b1Catalog(entries)
	if err != nil {
		t.Fatal(err)
	}
	return writeFixture(t, dir, "catalog.json", raw), func() { start("2") }
}

// The host fixture owns the schema and exact mount scopes independently
// of the process listening at each socket.
func b1Catalog(entries []map[string]any) ([]byte, error) {
	for _, e := range entries {
		var properties string
		switch e["implementationId"] {
		case "example/rrl/v1":
			properties = `"namespace":{"type":"string","enum":["default"]},"maxRpm":{"type":"integer","minimum":1},"maxConcurrent":{"type":"integer","minimum":1},"leaseTtlMs":{"type":"integer","minimum":1}`
		case "example/stream-score/1", "example/stream-score/2":
			properties = `"preferredId":{"type":"string","enum":["a","b"]},"weight":{"type":"integer","minimum":1}`
		default:
			continue
		}
		e["configSchema"] = json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + properties + `}}`)
		e["sensitivePolicy"] = "deny"
		stages := e["stages"].([]string)
		scopes := make([]registry.MountScope, 0, len(stages))
		for _, stage := range stages {
			resource, prefix := "pool/pool-a", "pool-a-"
			if e["category"] == "l1" {
				resource, prefix = "route/chat/mock-gpt", "route-mock-gpt-"
			}
			scopes = append(scopes, registry.MountScope{Namespace: "default", ReleaseGroup: integrationGroup, Resource: resource, Stage: stage, MountID: prefix + strings.ToLower(stage)})
		}
		e["configScopes"] = scopes
	}
	return json.Marshal(entries)
}

type b1Redis struct {
	port    string
	monitor net.Conn
}

type b1Lease struct {
	subject, key, id string
	expiry           int64
}

func b1Watch(t *testing.T, addr string) *b1Redis {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(80 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, "MONITOR\r\n"); err != nil {
		t.Fatal(err)
	}
	var ok [5]byte
	if _, err := io.ReadFull(c, ok[:]); err != nil || string(ok[:]) != "+OK\r\n" {
		t.Fatal("Redis monitor unavailable")
	}
	return &b1Redis{port, c}
}

func (r *b1Redis) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "redis-cli", append([]string{"-p", r.port, "--raw", "-e"}, args...)...).CombinedOutput() //nolint:gosec // Dedicated loopback Redis and fixture-owned commands only.
	if err != nil {
		t.Fatalf("redis-cli: %v %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *b1Redis) held(t *testing.T, subject string) b1Lease {
	t.Helper()
	identity, err := json.Marshal([3]string{"default", "api-key", subject})
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("inferbraid:quota:{%x}:active", sha256.Sum256(identity))
	// Reject a stale score even if the Redis key itself has not expired yet.
	const active = `local now=redis.call("TIME")
 return redis.call("ZRANGEBYSCORE",KEYS[1],"("..(now[1]*1000+math.floor(now[2]/1000)),"+inf","WITHSCORES")`
	fields := strings.Fields(r.run(t, "EVAL_RO", active, "1", key))
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "rrl-") {
		t.Fatalf("expected one live lease for %s, got %v", subject, fields)
	}
	expiry, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return b1Lease{subject, key, fields[0], expiry}
}

func (r *b1Redis) waitRenew(t *testing.T, prev b1Lease) b1Lease {
	t.Helper()
	var next b1Lease
	b1Await(t, func() bool {
		next = r.held(t, prev.subject)
		if next.id != prev.id {
			t.Fatal("lease replaced")
		}
		return next.expiry > prev.expiry
	})
	return next
}

// The limiter checks owner and live score atomically before ZREM. OnFinish
// repeats the release script but must not remove the same member again.
func (r *b1Redis) checkRemovals(t *testing.T, leases ...b1Lease) {
	t.Helper()
	r.checkRemovalCounts(t, "", leases...)
}

// An orphaned active score expires naturally after Redis loses the owner key.
func (r *b1Redis) checkRemovalCounts(t *testing.T, natural string, leases ...b1Lease) {
	t.Helper()
	r.run(t, "ECHO", "quota-end")
	scanner := bufio.NewScanner(r.monitor)
	counts := map[string]int{}
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasSuffix(line, `] "ECHO" "quota-end"`) {
			for _, lease := range leases {
				if r.run(t, "ZCARD", lease.key) != "0" {
					t.Fatal("active lease after finish")
				}
				want := 1
				if lease.id == natural {
					want = 0
				}
				t.Logf("lease=%s Redis removals=%d", lease.id, counts[lease.id])
				if counts[lease.id] != want {
					t.Fatalf("actual removals for %s: %d", lease.subject, counts[lease.id])
				}
			}
			return
		}
		for _, lease := range leases {
			if strings.HasSuffix(line, fmt.Sprintf(` lua] "ZREM" %q %q`, lease.key, lease.id)) {
				counts[lease.id]++
			}
		}
	}
	t.Fatalf("incomplete Redis trace: %v", scanner.Err())
}
