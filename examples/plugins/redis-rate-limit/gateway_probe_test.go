package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

// TestGatewayProbe runs the real limiter and Redis backend with a test-only
// transport journal. A connection ID distinguishes overlapping gateway plans.
func TestGatewayProbe(t *testing.T) {
	dir := os.Getenv("IB_QUOTA_PROBE")
	if dir == "" {
		t.Skip("started by the isolated gateway test")
	}
	addr, err := os.ReadFile(filepath.Join(dir, "addr"))
	if err != nil {
		t.Fatal(err)
	}
	version, socket, flags := "v1", "quota.sock", os.O_CREATE|os.O_EXCL
	if os.Getenv("IB_QUOTA_V2") == "1" {
		version, socket, flags = "v2", "second.sock", 0
	}
	journal, err := os.OpenFile(filepath.Join(dir, "events"), flags|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	probe := &quotaProbe{file: journal, version: version}
	srv := grpc.NewServer(grpc.StatsHandler(probe), grpc.UnaryInterceptor(probe.record))
	impl := &limiter{cfg: config{Namespace: "default", MaxRPM: 10, MaxConcurrent: 1, LeaseTTLMS: 2600}, store: redisBackend{addr: string(addr)}, name: "rrl", version: version, implID: "example/rrl/" + version}
	pluginv1.RegisterPluginInfoServer(srv, impl)
	pluginv1.RegisterL1Server(srv, impl)
	ln, err := listenPrivate(filepath.Join(dir, socket))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(ln); err != nil {
		t.Fatal(err)
	}
}

type quotaProbe struct {
	version string
	file    *os.File
	next    atomic.Uint64
}

type quotaConn struct{}

func (p *quotaProbe) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return context.WithValue(ctx, quotaConn{}, fmt.Sprintf("%s-%d", p.version, p.next.Add(1)))
}

func (p *quotaProbe) HandleConn(ctx context.Context, event stats.ConnStats) {
	if _, ok := event.(*stats.ConnEnd); ok {
		p.write(ctx, "closed", "-")
	}
}

func (*quotaProbe) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context { return ctx }

func (*quotaProbe) HandleRPC(context.Context, stats.RPCStats) {}

func (p *quotaProbe) write(ctx context.Context, method, id string) {
	if _, err := fmt.Fprintf(p.file, "%v %s %s\n", ctx.Value(quotaConn{}), method, id); err != nil {
		panic(err)
	}
}

func (p *quotaProbe) record(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	// The limiter updates the request lease in place on success. Capture
	// the incoming host deadline before dispatch, including failed renewals.
	var incoming *pluginv1.Lease
	switch v := req.(type) {
	case *pluginv1.LeaseRequest:
		incoming = v.GetLease()
	case *pluginv1.FinishRequest:
		incoming = v.GetLease()
	}
	expires := incoming.GetExpiresUnixMs()
	out, err := handler(ctx, req)
	var lease *pluginv1.Lease
	switch v := req.(type) {
	case *pluginv1.AdmitRequest:
		res, _ := out.(*pluginv1.AdmitResponse)
		lease = res.GetLease()
	case *pluginv1.LeaseRequest:
		lease = v.GetLease()
	case *pluginv1.FinishRequest:
		lease = v.GetLease()
	default:
		return out, err
	}
	method := filepath.Base(info.FullMethod)
	if incoming != nil && os.Getenv("IB_R3_EXPIRY") == "1" {
		if _, writeErr := fmt.Fprintf(p.file, "deadline %s %s %d %s\n", method, incoming.GetId(), expires, status.Code(err)); writeErr != nil {
			panic(writeErr)
		}
	}
	if err != nil || strings.TrimSpace(lease.GetId()) == "" {
		method = "failed"
	}
	p.write(ctx, method, lease.GetId())
	return out, err
}
