//go:build linux || darwin

package plugins_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func TestExampleSocketOwnership(t *testing.T) {
	for _, name := range []string{"redis-rate-limit", "usage-exporter"} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "ib-sock-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			binary := filepath.Join(dir, name)
			if os.Getenv("IB_SOCKET_TEST_PREBUILT") == "1" {
				self, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				binary = filepath.Join(filepath.Dir(self), name)
			} else {
				build := exec.CommandContext(t.Context(), "go", "install", ".")
				build.Env = append(os.Environ(), "GOBIN="+dir)
				build.Dir = filepath.Join("..", "..", "..", "examples", "plugins", name)
				if out, err := build.CombinedOutput(); err != nil {
					t.Fatalf("build: %s %v", out, err)
				}
			}
			reject := func(path string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, binary, "--socket", path) //nolint:gosec // local test binary
				out, err := cmd.CombinedOutput()
				if err == nil || ctx.Err() != nil || !bytes.Contains(out, []byte("listen:")) {
					t.Fatalf("expected bind rejection for %s: %v %s", path, err, out)
				}
			}
			sentinel := filepath.Join(dir, "sentinel")
			if err := os.WriteFile(sentinel, []byte("preserve"), 0o600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, "link")
			if err := os.Symlink(sentinel, link); err != nil {
				t.Fatal(err)
			}
			reject(sentinel)
			reject(link)
			if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "preserve" {
				t.Fatal("file changed", err)
			}
			if target, err := os.Readlink(link); err != nil || target != sentinel {
				t.Fatal("link changed", err)
			}
			public := filepath.Join(dir, "public")
			if err := os.Mkdir(public, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(public, 0o755); err != nil {
				t.Fatal(err)
			}
			reject(filepath.Join(public, "unsafe.sock"))
			for _, replacement := range []string{"none", "file", "listener"} {
				t.Run(replacement, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
					defer cancel()
					path := filepath.Join(dir, replacement+".sock")
					var stdout bytes.Buffer
					cmd := exec.CommandContext(ctx, binary, "--socket", path) //nolint:gosec // local test binary
					cmd.Stdout = &stdout
					cmd.Stderr = os.Stderr
					if err := cmd.Start(); err != nil {
						t.Fatal(err)
					}
					defer func() {
						if cmd.ProcessState == nil {
							_ = cmd.Process.Kill()
							_ = cmd.Wait()
						}
					}()
					conn, err := grpc.NewClient("unix://"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = conn.Close() }()
					if _, err := pluginv1.NewPluginInfoClient(conn).Describe(ctx, &pluginv1.DescribeRequest{}, grpc.WaitForReady(true)); err != nil {
						t.Fatal(err)
					}
					if name == "usage-exporter" {
						ack, err := pluginv1.NewObserverClient(conn).ConsumeEvents(ctx, &pluginv1.EventBatch{Events: []*pluginv1.Event{{Id: "event", RequestId: "request", Type: "usage"}}})
						if err != nil || ack.GetAccepted() != 1 {
							t.Fatal(ack, err)
						}
					}
					reject(path)
					dial := func() {
						t.Helper()
						var d net.Dialer
						c, err := d.DialContext(ctx, "unix", path)
						if err != nil {
							t.Fatal(err)
						}
						_ = c.Close()
					}
					dial()
					if replacement != "none" {
						if err := os.Rename(path, path+".old"); err != nil {
							t.Fatal(err)
						}
						if replacement == "file" {
							if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
								t.Fatal(err)
							}
						} else {
							var lc net.ListenConfig
							ln, err := lc.Listen(ctx, "unix", path)
							if err != nil {
								t.Fatal(err)
							}
							defer func() { _ = ln.Close() }()
						}
					}
					if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
						t.Fatal(err)
					}
					if err := cmd.Wait(); err != nil {
						t.Fatal(err)
					}
					if name == "usage-exporter" && (!json.Valid(stdout.Bytes()) || !bytes.Contains(stdout.Bytes(), []byte(`"eventId":"event"`))) {
						t.Fatalf("stdout must contain only the record: %q", stdout.String())
					}
					switch replacement {
					case "file":
						if raw, err := os.ReadFile(path); err != nil || string(raw) != "replacement" {
							t.Fatal("replacement file lost", err)
						}
					case "listener":
						dial()
					case "none":
						reject(path)
					}
				})
			}
		})
	}
}
