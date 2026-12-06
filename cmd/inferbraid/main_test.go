package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimeLimitFlagsPopulateServeLimits(t *testing.T) {
	t.Parallel()

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var limits runtimeLimits
	addRuntimeLimitFlags(fs, &limits)

	err := fs.Parse([]string{
		"--connect-timeout=3s",
		"--first-content-timeout=11s",
		"--stream-idle-timeout=13s",
		"--request-timeout=17s",
		"--max-concurrent=23",
	})
	if err != nil {
		t.Fatal(err)
	}
	if limits.connectTimeout != 3*time.Second ||
		limits.firstContentTimeout != 11*time.Second ||
		limits.streamIdleTimeout != 13*time.Second ||
		limits.requestTimeout != 17*time.Second ||
		limits.maxConcurrent != 23 {
		t.Fatalf("limits = %#v", limits)
	}
}

func TestOperatorTokenFileRejectsSharedBearer(t *testing.T) {
	dir := t.TempDir()
	adminPath := filepath.Join(dir, "admin.token")
	operatorPath := filepath.Join(dir, "operator.token")
	if err := os.WriteFile(adminPath, []byte("fake-admin-file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, token, wantError string
	}{
		{"development", "test-token", "development admin token"},
		{"configured", "fake-admin-file-token", "distinct from the admin token"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(operatorPath, []byte(" "+tt.token+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := runServe([]string{
				"--mode=cp", "--admin-token-file=" + adminPath, "--operator-token-file=" + operatorPath,
			})
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("runServe error = %v, want %q", err, tt.wantError)
			}
			if strings.Contains(err.Error(), tt.token) {
				t.Fatal("startup error leaked the token")
			}
		})
	}
}

func TestMergedAdminRequiresExplicitNetworkConfiguration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.token")
	if err := os.WriteFile(path, []byte("fixture-admin-file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, "sqlite"},
		{"local IPv6", []string{"--admin-listen=[::1]:9090"}, "sqlite"},
		{"wildcard without opt-in", []string{"--admin-listen=:9090"}, "non-loopback"},
		{"custom token alone", []string{"--admin-listen=0.0.0.0:9090", "--admin-token=fixture-custom-token"}, "non-loopback"},
		{"production token requires a file off loopback", []string{"--admin-listen=:9090", "--production", "--admin-token=fixture-custom-token"}, "non-loopback"},
		{"Docker production", []string{"--admin-listen=:9090", "--production", "--admin-token-file=" + path}, "sqlite"},
		{"explicit local fixture", []string{"--admin-listen=:9090", "--allow-insecure-admin"}, "sqlite"},
		{"conflicting options", []string{"--production", "--allow-insecure-admin", "--admin-token-file=" + path}, "cannot be combined"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// An empty SQLite path proves validation ran before any
			// listeners started without binding a non-loopback test socket.
			err := runServe(append([]string{"--store=sqlite://"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("runServe error = %v, want %q", err, tt.want)
			}
		})
	}
}
