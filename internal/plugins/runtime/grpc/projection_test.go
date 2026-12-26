package grpccarrier

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestExternalProjection(t *testing.T) {
	for _, domain := range []string{"alpha", "beta"} {
		marker := "private-" + domain
		c := []plugin.Candidate{{ID: "pool", Generation: "g", Attrs: map[string]string{"secret": marker, "capacity": "0012", "cost_units": "4294967296", "latency_ms": "-1", "pd_role": "prefill"}}}
		i := &protobufInstance{}
		subject := meta.Subject{ID: marker, AuthDomain: domain}
		attrs := meta.Attrs{"tier": "gold", "credential": marker}
		for _, stage := range []string{plugin.StageMatch, plugin.StageFilter, plugin.StageSelect} {
			req := (&protobufL1{i}).input(t.Context(), plugin.L1DecisionInput{Candidates: c, Subject: subject, Attrs: attrs}, stage)
			var want map[string]string
			if stage == plugin.StageSelect {
				want = map[string]string{"capacity": "12"}
			}
			if req.GetSubject() != nil || len(req.GetAttrs()) != 0 || !maps.Equal(req.GetCandidates()[0].GetAttrs(), want) || strings.Contains(req.String(), marker) {
				t.Fatalf("L1 %s: %v", stage, req)
			}
		}
		for _, stage := range []string{plugin.StageFilter, plugin.StageScore, plugin.StagePick} {
			req := (&protobufL2{i}).input(t.Context(), plugin.L2DecisionInput{Candidates: c, AggregatedScores: []plugin.CandidateScore{{CandidateID: "pool", Score: 1}}}, stage)
			var want map[string]string
			if stage == plugin.StagePick {
				want = map[string]string{"pd_role": "prefill"}
			}
			if (len(req.GetAggregatedScores()) == 1) != (stage == plugin.StagePick) || !maps.Equal(req.GetCandidates()[0].GetAttrs(), want) || strings.Contains(req.String(), marker) {
				t.Fatalf("L2 %s: %v", stage, req)
			}
		}
		admitted, err := admissionAttrs(plugin.RequestAdmitInput{Subject: subject, Attrs: attrs})
		if err != nil || len(admitted) != 1 || admitted["tier"] != "gold" {
			t.Fatalf("admission: %v %v", admitted, err)
		}
		for _, err := range []error{mapRPCError(status.Error(codes.Unavailable, marker)), validateSelect(c, marker), validateScores(c, []plugin.CandidateScore{{CandidateID: marker}}), validateFilterIDs(c, []string{marker})} {
			if err == nil || strings.Contains(err.Error(), marker) {
				t.Errorf("unsafe error: %v", err)
			}
		}
		fields := externalEventFields(map[string]any{"subject": marker, "unknown": marker, "body": marker, "headers": marker, "attrs": attrs, "stream": marker, "result": attrs, "attemptFailures": []any{map[string]any{"poolId": "pool", "failureKind": "timeout", "private": marker}}, "inputTokens": int64(0), "usageAvailability": "partial"})
		raw, err := json.Marshal(fields)
		usage := protobufEventUsage(fields)
		if err != nil || strings.Contains(string(raw), marker) || usage.InputTokens == nil || *usage.InputTokens != 0 || usage.TotalTokens != nil || !strings.Contains(string(raw), "timeout") {
			t.Fatalf("event: %s %v", raw, err)
		}
	}
}

func TestProjectionLimits(t *testing.T) {
	for _, v := range []string{"", "gold tier", "gold\n", strings.Repeat("x", 65)} {
		if _, err := admissionAttrs(plugin.RequestAdmitInput{Subject: meta.Subject{ID: "id"}, Attrs: meta.Attrs{"tier": v}}); err == nil {
			t.Errorf("tier %q accepted", v)
		}
	}
	if _, err := admissionAttrs(plugin.RequestAdmitInput{Subject: meta.Subject{ID: strings.Repeat("x", 257)}}); err == nil {
		t.Fatal("oversized subject accepted")
	}
	if candidateAttrs(plugin.StagePick, map[string]string{"pd_role": "private"}) != nil || candidateAttrs(plugin.StageSelect, map[string]string{"capacity": "00000000001"}) != nil {
		t.Fatal("invalid hint exported")
	}
}

func BenchmarkCandidateProjection(b *testing.B) {
	for _, n := range []int{32, 512} {
		c := make([]plugin.Candidate, n)
		for j := range c {
			c[j] = plugin.Candidate{ID: "id", Generation: "g", Attrs: map[string]string{"pd_role": "decode", "private": "secret", "capacity": "20"}}
		}
		for _, stage := range []string{plugin.StageScore, plugin.StagePick, plugin.StageSelect} {
			b.Run(fmt.Sprintf("%s/%d", stage, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					protobufCandidates(c, stage)
				}
			})
		}
	}
}

type projectionClient struct {
	pluginv1.L1Client
	t      *testing.T
	domain string
	calls  int
}

func (c *projectionClient) check(ctx context.Context, wire string) {
	c.t.Helper()
	c.calls++
	md, _ := metadata.FromOutgoingContext(ctx)
	if len(md) != 0 || strings.Contains(wire, "secret-") || strings.Contains(wire, "other-domain") {
		c.t.Fatal("private fields in admission RPC")
	}
}
func (c *projectionClient) RequestAdmit(ctx context.Context, in *pluginv1.AdmitRequest, _ ...grpc.CallOption) (*pluginv1.AdmitResponse, error) {
	c.check(ctx, in.String())
	if in.GetSubject().GetId() != "user-"+c.domain || in.GetSubject().GetAuthDomain() != c.domain || len(in.GetAttrs()) != 1 || in.GetAttrs()["tier"] != "gold" {
		c.t.Fatal("lost authenticated scope")
	}
	return &pluginv1.AdmitResponse{Lease: &pluginv1.Lease{Id: "lease-" + c.domain, Scope: "request", ResourceId: in.GetSubject().GetId()}}, nil
}
func (c *projectionClient) RenewLease(ctx context.Context, in *pluginv1.LeaseRequest, _ ...grpc.CallOption) (*pluginv1.LeaseResponse, error) {
	c.check(ctx, in.String())
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}
func (c *projectionClient) ReleaseLease(ctx context.Context, in *pluginv1.LeaseRequest, _ ...grpc.CallOption) (*pluginv1.LeaseResponse, error) {
	c.check(ctx, in.String())
	return &pluginv1.LeaseResponse{}, nil
}
func (c *projectionClient) OnFinish(ctx context.Context, in *pluginv1.FinishRequest, _ ...grpc.CallOption) (*pluginv1.FinishResponse, error) {
	c.check(ctx, in.String())
	if in.GetLease().GetResourceId() != "user-"+c.domain {
		c.t.Fatal("lost lease identity")
	}
	return &pluginv1.FinishResponse{}, nil
}

func TestAdmissionProjection(t *testing.T) {
	for _, domain := range []string{"alpha", "beta"} {
		client := &projectionClient{t: t, domain: domain}
		i := &protobufL1{&protobufInstance{l1: client, limits: Limits{}.normalized(), slots: make(chan struct{}, 1)}}
		ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "secret-"+domain, "tier", "forged")
		in := plugin.RequestAdmitInput{Subject: meta.Subject{ID: "user-" + domain, AuthDomain: domain}, Attrs: meta.Attrs{"tier": "gold", "token": "secret-" + domain}, Meta: meta.RequestMeta{Extensions: map[string]any{"raw": "other-domain"}}}
		out, err := i.RequestAdmit(ctx, in)
		if err != nil || out.Lease == nil {
			t.Fatalf("admission: %v", err)
		}
		lease, err := i.RenewLease(ctx, *out.Lease, "key")
		if err != nil {
			t.Fatal(err)
		}
		if err := i.ReleaseLease(ctx, lease, "key"); err != nil {
			t.Fatal(err)
		}
		if err := i.OnFinish(ctx, lease, plugin.FinishReasonCompleted); err != nil {
			t.Fatal(err)
		}
		in.Attrs["tier"] = strings.Repeat("x", 65)
		if _, err := i.RequestAdmit(ctx, in); err == nil || client.calls != 4 {
			t.Fatal("invalid tier reached the plugin")
		}
	}
}
