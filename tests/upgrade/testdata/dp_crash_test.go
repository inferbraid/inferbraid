package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestDPCrash(t *testing.T) {
	_, base, version, _ := drillPostgres(t)
	dsn := isolatedPostgresDSN(t, base)
	dir := t.TempDir()
	certs := testutil.NewTestCertificates(t)
	cp, adminURL, control := startControlProcess(t, app.ServeOptions{
		Mode: "cp", Production: true, ReleaseGroup: integrationGroup, StoreDSN: dsn,
		TLSCertFile: certs.ServerCertPath, TLSKeyFile: certs.ServerKeyPath, TLSCAFile: certs.CAPath,
		WrappingKeyFile:   writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32)),
		AdminTokenFile:    writeFixture(t, dir, "admin.token", []byte(adminToken)),
		OperatorTokenFile: writeFixture(t, dir, "operator.token", []byte(operatorToken)),
	}, "crash-cp")
	probe := mtlsClient(certs.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	admin := mtlsClient(certs.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	waitProcessStatus(t, probe, adminURL+"/readyz", cp, 200)
	assertStoreDriver(t, admin, adminURL, "postgres")
	read := sessionEvidenceReader(t, dsn)
	final := mockopenai.NewBarrier()
	mock := mockopenai.New(mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "before-exit"}), mockopenai.WithFinalFrameBarrier(final))
	upstream := startMock(t, mock)
	defer final.Release()
	data := &http.Client{Timeout: 15 * time.Second}
	survivor := dataPlaneOptions(t, "survivor", integrationGroup, control, certs)
	survivor.WriteTimeout = 15 * time.Second
	live, liveURL := startDataProcess(t, survivor)
	waitProcessStatus(t, data, liveURL+"/readyz", live, 503)

	// Keep the original proxy and its CP-facing certificate for the replay.
	captured := make(chan []byte, 1)
	old := &mixedLink{refresh: make(chan syncv1.Refresh, 64)}
	old.observe = func(raw []byte, msgs []syncv1.ControlMessage) {
		for _, m := range msgs {
			if m.RequestAdmission != nil {
				select {
				case captured <- bytes.Clone(raw):
				default:
				}
			}
		}
	}
	oldControl := old.start(t, certs, control)
	opt := dataPlaneOptions(t, mixedDP, integrationGroup, oldControl, certs)
	addr := reserveAddress(t)
	opt.Listen = addr.Addr().String()
	deadURL := "http://" + opt.Listen
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, kill := context.WithCancel(t.Context())
	defer kill()
	victim := runControlledChild(ctx, t, bin, opt, addr)
	waitProcessStatus(t, data, deadURL+"/readyz", victim, 503)
	writer := machineClient(t, certs)
	refs := putDeclarations(t, writer, adminURL, upstream)
	rev := publish(t, writer, adminURL, "crash-release", "", refs).CandidateRevision
	admitted := func(previous string) memberStatus {
		return waitControlStatus(t, read, admin, adminURL, "two admitted DPs", func(s controlStatus) bool {
			m := s.member(mixedDP)
			return rev != "" && s.CommittedRevision == rev && s.Summary.Admitted == 2 && s.member("survivor").admitted(rev) && m.admitted(rev) && m.SessionGeneration != previous
		}).member(mixedDP)
	}
	first := admitted("")
	waitProcessStatus(t, data, deadURL+"/readyz", victim, 200)
	waitProcessStatus(t, data, liveURL+"/readyz", live, 200)
	assertInference(t, data, deadURL, mock, callerToken, upstreamModelA)
	var replay []byte
	select {
	case replay = <-captured:
	case <-time.After(time.Second):
		t.Fatal("missing admission request")
	}
	var exchange struct {
		ConnectionID string
		Messages     []syncv1.ControlMessage
	}
	if err := json.Unmarshal(replay, &exchange); err != nil || exchange.ConnectionID == "" {
		t.Fatal("invalid captured exchange")
	}
	matched := false
	for _, m := range exchange.Messages {
		if a := m.RequestAdmission; a != nil && a.SessionGeneration == first.SessionGeneration && a.Revision == rev {
			matched = true
		}
	}
	if !matched {
		t.Fatal("captured request does not identify the original admitted session")
	}
	original := old.proof.Load()
	if original == nil || original.Watermark == nil || *original.Watermark != 0 || original.Grant.SessionGeneration != first.SessionGeneration || original.Grant.Revision != rev || original.Grant.PlanDigest == "" {
		t.Fatal("missing initial admission proof")
	}
	t.Logf("PG=%s revision=%s admitted=2 victim session=%s watermark=0 preflight calls=1", version, rev, first.SessionGeneration)

	stream := splitRevocationChat(t, data, liveURL, "mock-gpt", true)
	defer stream.Body.Close()
	reader := bufio.NewReader(stream.Body)
	line, err := reader.ReadString('\n')
	if err != nil || stream.StatusCode != 200 || !strings.Contains(line, "before-exit") || mock.ChatRequests.Load() != 2 {
		t.Fatalf("stream before exit: HTTP %d err=%v calls=%d", stream.StatusCode, err, mock.ChatRequests.Load())
	}
	select {
	case <-final.Reached():
	case <-time.After(time.Second):
		t.Fatal("stream not in flight")
	}
	start := time.Now()
	// CommandContext sends SIGKILL on cancellation. Never call graceful Stop here.
	kill()
	select {
	case exit := <-victim.process.Exited():
		var e *exec.ExitError
		if !errors.As(exit.Err, &e) || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("unexpected exit: %v", exit.Err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child did not exit")
	}
	resp, err := data.Do(splitInferenceRequest(t, deadURL, callerToken))
	if err == nil {
		resp.Body.Close()
		t.Fatalf("dead listener returned HTTP %d", resp.StatusCode)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) || mock.ChatRequests.Load() != 2 {
		t.Fatalf("dead listener: %v calls=%d", err, mock.ChatRequests.Load())
	}
	assertInference(t, data, liveURL, mock, callerToken, upstreamModelA)
	t.Logf("+%s SIGKILL victim refused calls=0 survivor HTTP=200 calls=1", time.Since(start))
	marker := adminRequest(t, admin, http.MethodPost, adminURL+"/admin/v1/revocations", "", adminv1.RevocationRequest{RequestID: "crash-marker", ReleaseGroup: integrationGroup, Kind: "credential", VersionID: "default/unused@1"})
	defer marker.Body.Close()
	var result adminv1.Revocation
	if marker.StatusCode != 202 || json.NewDecoder(marker.Body).Decode(&result) != nil || result.Watermark != "1" {
		t.Fatal("failed to advance revocations during outage")
	}

	// Pause only control traffic before the replacement's first refresh.
	next := &mixedLink{refresh: make(chan syncv1.Refresh, 64)}
	paused, resume := make(chan string, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var once sync.Once
	next.observe = func(_ []byte, msgs []syncv1.ControlMessage) {
		for _, m := range msgs {
			if f := m.Refresh; f != nil && f.Scope.Kind == syncv1.StreamRevocations {
				once.Do(func() { paused <- f.SessionGeneration; <-resume })
			}
		}
	}
	replacement, url := startDataProcess(t, dataPlaneOptions(t, mixedDP, integrationGroup, next.start(t, certs, control), certs))
	var session string
	select {
	case session = <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("missing replacement refresh")
	}
	before := read().Members[mixedDP]
	if session == "" || session == first.SessionGeneration || before.SessionGeneration != session || before.AdmissionGeneration != first.AdmissionGeneration || before.AdmissionRevision != "" || next.granted.Load() {
		t.Fatalf("unexpected pre-refresh state: %+v", before)
	}
	waitProcessStatus(t, data, url+"/readyz", replacement, 503)
	assertSplitBlocked(t, data, url, mock)
	peer := mtlsClient(certs.ClientTLSConfigWithURIs(t, dpPeerURI(integrationGroup, mixedDP)))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, oldControl+"/internal/control-sync/v1/exchange", bytes.NewReader(replay))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-InferBraid-Service-ID", mixedDP)
	req.Header.Set("X-InferBraid-Release-Group", integrationGroup)
	stale, err := peer.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Body.Close()
	var refusal struct {
		Error     string
		Admission *mixedProof
		Messages  []syncv1.ControlMessage
	}
	if stale.StatusCode != 409 || json.NewDecoder(stale.Body).Decode(&refusal) != nil || refusal.Error != "stale_or_replayed_connection" || refusal.Admission != nil || len(refusal.Messages) != 0 {
		t.Fatalf("old admission replay HTTP %d error=%s", stale.StatusCode, refusal.Error)
	}
	t.Logf("+%s replacement session=%s before refresh HTTP=503 calls=0 old admission replay=409", time.Since(start), session)
	release()
	current := admitted(first.SessionGeneration)
	waitProcessStatus(t, data, url+"/readyz", replacement, 200)
	p := next.proof.Load()
	if current.SessionGeneration != session || p == nil || p.Watermark == nil || *p.Watermark != 1 || p.Grant.Revision != rev || p.Grant.PlanDigest != original.Grant.PlanDigest || p.Grant.SessionGeneration != session || p.Grant.AdmissionGeneration != current.AdmissionGeneration {
		t.Fatal("replacement admission proof mismatch")
	}
	next.waitFloor(t, session, 0, 1)
	next.waitFloor(t, session, 1, 1)
	assertInference(t, data, url, mock, callerToken, upstreamModelA)
	t.Logf("+%s replacement HTTP=200 calls=1 watermark=%d", time.Since(start), *p.Watermark)
	final.Release()
	tail, err := io.ReadAll(reader)
	// The mock records completed requests, so the held stream must be last.
	requests := mock.Requests()
	if err != nil || strings.Contains(string(tail), "before-exit") || strings.Count(string(tail), "data: [DONE]") != 1 || !strings.HasSuffix(strings.TrimSpace(string(tail)), "data: [DONE]") || mock.ChatRequests.Load() != 4 || len(requests) != 4 || !requests[3].Stream || requests[3].Cancelled || requests[0].Stream || requests[1].Stream || requests[2].Stream {
		t.Fatalf("stream completion err=%v calls=%d", err, mock.ChatRequests.Load())
	}
	t.Logf("+%s survivor stream content=1 DONE=1 replay=0 total upstream=4", time.Since(start))
}
