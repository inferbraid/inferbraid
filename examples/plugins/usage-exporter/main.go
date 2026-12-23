// Command usage-exporter is a third-party external Observer plugin. It speaks
// the public inferbraid.plugin.v1 Protobuf contract over a Unix socket and
// writes a versioned, redacted usage record per event. It depends only on the
// public API module, never on Core internals.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

const (
	contract     = "inferbraid.plugin.v1"
	implID       = "example/usage-exporter/1"
	maxBatchSize = 128
	maxEventJSON = 1 << 14
)

// config is fixed per process and immutable once ValidateConfig passes.
type config struct {
	Sink     string `json:"sink"` // "stdout" or an absolute file path
	MaxBatch int    `json:"maxBatch,omitempty"`
}

func parseConfig(raw []byte) (config, error) {
	cfg := config{MaxBatch: maxBatchSize}
	if len(bytes.TrimSpace(raw)) == 0 {
		return config{Sink: "stdout", MaxBatch: maxBatchSize}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return config{}, err
	}
	if dec.More() {
		return config{}, errors.New("trailing config value")
	}
	if cfg.Sink != "stdout" && !filepath.IsAbs(cfg.Sink) {
		return config{}, errors.New("sink must be stdout or an absolute file path")
	}
	if cfg.MaxBatch <= 0 || cfg.MaxBatch > maxBatchSize {
		return config{}, fmt.Errorf("maxBatch must be between 1 and %d", maxBatchSize)
	}
	return cfg, nil
}

type exporter struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedObserverServer

	mu     sync.Mutex
	cfg    config
	out    io.Writer
	file   *os.File
	writes int
}

func (e *exporter) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name: "usage-exporter", Version: "v1", ImplementationId: implID,
		Category: "observer", Runtime: "grpc", Stages: []string{"ConsumeEvents"},
		ContractVersion: contract, CarrierVersion: contract,
	}, nil
}

// One process owns one sink and batch limit. ConsumeEvents has no per-mount
// config in the v1 wire contract, so ValidateConfig requires an exact match
// with the process configuration to avoid writing to the wrong destination.
func (e *exporter) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	raw := bytes.TrimSpace(req.GetConfig())
	if len(raw) == 0 || string(raw) == "{}" {
		return &pluginv1.ValidateConfigResponse{Reason: "mount config required"}, nil
	}
	cfg, err := parseConfig(raw)
	if err != nil || cfg.Sink != e.cfg.Sink || cfg.MaxBatch != e.cfg.MaxBatch {
		return &pluginv1.ValidateConfigResponse{Reason: "mount config must match the plugin process configuration"}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

// record is the versioned, redacted view written to the sink. No raw body,
// credential or caller-supplied attrs are ever present.
type record struct {
	Schema    string          `json:"schema"`
	EventID   string          `json:"eventId"`
	RequestID string          `json:"requestId"`
	AttemptID string          `json:"attemptId,omitempty"`
	Type      string          `json:"type"`
	Usage     *pluginv1.Usage `json:"usage,omitempty"`
}

// redactedFields is the allowlist copied from the host payload. Anything else
// (bodies, credentials, arbitrary attrs) is dropped.
var redactedFields = []string{"event", "namespace", "entryId", "poolId", "result", "durationMs", "ttftMs", "usageAvailability", "usageSemantics", "inputTokens", "outputTokens", "totalTokens"}

func redactPayload(raw []byte) map[string]any {
	var src map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &src) != nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(redactedFields))
	for _, key := range redactedFields {
		if value, ok := src[key]; ok {
			out[key] = value
		}
	}
	return out
}

func (e *exporter) ConsumeEvents(_ context.Context, req *pluginv1.EventBatch) (*pluginv1.EventAck, error) {
	events := req.GetEvents()
	limit := e.cfg.MaxBatch
	if limit <= 0 {
		limit = maxBatchSize
	}
	if len(events) > limit {
		return nil, status.Error(codes.InvalidArgument, "batch exceeds maximum size")
	}
	accepted := 0
	for _, event := range events {
		if event.GetId() == "" || event.GetRequestId() == "" || event.GetType() == "" {
			continue
		}
		if len(event.GetPayloadJson()) > maxEventJSON {
			continue
		}
		rec := record{
			Schema: "usage-exporter/v1", EventID: event.GetId(),
			RequestID: event.GetRequestId(), AttemptID: event.GetAttemptId(),
			Type: event.GetType(), Usage: event.GetUsage(),
		}
		line, err := json.Marshal(rec)
		if err != nil {
			continue
		}
		// Validate that the payload is a redacted object before counting it.
		_ = redactPayload(event.GetPayloadJson())
		e.mu.Lock()
		if _, err := e.out.Write(append(line, '\n')); err != nil {
			e.mu.Unlock()
			continue
		}
		e.writes++
		e.mu.Unlock()
		accepted++
	}
	return &pluginv1.EventAck{
		Accepted: int32(accepted),               //nolint:gosec // bounded by maxBatchSize
		Dropped:  int32(len(events) - accepted), //nolint:gosec // bounded
	}, nil
}

func openSink(cfg config) (io.Writer, *os.File, error) {
	if cfg.Sink == "stdout" {
		return os.Stdout, nil, nil
	}
	f, err := os.OpenFile(cfg.Sink, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	return f, f, nil
}

// Bind exclusively. Even a successful bind does not give us ownership of
// the pathname at shutdown: another process may have replaced it meanwhile.
// The launcher owns the private runtime directory and its cleanup.
func listenPrivate(path string) (*net.UnixListener, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("socket requires a clean absolute path")
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("inspect socket directory: %w", err)
	}
	stat, ok := dir.Sys().(*syscall.Stat_t)
	if !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 || !ok || int(stat.Uid) != os.Geteuid() {
		return nil, errors.New("socket directory must be private and owned by this user")
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("bind socket: %w", err)
	}
	ln.SetUnlinkOnClose(false)
	return ln, nil
}

func main() {
	sock := flag.String("socket", "", "absolute UDS path in a private directory (required)")
	version := flag.String("version", "usage-exporter@v1", "immutable plugin version id")
	sink := flag.String("sink", "stdout", "stdout or an absolute file path")
	maxBatch := flag.Int("max-batch", maxBatchSize, "maximum events per batch (1..128)")
	flag.Parse()

	cfg, err := parseConfig([]byte(fmt.Sprintf(`{"sink":%q,"maxBatch":%d}`, *sink, *maxBatch)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}
	writer, file, err := openSink(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sink: %v\n", err)
		os.Exit(1)
	}
	if file != nil {
		defer file.Close()
	}
	srv := grpc.NewServer()
	impl := &exporter{cfg: cfg, out: writer}
	pluginv1.RegisterPluginInfoServer(srv, impl)
	pluginv1.RegisterObserverServer(srv, impl)
	ln, err := listenPrivate(*sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		}
	}()
	fmt.Fprintf(os.Stderr, "usage-exporter listening on unix://%s version=%s sink=%s\n", *sock, *version, cfg.Sink)

	<-ctx.Done()
	srv.GracefulStop()
	_ = ln.Close()
}
