package app

import (
	"context"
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
)

func ingressFixture(t *testing.T) (*splitDataPlane, admissionProof) {
	t.Helper()
	d, err := newSplitDataPlane(ServeOptions{ServiceID: "dp", ReleaseGroup: "group"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.client.Close(); _ = d.engine.host.Close(context.Background()) })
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
		d, p := ingressFixture(t)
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
		time.Sleep(4 * time.Second)
		d.ingress.update(&p, time.Now())
		check(true)
		time.Sleep(time.Second)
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
		d.ingress.update(nil, time.Time{})
		check(false)
		d.ingress.update(&p, time.Now())
		check(true)
		d.client.BeginSession()
		check(false)
	})
}

func TestSplitIngressExistingHTTP2Connection(t *testing.T) {
	d, p := ingressFixture(t)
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
