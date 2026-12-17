// Command redis-rate-limit is a third-party external RequestAdmit plugin. It
// speaks the public inferbraid.plugin.v1 Protobuf contract over a Unix socket
// and keeps RPM/concurrency counters in Redis. Core never links a Redis client:
// the only connection lives in this independent plugin process.
package main

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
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
	Namespace     string `json:"namespace"`       // namespace this mount governs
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
	if cfg.LeaseTTLMS <= 0 {
		cfg.LeaseTTLMS = defaultTTL.Milliseconds()
	}
	return cfg, nil
}

// backend is the minimal counter store. Redis keeps counters shared across
// plugin instances; memory is used for tests and single-process demos.
type backend interface {
	Incr(key string, ttl time.Duration) (int64, error)
	Decr(key string) error
	Del(key string) error
	Close() error
}

type counter struct {
	value   int64
	expires time.Time
}

type memoryBackend struct {
	mu     sync.Mutex
	values map[string]counter
}

func newMemoryBackend() *memoryBackend { return &memoryBackend{values: map[string]counter{}} }

func (m *memoryBackend) Incr(key string, ttl time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	c := m.values[key]
	if c.expires.Before(now) {
		c = counter{}
	}
	c.value++
	c.expires = now.Add(ttl)
	m.values[key] = c
	return c.value, nil
}
func (m *memoryBackend) Decr(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.values[key]
	if c.value > 0 {
		c.value--
	}
	m.values[key] = c
	return nil
}
func (m *memoryBackend) Del(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return nil
}
func (*memoryBackend) Close() error { return nil }

// redisBackend is a tiny RESP client (INCR/EXPIRE/DECR/DEL), enough for the
// counters this plugin needs and free of third-party dependencies.
type redisBackend struct {
	conn net.Conn
}

func newRedisBackend(addr string) (*redisBackend, error) {
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return nil, err
	}
	return &redisBackend{conn: conn}, nil
}

func (r *redisBackend) command(args ...string) (any, error) {
	if _, err := fmt.Fprintf(r.conn, "*%d\r\n", len(args)); err != nil {
		return nil, err
	}
	for _, arg := range args {
		if _, err := fmt.Fprintf(r.conn, "$%d\r\n%s\r\n", len(arg), arg); err != nil {
			return nil, err
		}
	}
	reader := bufio.NewReader(r.conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	switch {
	case strings.HasPrefix(line, ":"):
		n, err := strconv.ParseInt(line[1:], 10, 64)
		return n, err
	case strings.HasPrefix(line, "+"):
		return line[1:], nil
	case strings.HasPrefix(line, "-"):
		return nil, errors.New(line[1:])
	default:
		return nil, fmt.Errorf("unexpected RESP reply %q", line)
	}
}

func (r *redisBackend) Incr(key string, ttl time.Duration) (int64, error) {
	v, err := r.command("INCR", key)
	if err != nil {
		return 0, err
	}
	if _, err := r.command("EXPIRE", key, strconv.FormatInt(int64(ttl.Seconds()), 10)); err != nil {
		return 0, err
	}
	n, ok := v.(int64)
	if !ok {
		return 0, errors.New("INCR reply type")
	}
	return n, nil
}
func (r *redisBackend) Decr(key string) error {
	_, err := r.command("DECR", key)
	return err
}
func (r *redisBackend) Del(key string) error {
	_, err := r.command("DEL", key)
	return err
}
func (r *redisBackend) Close() error { return r.conn.Close() }

type limiter struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL1Server

	mu      sync.Mutex
	cfg     config
	store   backend
	seq     int64
	leases  map[string]string // lease id -> idempotency key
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

func (l *limiter) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	if _, err := parseConfig(req.GetConfig()); err != nil {
		return &pluginv1.ValidateConfigResponse{Reason: err.Error()}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (l *limiter) subjectKey(in *pluginv1.AdmitRequest) string {
	subject := in.GetSubject().GetId()
	if domain := in.GetSubject().GetAuthDomain(); domain != "" {
		subject = domain + "/" + subject
	}
	return l.cfg.Namespace + "/" + subject
}

func (l *limiter) RequestAdmit(_ context.Context, in *pluginv1.AdmitRequest) (*pluginv1.AdmitResponse, error) {
	if in.GetIdempotencyKey() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing idempotency key")
	}
	if in.GetCall().GetMode() != "" && in.GetCall().GetMode() != "live" {
		// Read-only diagnostics must not consume quota.
		return &pluginv1.AdmitResponse{}, nil
	}
	key := l.subjectKey(in)
	ttl := time.Duration(l.cfg.LeaseTTLMS) * time.Millisecond

	l.mu.Lock()
	defer l.mu.Unlock()
	for _, idempotency := range l.leases {
		if idempotency == in.GetIdempotencyKey() {
			// Idempotent replay: return a lease bound to the same key without
			// consuming another concurrency slot.
			return &pluginv1.AdmitResponse{Lease: l.newLease(key, in.GetIdempotencyKey(), ttl)}, nil
		}
	}

	rpm, err := l.store.Incr(key+"/rpm", time.Minute)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "counter store unavailable")
	}
	if rpm > int64(l.cfg.MaxRPM) {
		return &pluginv1.AdmitResponse{Rejected: true, NoCapacity: true, RejectCode: "rpm_exceeded"}, nil
	}
	concurrent, err := l.store.Incr(key+"/concurrent", ttl)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "counter store unavailable")
	}
	if concurrent > int64(l.cfg.MaxConcurrent) {
		_ = l.store.Decr(key + "/concurrent") // release the slot we just took
		return &pluginv1.AdmitResponse{Rejected: true, NoCapacity: true, RejectCode: "concurrent_exceeded"}, nil
	}
	return &pluginv1.AdmitResponse{Lease: l.newLease(key, in.GetIdempotencyKey(), ttl)}, nil
}

func (l *limiter) newLease(resource, idempotency string, ttl time.Duration) *pluginv1.Lease {
	l.seq++
	id := fmt.Sprintf("rrl-%d-%d", time.Now().UnixNano(), l.seq)
	l.leases[id] = idempotency
	return &pluginv1.Lease{
		Id: id, Scope: scopeReq, ResourceId: resource,
		ExpiresUnixMs: time.Now().Add(ttl).UnixMilli(), IdempotencyKey: idempotency,
	}
}

func (l *limiter) release(lease *pluginv1.Lease) {
	if lease == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.leases[lease.GetId()]; !ok {
		return // idempotent release
	}
	delete(l.leases, lease.GetId())
	_ = l.store.Decr(lease.GetResourceId() + "/concurrent")
}

func (l *limiter) ReleaseLease(_ context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	l.release(in.GetLease())
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}

func (l *limiter) OnFinish(_ context.Context, in *pluginv1.FinishRequest) (*pluginv1.FinishResponse, error) {
	l.release(in.GetLease())
	return &pluginv1.FinishResponse{}, nil
}

func (l *limiter) RenewLease(_ context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	lease := in.GetLease()
	if lease == nil || lease.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "missing lease")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.leases[lease.GetId()]; !ok {
		return nil, status.Error(codes.NotFound, "unknown lease")
	}
	lease.ExpiresUnixMs = time.Now().Add(time.Duration(l.cfg.LeaseTTLMS) * time.Millisecond).UnixMilli()
	return &pluginv1.LeaseResponse{Lease: lease}, nil
}

func main() {
	sock := flag.String("socket", "/tmp/inferbraid-redis-rate-limit.sock", "UDS listen path")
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
	var store backend = newMemoryBackend()
	if cfg.Redis != "" {
		redisStore, err := newRedisBackend(cfg.Redis)
		if err != nil {
			fmt.Fprintf(os.Stderr, "redis: %v\n", err)
			os.Exit(1)
		}
		store = redisStore
	}
	defer store.Close()

	if err := os.Remove(*sock); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "remove socket: %v\n", err)
		os.Exit(1)
	}
	srv := grpc.NewServer()
	pluginName, pluginVersion := "redis-rate-limit", "v1"
	if parts := strings.SplitN(*version, "@", 2); len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		pluginName, pluginVersion = parts[0], parts[1]
	}
	impl := &limiter{
		cfg: cfg, store: store, leases: map[string]string{},
		name: pluginName, version: pluginVersion,
		implID: "example/" + pluginName + "/" + pluginVersion,
	}
	pluginv1.RegisterPluginInfoServer(srv, impl)
	pluginv1.RegisterL1Server(srv, impl)
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen: %v\n", err)
		os.Exit(1)
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		}
	}()
	fmt.Printf("redis-rate-limit listening on unix://%s version=%s namespace=%s redis=%q\n",
		*sock, *version, cfg.Namespace, cfg.Redis)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	srv.GracefulStop()
	_ = ln.Close()
	_ = os.Remove(*sock)
}

var _ io.Closer = (*redisBackend)(nil)
