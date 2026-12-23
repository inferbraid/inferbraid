package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

// TestPluginProcessesShareQuotaLeaseFix runs two real example binaries with independent
// sockets against one isolated Redis. Discarding the first response simulates
// a caller with an unknown ack, and renewal/release must be visible across
// processes.
func TestPluginProcessesShareQuotaLeaseFix(t *testing.T) {
	if testing.Short() {
		t.Skip("requires local Redis and Go build")
	}
	redis, _ := startIsolatedRedis(t)
	dir, err := os.MkdirTemp("/tmp", "ib-rrl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	binary := filepath.Join(dir, "limiter")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	start := func(name string, ttl int) pluginv1.L1Client {
		t.Helper()
		sock := filepath.Join(dir, name+".sock")
		configPath := filepath.Join(dir, name+".json")
		cfg := fmt.Sprintf(`{"redis":%q,"namespace":"default","maxRpm":3,"maxConcurrent":1,"leaseTtlMs":%d}`, redis.addr, ttl)
		if err := os.WriteFile(configPath, []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "--socket", sock, "--config", configPath)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return pluginv1.NewL1Client(conn)
	}
	a, b := start("one", 90000), start("two", 100)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request := func(client pluginv1.L1Client, key string) *pluginv1.AdmitResponse {
		t.Helper()
		got, err := client.RequestAdmit(ctx, &pluginv1.AdmitRequest{
			IdempotencyKey: key, Subject: &pluginv1.Subject{Id: "alice", AuthDomain: "issuer"},
			Call: &pluginv1.CallContext{Mode: "live"},
		}, grpc.WaitForReady(true))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	original := request(a, "one")
	replay := request(b, "one")
	if original.GetLease() == nil || original.GetLease().GetId() != replay.GetLease().GetId() {
		t.Fatal("replay did not recover the active lease")
	}
	if got := request(b, "two"); got.GetRejectCode() != "concurrent_exceeded" {
		t.Fatal(got)
	}
	if renewed, err := b.RenewLease(ctx, &pluginv1.LeaseRequest{Lease: replay.GetLease()}); err != nil {
		t.Fatal(err)
	} else if replay.GetLease().GetExpiresUnixMs() < original.GetLease().GetExpiresUnixMs() || renewed.GetLease().GetExpiresUnixMs() < original.GetLease().GetExpiresUnixMs() {
		t.Fatal("short-TTL process reduced the original expiry")
	}
	time.Sleep(200 * time.Millisecond)
	if got := request(a, "two"); got.GetRejectCode() != "concurrent_exceeded" {
		t.Fatal("lost long lease after short TTL", got)
	}
	if _, err := a.ReleaseLease(ctx, &pluginv1.LeaseRequest{Lease: original.GetLease()}); err != nil {
		t.Fatal(err)
	}
	second := request(a, "two")
	if second.GetLease() == nil {
		t.Fatal("release not visible across processes")
	}
	// Duplicate release from the other process must not decrement the next lease.
	if _, err := b.OnFinish(ctx, &pluginv1.FinishRequest{Lease: replay.GetLease(), Reason: "canceled"}); err != nil {
		t.Fatal(err)
	}
	if got := request(b, "three"); got.GetRejectCode() != "concurrent_exceeded" {
		t.Fatalf("duplicate release stole the next slot: %v", got)
	}
	if _, err := b.OnFinish(ctx, &pluginv1.FinishRequest{Lease: second.GetLease(), Reason: "canceled"}); err != nil {
		t.Fatal(err)
	}
	if got := request(b, "three"); got.GetLease() == nil {
		t.Fatal("second release not visible across processes")
	}
	if got := request(a, "four"); got.GetRejectCode() != "rpm_exceeded" {
		t.Fatalf("RPM quota not enforced across processes: %v", got)
	}
}
