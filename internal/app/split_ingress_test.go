package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/quota"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func ingressFixture(t *testing.T, timerLead time.Duration) (*splitDataPlane, admissionProof) {
	t.Helper()
	d, err := newSplitDataPlane(ServeOptions{ServiceID: "dp", ReleaseGroup: "group"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.client.Close(); _ = d.engine.host.Close(context.Background()) })
	d.ingress.timerLead = timerLead
	d.session = d.client.BeginSession()
	replies, err := d.process(t.Context(), []syncv1.ControlMessage{{HelloAck: &syncv1.HelloAck{ReleaseGroup: "group", SessionGeneration: "s", SelectedSyncVersion: "sync/v1"}}})
	if err != nil {
		t.Fatal(err)
	}
	applyIngressRefresh(t, d, *replies[0].Refresh, 1)
	p, err := (planv1.Plan{SchemaVersion: planv1.SchemaVersion, ReleaseGroup: "group", Revision: "a"}).WithDigest()
	if err != nil {
		t.Fatal(err)
	}
	d.plans["release"] = p
	_, err = d.process(t.Context(), []syncv1.ControlMessage{{Activate: &syncv1.Activate{ReleaseID: "release", ReleaseGroup: "group", SessionGeneration: "s", Revision: p.Revision, PlanDigest: p.Digest}}})
	if err != nil {
		t.Fatal(err)
	}
	grant := syncv1.AdmissionGranted{SessionGeneration: "s", AdmissionGeneration: "a", Revision: p.Revision, PlanDigest: p.Digest}
	if err := d.session.GrantAdmission(grant); err != nil {
		t.Fatal(err)
	}
	floor := uint64(1)
	return d, admissionProof{Grant: grant, Watermark: &floor}
}

func applyIngressRefresh(t *testing.T, d *splitDataPlane, r syncv1.Refresh, n uint64) {
	t.Helper()
	payload, err := json.Marshal(syncv1.RevocationSnapshot{ReleaseGroup: "group", Watermark: n})
	if err != nil {
		t.Fatal(err)
	}
	replies, err := d.process(t.Context(), []syncv1.ControlMessage{{RefreshResult: &syncv1.RefreshResult{
		Scope: r.Scope, RefreshID: r.RefreshID, SessionGeneration: r.SessionGeneration, Version: strconv.FormatUint(n, 10), Digest: syncv1.Digest(payload), Snapshot: payload,
	}}})
	if err != nil || len(replies) != 0 {
		t.Fatalf("refresh: %+v %v", replies, err)
	}
}

func TestSplitIngressExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, p := ingressFixture(t, 0)
		check := func(want bool) {
			t.Helper()
			_, release, err := d.client.PinHTTP(true)
			if release != nil {
				release()
			}
			if (err == nil) != want || d.status()["ready"] != want {
				t.Fatalf("pin=%v ready=%v want=%v", err, d.status()["ready"], want)
			}
		}
		check(false)
		d.ingress.update(&admissionProof{Grant: p.Grant}, time.Now())
		check(false)
		wrong := p
		wrong.Grant.SessionGeneration = "old"
		d.ingress.update(&wrong, time.Now())
		check(false)
		wrong = p
		wrong.Grant.AdmissionGeneration = "old"
		d.ingress.update(&wrong, time.Now())
		check(false)
		d.ingress.update(&p, time.Now().Add(-30*time.Second))
		check(false)
		d.ingress.update(&p, time.Now())
		check(true)
		active, done := d.ingress.track(t.Context())
		defer done()
		time.Sleep(2 * time.Second)
		d.ingress.update(&p, time.Now())
		check(true)
		time.Sleep(800 * time.Millisecond)
		synctest.Wait()
		check(false)
		if active.Err() == nil {
			t.Fatal("expired stream not canceled")
		}
		*p.Watermark = 2
		d.ingress.update(&p, time.Now())
		r, err := d.ingress.view.BeginRefresh("behind")
		if err != nil {
			t.Fatal(err)
		}
		applyIngressRefresh(t, d, r, 1)
		check(false)
		r, err = d.ingress.view.BeginRefresh("caught-up")
		if err != nil {
			t.Fatal(err)
		}
		applyIngressRefresh(t, d, r, 2)
		check(true)
		queued, release := d.ingress.track(t.Context())
		defer release()
		d.ingress.update(nil, time.Time{})
		check(false)
		d.ingress.update(&p, time.Now())
		check(true)
		if attempt.CanSend(queued) {
			t.Fatal("queued request revived after admission gap")
		}
		d.client.BeginSession()
		check(false)
	})
}

func TestSplitIngressExistingHTTP2Connection(t *testing.T) {
	d, p := ingressFixture(t, 0)
	d.ingress.update(&p, time.Now())
	var calls atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, release, err := d.client.PinHTTP(false)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer release()
		if calls.Add(1) == 1 {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			close(started)
			select {
			case <-finish:
				_, _ = io.WriteString(w, "done")
			case <-r.Context().Done():
			}
		}
	})
	server := httptest.NewUnstartedServer(splitDataHandler(base, d, true))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	send := func(want int, reuse bool) *http.Response {
		t.Helper()
		var reused atomic.Bool
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) }})
		req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/chat/completions", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ProtoMajor != 2 || resp.StatusCode != want || reused.Load() != reuse {
			resp.Body.Close()
			t.Fatalf("response=%s %d reused=%v", resp.Proto, resp.StatusCode, reused.Load())
		}
		return resp
	}
	first := send(200, false)
	defer first.Body.Close()
	<-started
	d.ingress.update(&p, time.Now().Add(-30*time.Second))
	send(503, true).Body.Close()
	if calls.Load() != 1 {
		t.Fatal("new stream passed closed gate")
	}
	close(finish)
	body, err := io.ReadAll(first.Body)
	if err != nil || string(body) != "done" {
		t.Fatalf("existing stream %q %v", body, err)
	}
	d.ingress.update(&p, time.Now())
	send(200, true).Body.Close()
	if calls.Load() != 2 {
		t.Fatal("failed to recover")
	}
}

type countedTransport struct{ calls int }

func (c *countedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.calls++
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

// The refresh starts 100 ms before t0. Its proof lasts to t0+4.9s.
// A transport spy verifies the final send fence, not backend termination.
func TestSplitIngressEmergencyBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, p := ingressFixture(t, 0)
		time.Sleep(100 * time.Millisecond)
		t0 := time.Now()
		time.Sleep(time.Second)
		d.ingress.update(&p, time.Now())
		ctx, done := d.ingress.track(t.Context())
		defer done()
		spy := &countedTransport{}
		client := transport.NewHTTPClientWithOptions(transport.Options{AllowedHosts: []string{"model.example.test"}})
		client.Client.Transport = spy
		send := func(want int, ok bool) {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, "POST", "https://model.example.test/infer", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, _, err := client.Execute(ctx, transport.Attempt{Request: req, Revalidate: func(string, string) bool { return true }})
			if resp != nil {
				resp.Body.Close()
			}
			if spy.calls != want || (err == nil) != ok {
				t.Fatalf("at %v calls=%d err=%v", time.Since(t0), spy.calls, err)
			}
		}
		send(1, true)
		time.Sleep(1700*time.Millisecond - time.Nanosecond)
		d.ingress.update(&p, time.Now())
		send(2, true)
		time.Sleep(time.Nanosecond)
		send(2, false)
		synctest.Wait()
		if ctx.Err() == nil || time.Since(t0) != 2700*time.Millisecond {
			t.Fatal("missed cancellation boundary")
		}
		time.Sleep(time.Nanosecond)
		send(2, false)
		r, err := d.ingress.view.BeginRefresh("rejoin")
		if err != nil {
			t.Fatal(err)
		}
		applyIngressRefresh(t, d, r, 1)
		if !d.client.IsAdmitted() {
			t.Fatal("new work did not recover")
		}
		send(2, false)
	})
}

func TestSplitIngressTrackedCallerKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, p := ingressFixture(t, 0)
		d.ingress.update(&p, time.Now())
		salt := []byte("fixture")
		sum := sha256.Sum256(append(salt, []byte("abc")...))
		keys := []syncv1.CallerKeyEntry{{Enabled: true, Subject: "k1", Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(sum[:])}}
		d.callerKeys.Replace(syncv1.CallerKeySnapshot{Generation: 1, Version: syncv1.CallerKeyContentVersion(keys), Keys: keys}, time.Now())
		d.ingress.updateKeys(d.callerKeys.Proof())
		auth, err := (apikey.Factory{Store: d.callerKeys}).Create(t.Context(), []byte(`{"useGlobalKeys":true,"keys":{"static":"k2"}}`))
		if err != nil {
			t.Fatal(err)
		}
		dynamic, finish := d.ingress.track(t.Context())
		defer finish()
		inline, release := d.ingress.track(t.Context())
		defer release()
		for token, ctx := range map[string]context.Context{"abc": dynamic, "static": inline} {
			result, err := auth.(plugin.Authenticator).Authenticate(ctx, plugin.AuthInput{Headers: map[string]string{"Authorization": "Bearer " + token}})
			if err != nil || result.Rejected || !attempt.CanSend(ctx) {
				t.Fatalf("auth %+v %v", result, err)
			}
		}
		d.ingress.updateKeys(2, time.Now().Add(5*time.Second))
		synctest.Wait()
		if dynamic.Err() == nil || attempt.CanSend(dynamic) || !attempt.CanSend(inline) {
			t.Fatal("key replacement did not isolate the old authorization")
		}
	})
}

type observedQuota struct {
	plugin.RequestAdmittor
	renewed atomic.Int32
}

func (o *observedQuota) RenewLease(ctx context.Context, l plugin.Lease, key string) (plugin.Lease, error) {
	next, err := o.RequestAdmittor.RenewLease(ctx, l, key)
	if err == nil {
		o.renewed.Add(1)
	}
	return next, err
}

// TestSplitIngressStopTimeline uses one monotonic clock for three distinct
// observations. Replace synthetic t0 with a durable ledger commit observation
// in a deployment drill. A DELETE response is not that observation.
func TestSplitIngressStopTimeline(t *testing.T) {
	received, stopped := make(chan time.Time, 1), make(chan time.Time, 1)
	var count atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		received <- time.Now()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		stopped <- time.Now()
	}))
	defer backend.Close()
	d, p := ingressFixture(t, splitTimerLead)
	t0 := d.ingress.view.ValidUntil().Add(-4900 * time.Millisecond)
	time.Sleep(time.Until(t0.Add(time.Second)))
	d.ingress.update(&p, time.Now())
	// Record the invocation, not the later wake-up of a Done observer.
	started := make(chan time.Time, 1)
	g := &d.ingress
	g.mu.Lock()
	original := g.streams.cancel
	cutoff := g.streams.deadline
	g.streams.cancel = func() { started <- time.Now(); original() }
	g.mu.Unlock()
	request, done := g.track(t.Context())
	defer done()
	limiter, err := (quota.Factory{}).Create(request, []byte(`{"maxConcurrent":1,"ttlSeconds":5}`))
	if err != nil {
		t.Fatal(err)
	}
	defer limiter.Close(t.Context())
	owner := &observedQuota{RequestAdmittor: limiter.(plugin.RequestAdmittor)}
	coordinator := attempt.NewCoordinator(request, "fixture", nil, attempt.Authorization{})
	defer func() {
		if err := coordinator.Finish(t.Context(), plugin.FinishReasonCanceled); err != nil {
			t.Error(err)
		}
	}()
	if err := coordinator.RequestAdmit(request, "quota", "builtin", owner, func(ctx context.Context, key string) (plugin.AdmitResult, error) {
		return owner.RequestAdmit(ctx, plugin.RequestAdmitInput{IdempotencyKey: key})
	}); err != nil {
		t.Fatal(err)
	}
	ctx := coordinator.Maintain(request)
	client := transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true, RequestTimeout: 6 * time.Second})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, backend.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, _, err := client.Execute(ctx, transport.Attempt{Request: req, Revalidate: func(string, string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	wait := func(events <-chan time.Time) time.Time {
		t.Helper()
		select {
		case at := <-events:
			return at
		case <-time.After(5 * time.Second):
			t.Fatal("missing timeline event")
			return time.Time{}
		}
	}
	accepted := wait(received)
	launched := wait(started)
	ended := wait(stopped)
	t.Logf("synthetic t0 offsets: accepted=%v cutoff=%v cancel=%v backend_exit=%v timer_lag=%v cancel_to_exit=%v renewals=%d", accepted.Sub(t0), cutoff.Sub(t0), launched.Sub(t0), ended.Sub(t0), launched.Sub(cutoff), ended.Sub(launched), owner.renewed.Load())
	if count.Load() != 1 || owner.renewed.Load() == 0 || !accepted.Before(cutoff) || launched.Before(cutoff) || launched.After(g.view.ValidUntil().Add(-splitReserve)) || ended.Before(launched) || ended.After(g.view.ValidUntil()) || ended.Sub(launched) > splitStopBudget {
		t.Fatal("loopback cancellation timeline outside test budget")
	}
}
