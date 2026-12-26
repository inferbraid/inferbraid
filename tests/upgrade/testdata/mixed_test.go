package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestMixedUpgrade(t *testing.T) {
	if os.Getenv("MIXED_EXPECT_REJECTION") == "1" {
		t.Run("CP_A_DP_B_rejection", func(t *testing.T) {
			runMixed(t, os.Getenv("MIXED_A"), os.Getenv("MIXED_B"), true)
		})
		return
	}
	for _, pair := range [][2]string{{"A", "B"}, {"B", "A"}} {
		t.Run("CP_"+pair[0]+"_DP_"+pair[1], func(t *testing.T) {
			t.Parallel()
			runMixed(t, os.Getenv("MIXED_"+pair[0]), os.Getenv("MIXED_"+pair[1]), false)
		})
	}
}

func mixedProcess(t *testing.T, bin string, opt app.ServeOptions, listeners ...net.Listener) *processHandle {
	t.Helper()
	return runControlledChild(context.Background(), t, bin, opt, listeners...)
}

func runControlledChild(ctx context.Context, t *testing.T, bin string, opt app.ServeOptions, listeners ...net.Listener) *processHandle {
	t.Helper()
	payload, err := json.Marshal(opt)
	if err != nil {
		t.Fatal(err)
	}
	p := testutil.NewControlledProcess(ctx, t, bin, "-test.run=^TestInferBraidProcess$")
	p.SetEnv([]string{helperEnvironment + "=1", optionsEnvironment + "=" + string(payload), "TMPDIR=" + t.TempDir()})
	output := new(bytes.Buffer)
	p.SetOutput(output, output)
	for _, l := range listeners {
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	return &processHandle{process: p, output: output}
}

type mixedProof struct {
	Grant     syncv1.AdmissionGranted
	Watermark *uint64 `json:"revocationWatermark"`
}

// Observe the DP's own minimum watermark on refresh. Terminate both TLS
// legs with disposable identities and drop exchanges during the partition.
type mixedLink struct {
	observe              func([]byte, []syncv1.ControlMessage)
	wrongAppliedSession  bool
	expectExchangeDenied bool
	exchangeStatus       atomic.Int64
	staleApplied         atomic.Bool
	legacyHello          atomic.Bool
	denied               atomic.Bool
	granted              atomic.Bool
	offline              atomic.Bool
	proof                atomic.Pointer[mixedProof]
	dropped              atomic.Int64
	refresh              chan syncv1.Refresh
}

const mixedDP = "mixed-dp"

func (l *mixedLink) start(t *testing.T, certs *testutil.TestCertificates, control string) string {
	return l.startFor(t, certs, control, mixedDP)
}

func (l *mixedLink) startFor(t *testing.T, certs *testutil.TestCertificates, control, id string) string {
	target, err := url.Parse(control)
	if err != nil {
		t.Fatal(err)
	}
	identity := dpPeerURI(integrationGroup, id)
	proxy := httputil.NewSingleHostReverseProxy(target)
	transport := &http.Transport{TLSClientConfig: certs.ClientTLSConfigWithURIs(t, identity)}
	proxy.Transport = transport
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.URL.Path != "/internal/control-sync/v1/exchange" {
			return nil
		}
		l.exchangeStatus.Store(int64(resp.StatusCode))
		if l.expectExchangeDenied && resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("recovery exchange returned HTTP %d, want 503", resp.StatusCode)
		}
		if resp.StatusCode != 200 {
			return nil
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		var msg struct {
			Admission *mixedProof
			Messages  []syncv1.ControlMessage
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return err
		}
		if msg.Admission != nil {
			l.granted.Store(true)
		}
		for _, m := range msg.Messages {
			if n := m.Nack; n != nil && n.Stage == "applied" && n.Reason == "stale_session" {
				l.staleApplied.Store(true)
			}
			if m.AdmissionGranted != nil {
				l.granted.Store(true)
			}
			if n := m.Nack; n != nil && n.Stage == "admission" && n.Reason == "split_ingress_required" {
				l.denied.Store(true)
			}
		}
		l.proof.Store(msg.Admission)
		return nil
	}
	t.Cleanup(transport.CloseIdleConnections)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uris := r.TLS.PeerCertificates[0].URIs
		if len(uris) != 1 || uris[0].String() != identity {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if l.offline.Load() {
			l.dropped.Add(1)
			panic(http.ErrAbortHandler)
		}
		if r.URL.Path == "/internal/control-sync/v1/exchange" {
			var exchange struct{ Messages []syncv1.ControlMessage }
			var body bytes.Buffer
			if err := json.NewDecoder(io.TeeReader(r.Body, &body)).Decode(&exchange); err != nil {
				t.Errorf("invalid exchange: %v", err)
				w.WriteHeader(400)
				return
			}
			if l.observe != nil {
				l.observe(body.Bytes(), exchange.Messages)
			}
			r.Body = io.NopCloser(io.MultiReader(&body, r.Body))
			for _, message := range exchange.Messages {
				if l.wrongAppliedSession && message.Applied != nil {
					// Fault only the ACK generation. Keep admission requests and CP responses intact.
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(body.Bytes(), &fields); err != nil {
						t.Error(err)
						return
					}
					message.Applied.SessionGeneration = "stale-session"
					messages, err := json.Marshal(exchange.Messages)
					fields["messages"] = messages
					if err != nil {
						t.Error(err)
						return
					}
					edited, marshalErr := json.Marshal(fields)
					if marshalErr != nil {
						t.Error(marshalErr)
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(edited))
					r.ContentLength = int64(len(edited))
					r.Header.Del("Content-Length")
				}
				if h := message.Hello; h != nil && h.InstanceID == id && !slices.Contains(h.Capabilities, "split-ingress@v1") {
					l.legacyHello.Store(true)
				}
				if f := message.Refresh; f != nil && f.Scope.Kind == syncv1.StreamRevocations {
					select {
					case l.refresh <- *f:
					default:
						t.Error("refresh evidence overflow")
					}
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	server.TLS = certs.ServerTLSConfig()
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.URL
}

func (l *mixedLink) waitFloor(t *testing.T, session string, minimum, want uint64) {
	t.Helper()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case f := <-l.refresh:
			v, err := strconv.ParseUint(f.Version, 10, 64)
			if err != nil || f.Scope.ReleaseGroup != integrationGroup || v < minimum || v > want {
				t.Fatalf("invalid DP refresh floor %q, range [%d,%d]", f.Version, minimum, want)
			}
			if f.SessionGeneration == session {
				t.Logf("DP session=%s refresh minimum=%d", session, v)
				return
			}
		case <-timeout.C:
			t.Fatalf("no DP refresh through %d for session %s", want, session)
		}
	}
}

func runMixed(t *testing.T, cpBin, dpBin string, expectRejection bool) {
	dir := t.TempDir()
	certs := testutil.NewTestCertificates(t)
	a, c, d := reserveAddress(t), reserveAddress(t), reserveAddress(t)
	cpOpt := app.ServeOptions{
		Mode: "cp", ServiceID: "mixed-cp", Production: true, ReleaseGroup: integrationGroup,
		StoreDSN: "sqlite://" + filepath.Join(dir, "fresh.db"), AdminListen: a.Addr().String(), ControlListen: c.Addr().String(),
		TLSCertFile: certs.ServerCertPath, TLSKeyFile: certs.ServerKeyPath, TLSCAFile: certs.CAPath,
		WrappingKeyFile:   writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32)),
		AdminTokenFile:    writeFixture(t, dir, "admin.token", []byte(adminToken)),
		OperatorTokenFile: writeFixture(t, dir, "operator.token", []byte(operatorToken)),
	}
	cp := mixedProcess(t, cpBin, cpOpt, a, c)
	adminURL := "https://" + cpOpt.AdminListen
	probe := mtlsClient(certs.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	admin := mtlsClient(certs.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	waitProcessStatus(t, probe, adminURL+"/readyz", cp, 200)
	revoke := func(n int) {
		resp := adminRequest(t, admin, http.MethodPost, adminURL+"/admin/v1/revocations", "", adminv1.RevocationRequest{
			RequestID: fmt.Sprintf("mixed-%d", n), ReleaseGroup: integrationGroup, Kind: "credential", VersionID: fmt.Sprintf("default/unused@%d", n)})
		defer resp.Body.Close()
		var result adminv1.Revocation
		if resp.StatusCode != 202 || json.NewDecoder(resp.Body).Decode(&result) != nil || result.Watermark != strconv.Itoa(n) {
			t.Fatalf("revocation %d: status=%d watermark=%s", n, resp.StatusCode, result.Watermark)
		}
	}
	revoke(1)
	link := &mixedLink{refresh: make(chan syncv1.Refresh, 64)}
	dpOpt := dataPlaneOptions(t, mixedDP, integrationGroup, link.start(t, certs, "https://"+cpOpt.ControlListen), certs)
	dpOpt.Listen = d.Addr().String()
	dp := mixedProcess(t, dpBin, dpOpt, d)
	dataURL := "http://" + dpOpt.Listen
	data := &http.Client{Timeout: 3 * time.Second}
	waitProcessStatus(t, data, dataURL+"/readyz", dp, 503)
	mock := mockopenai.New()
	writer := machineClient(t, certs)
	refs := putDeclarations(t, writer, adminURL, startMock(t, mock))
	rev := publish(t, writer, adminURL, "mixed-release", "", refs).CandidateRevision
	read := sessionEvidenceReader(t, cpOpt.StoreDSN)
	admitted := func(previous string) memberStatus {
		return waitControlStatus(t, read, admin, adminURL, "CP confirmed Apply and admission", func(s controlStatus) bool {
			if link.denied.Load() {
				t.Fatal("MIXING BLOCKED: admission rejected with split_ingress_required")
			}
			m := s.member(mixedDP)
			return rev != "" && s.CommittedRevision == rev && m.admitted(rev) && m.SessionGeneration != previous
		}).member(mixedDP)
	}

	check := func(phase string, expected int) {
		ready, err := probeGET(t, data, dataURL+"/readyz")
		if err != nil {
			t.Fatal(err)
		}
		_ = ready.Body.Close()
		if ready.StatusCode != expected {
			t.Errorf("%s readyz=%d, want %d", phase, ready.StatusCode, expected)
		}
		before := mock.ChatRequests.Load()
		resp := splitRevocationChat(t, data, dataURL, "mock-gpt", false)
		_ = resp.Body.Close()
		calls := mock.ChatRequests.Load() - before
		t.Logf("%s readyz=%d HTTP=%d upstream=%d", phase, ready.StatusCode, resp.StatusCode, calls)
		if resp.StatusCode != expected || (expected == 503 && calls != 0) || (expected == 200 && calls != 1) {
			t.Errorf("MIXING BLOCKED: %s requires HTTP %d and matching upstream count", phase, expected)
		}
		if expected == 200 && calls == 1 {
			requests := mock.Requests()
			last := requests[len(requests)-1]
			if last.Model != upstreamModelA || last.Header.Get("Authorization") != "" {
				t.Error("incorrect model or caller token forwarded")
			}
		}
	}
	if expectRejection {
		deadline := time.Now().Add(5 * time.Second)
		for !link.denied.Load() && !link.granted.Load() && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if !link.legacyHello.Load() || !link.denied.Load() || link.granted.Load() {
			t.Fatalf("expected split_ingress_required: legacyHello=%t denied=%t granted=%t", link.legacyHello.Load(), link.denied.Load(), link.granted.Load())
		}
		check("expected rejection", 503)
		m := read().Members[mixedDP]
		if rev == "" || m.AppliedRevision != rev || m.SessionGeneration == "" || m.AdmissionGeneration != "" || m.AdmissionRevision != "" || m.State == "Ready" || link.granted.Load() || mock.ChatRequests.Load() != 0 {
			t.Fatal("expected applied revision without any admission or upstream call")
		}
		t.Log("admission NACK split_ingress_required verified; this pair cannot serve traffic")
		return
	}
	first := admitted("")
	link.waitFloor(t, first.SessionGeneration, 0, 1)
	validate := func(previous, current memberStatus, floor uint64) {
		generation := func(v string) uint64 {
			if v == "" {
				return 0
			}
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil || n == 0 {
				t.Fatalf("invalid generation %q", v)
			}
			return n
		}
		if generation(current.SessionGeneration) <= generation(previous.SessionGeneration) ||
			generation(current.AdmissionGeneration) < generation(previous.AdmissionGeneration) {
			t.Error("stale session or admission regression")
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			p := link.proof.Load()
			if p != nil && p.Watermark != nil && *p.Watermark == floor && p.Grant.SessionGeneration == current.SessionGeneration &&
				p.Grant.AdmissionGeneration == current.AdmissionGeneration && p.Grant.Revision == rev && p.Grant.PlanDigest != "" {
				t.Logf("wire admission session=%s generation=%s watermark=%d", current.SessionGeneration, current.AdmissionGeneration, floor)
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("MIXING BLOCKED: no matching admission proof (present=%t)", p != nil)
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		// Allow the client to process the observed exchange before probing.
		time.Sleep(250 * time.Millisecond)
	}
	validate(memberStatus{}, first, 1)
	check("connected", 200)
	partition := func() {
		before := link.dropped.Load()
		link.offline.Store(true)
		deadline := time.Now().Add(3 * time.Second)
		for link.dropped.Load() == before && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if link.dropped.Load() == before {
			t.Fatal("partition not observed")
		}
		waitProcessStatus(t, data, dataURL+"/readyz", dp, 503)
	}
	partition()
	revoke(2)
	time.Sleep(6 * time.Second)
	check("partition after freshness expiry", 503)
	time.Sleep(25 * time.Second)
	check("partition after ingress expiry", 503)
	link.offline.Store(false)
	next := admitted(first.SessionGeneration)
	link.waitFloor(t, next.SessionGeneration, 1, 2)
	validate(first, next, 2)
	check("reconnected", 200)
	// A further session forces even long-TTL clients to report their
	// installed floor without waiting for a periodic refresh.
	partition()
	link.offline.Store(false)
	final := admitted(next.SessionGeneration)
	link.waitFloor(t, final.SessionGeneration, 2, 2)
	validate(next, final, 2)
	check("second reconnect", 200)
}

func probeGET(t *testing.T, client *http.Client, target string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}
