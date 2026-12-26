package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"

	"path/filepath"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/testutil"
)

// Use the same command dispatcher and signal handling as the installed CLI.
func TestRecoveryCLIProcess(_ *testing.T) {
	if os.Getenv("IB_RECOVERY_CLI_CHILD") != "1" {
		return
	}
	os.Args = append([]string{"inferbraid"}, os.Args[3:]...)
	main()
}

func TestRecoveryCLIRestart(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ib-cli-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	write := func(name string, data []byte) string {
		if err := root.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path(name)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	command := func(args ...string) *testutil.ControlledProcess {
		cmd := testutil.NewControlledProcess(ctx, t, exe, append([]string{"-test.run=^TestRecoveryCLIProcess$", "--"}, args...)...)
		cmd.SetEnv(append(os.Environ(), "IB_RECOVERY_CLI_CHILD=1"))
		cmd.SetOutput(nil, os.Stderr)
		return cmd
	}
	cert := testutil.NewTestCertificates(t)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: cert.ClientTLSConfig(), DisableKeepAlives: true}}
	address := func() string {
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	admin, control := address(), address()
	dsn := "sqlite://" + path("target.db")
	serve := make([]string, 0, 25)
	serve = append(serve, "serve", "--mode", "cp", "--store", dsn, "--service-id", "fixture",
		"--release-group", "g", "--admin-listen", admin, "--control-listen", control,
		"--tls-ca", cert.CAPath, "--tls-cert", cert.ServerCertPath, "--tls-key", cert.ServerKeyPath,
		"--wrapping-key-file", write("wrap", bytes.Repeat([]byte{1}, 32)))
	request := func(method, addr, route string) int {
		req, err := http.NewRequestWithContext(ctx, method, "https://"+addr+route, bytes.NewBufferString(`{"subject":"synthetic"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return 0
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	run := func(args []string, want int, init bool) {
		t.Helper()
		cp := command(args...)
		if err := cp.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := cp.Stop(ctx); err != nil {
				t.Error(err)
			}
		}()
		var status int
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			status = request("GET", admin, "/readyz")
			if status != 0 {
				break
			}
		}
		if status != want || request("GET", control, "/healthz") != 200 {
			t.Fatalf("ready=%d want=%d or control liveness failed", status, want)
		}
		const key = "/admin/v1/namespaces/default/caller-keys/k1"
		if init {
			if code := request("PUT", admin, key); code != 200 {
				t.Fatalf("initial write=%d", code)
			}
		} else {
			if code := request("GET", admin, key); code != 200 {
				t.Fatalf("read=%d", code)
			}
			if want == 503 && (request("PUT", admin, key) != 503 || request("POST", control, "/internal/control-sync/v1/exchange") != 503) {
				t.Fatal("writes or sync not fenced")
			}
		}
		t.Logf("ready=%d live=200 bootstrap=%t", status, init)
	}
	run(serve, 200, true)
	// Preserve the stopped authority independently before reopening the CP.
	db, err := os.ReadFile(path("target.db"))
	if err != nil {
		t.Fatal(err)
	}
	source := write("source.dsn", []byte("sqlite://"+write("authority.db", db)))
	run(serve, 503, false)
	tool := []string{"recovery", "--source-file", source, "--release-group", "g", "--generation", "epoch-2", "--checkpoint", path("point"), "--tls-ca", cert.CAPath}
	checkpoint := command(append(tool, "--action", "checkpoint")...)
	if err := checkpoint.Start(); err != nil {
		t.Fatal(err)
	}
	if err := (<-checkpoint.Exited()).Err; err != nil {
		t.Fatal(err)
	}
	socket := path("s")
	witness := command(append(tool, "--action", "witness", "--socket", socket)...)
	if err := witness.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
	}
	serve = append(serve, "--recovery-generation", "epoch-2", "--recovery-socket", socket)
	run(serve, 200, false)
	if err := (<-witness.Exited()).Err; err != nil {
		t.Fatal(err)
	}
	run(serve, 503, false)
}
