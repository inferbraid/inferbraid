// Command redis-rate-limit is a third-party external RequestAdmit plugin. It
// speaks the public inferbraid.plugin.v1 Protobuf contract over a Unix socket
// and keeps RPM/concurrency counters in Redis. Core never links a Redis client:
// the only connection lives in this independent plugin process.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

const (
	contract   = "inferbraid.plugin.v1"
	implID     = "example/redis-rate-limit/1"
	scopeReq   = "request"
	defaultTTL = 90 * time.Second
)

type config struct {
	Redis         string `json:"redis,omitempty"` // host:port; empty = in-process memory
	Namespace     string `json:"namespace"`       // namespace this process governs
	MaxRPM        int    `json:"maxRpm"`
	MaxConcurrent int    `json:"maxConcurrent"`
	LeaseTTLMS    int64  `json:"leaseTtlMs,omitempty"`
}

func parseConfig(raw []byte) (config, error) {
	cfg := config{LeaseTTLMS: defaultTTL.Milliseconds()}
	if len(bytes.TrimSpace(raw)) == 0 {
		return cfg, errors.New("config required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return config{}, err
	}
	if dec.More() {
		return config{}, errors.New("trailing config value")
	}
	if cfg.Namespace == "" {
		cfg.Namespace = "default"
	}
	if cfg.MaxRPM <= 0 || cfg.MaxConcurrent <= 0 {
		return config{}, errors.New("maxRpm and maxConcurrent must be positive")
	}
	if cfg.LeaseTTLMS > int64((24*time.Hour)/time.Millisecond) {
		return config{}, errors.New("lease TTL exceeds one day")
	}
	if cfg.LeaseTTLMS <= 0 {
		return config{}, errors.New("lease TTL must be positive")
	}
	return cfg, nil
}

type limiter struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL1Server

	cfg   config
	store backend

	name    string
	version string
	implID  string
}

func (l *limiter) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	name, version, implID := l.name, l.version, l.implID
	if name == "" {
		name = "redis-rate-limit"
	}
	if version == "" {
		version = "v1"
	}
	if implID == "" {
		implID = "example/redis-rate-limit/1"
	}
	return &pluginv1.DescribeResponse{
		Name: name, Version: version, ImplementationId: implID,
		Category: "l1", Runtime: "grpc",
		Stages:          []string{"RequestAdmit", "RenewLease", "ReleaseLease", "OnFinish"},
		ContractVersion: contract, CarrierVersion: contract,
	}, nil
}

func (l *limiter) ValidateConfig(ctx context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	// The v1 AdmitRequest has no mount configuration. A declared policy must
	// match the process settings rather than silently applying a different quota.
	values := metadata.ValueFromIncomingContext(ctx, "inferbraid-mount-namespace")
	if len(values) != 1 || values[0] != l.cfg.Namespace {
		return &pluginv1.ValidateConfigResponse{Reason: "host namespace mismatch"}, nil
	}
	raw := bytes.TrimSpace(req.GetConfig())
	if len(raw) == 0 || string(raw) == "{}" {
		return &pluginv1.ValidateConfigResponse{Reason: "mount config required"}, nil
	}
	cfg, err := parseConfig(raw)
	if err != nil || cfg.Redis != "" || cfg.Namespace != l.cfg.Namespace ||
		cfg.MaxRPM != l.cfg.MaxRPM || cfg.MaxConcurrent != l.cfg.MaxConcurrent ||
		cfg.LeaseTTLMS != l.cfg.LeaseTTLMS {
		return &pluginv1.ValidateConfigResponse{Reason: "mount config must match the plugin process configuration"}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (l *limiter) RequestAdmit(ctx context.Context, in *pluginv1.AdmitRequest) (*pluginv1.AdmitResponse, error) {
	if in.GetCall().GetMode() != "" && in.GetCall().GetMode() != "live" {
		// Read-only diagnostics must not consume quota.
		return &pluginv1.AdmitResponse{}, nil
	}
	if in.GetIdempotencyKey() == "" || in.GetSubject().GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing request key or subject")
	}
	identity, _ := json.Marshal([3]string{l.cfg.Namespace, in.GetSubject().GetAuthDomain(), in.GetSubject().GetId()})
	resource := fmt.Sprintf("%x", sha256.Sum256(identity))
	lease := &pluginv1.Lease{Id: "rrl-" + rand.Text(), ResourceId: resource, Scope: scopeReq, IdempotencyKey: in.GetIdempotencyKey()}
	id, err := l.apply(ctx, "admit", lease)
	if err != nil {
		return nil, err
	}
	if id == "rpm_exceeded" || id == "concurrent_exceeded" {
		return &pluginv1.AdmitResponse{Rejected: true, NoCapacity: true, RejectCode: id}, nil
	}
	lease.Id = id
	return &pluginv1.AdmitResponse{Lease: lease}, nil
}

func (l *limiter) apply(ctx context.Context, action string, lease *pluginv1.Lease) (string, error) {
	if lease.GetId() == "" || lease.GetIdempotencyKey() == "" || lease.GetResourceId() == "" {
		return "", status.Error(codes.InvalidArgument, "missing lease identity")
	}
	op := operation{
		action: action, resource: lease.GetResourceId(), id: lease.GetId(),
		key: fmt.Sprintf("%x", sha256.Sum256([]byte(lease.GetIdempotencyKey()))), cfg: l.cfg,
	}
	id, expires, err := l.store.apply(ctx, op)
	if err != nil {
		return "", status.Error(codes.Unavailable, "quota store unavailable")
	}
	if id == "expired" {
		return "", status.Error(codes.NotFound, "unknown or expired lease")
	}
	if action != "release" {
		lease.ExpiresUnixMs = expires
	}
	return id, nil
}

func (l *limiter) ReleaseLease(ctx context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	if _, err := l.apply(ctx, "release", in.GetLease()); err != nil {
		return nil, err
	}
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}

func (l *limiter) OnFinish(ctx context.Context, in *pluginv1.FinishRequest) (*pluginv1.FinishResponse, error) {
	if _, err := l.apply(ctx, "release", in.GetLease()); err != nil {
		return nil, err
	}
	return &pluginv1.FinishResponse{}, nil
}

func (l *limiter) RenewLease(ctx context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	if _, err := l.apply(ctx, "renew", in.GetLease()); err != nil {
		return nil, err
	}
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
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
	version := flag.String("version", "redis-rate-limit@v1", "immutable plugin version id (name@version)")
	configPath := flag.String("config", "", "path to JSON config (or use --max-rpm/--max-concurrent)")
	maxRPM := flag.Int("max-rpm", 100, "requests per minute per subject")
	maxConcurrent := flag.Int("max-concurrent", 4, "concurrent requests per subject")
	redisAddr := flag.String("redis", "", "Redis host:port (empty = in-process memory)")
	flag.Parse()

	var cfg config
	if *configPath != "" {
		raw, err := os.ReadFile(*configPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "config: %v\n", err)
			os.Exit(1)
		}
		cfg, err = parseConfig(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "config: %v\n", err)
			os.Exit(1)
		}
	} else {
		cfg = config{Redis: *redisAddr, Namespace: "default", MaxRPM: *maxRPM, MaxConcurrent: *maxConcurrent, LeaseTTLMS: defaultTTL.Milliseconds()}
	}
	if cfg.MaxRPM <= 0 || cfg.MaxConcurrent <= 0 {
		fmt.Fprintln(os.Stderr, "positive limits required")
		os.Exit(1)
	}
	var store backend = newMemoryBackend()
	if cfg.Redis != "" {
		store = redisBackend{addr: cfg.Redis}
	}

	srv := grpc.NewServer()
	pluginName, pluginVersion := "redis-rate-limit", "v1"
	if parts := strings.SplitN(*version, "@", 2); len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		pluginName, pluginVersion = parts[0], parts[1]
	}
	impl := &limiter{
		cfg: cfg, store: store,
		name: pluginName, version: pluginVersion,
		implID: "example/" + pluginName + "/" + pluginVersion,
	}
	pluginv1.RegisterPluginInfoServer(srv, impl)
	pluginv1.RegisterL1Server(srv, impl)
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
	fmt.Fprintf(os.Stderr, "redis-rate-limit listening on unix://%s version=%s namespace=%s redisEnabled=%t\n",
		*sock, *version, cfg.Namespace, cfg.Redis != "")

	<-ctx.Done()
	srv.GracefulStop()
	_ = ln.Close()
}
