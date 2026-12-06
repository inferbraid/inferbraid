package testutil

import (
	"bytes"
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestVirtualClockAdvancesTimersDeterministically(t *testing.T) {
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	clock := NewVirtualClock(start)
	timer := clock.NewTimer(10 * time.Second)

	clock.Advance(9 * time.Second)
	select {
	case <-timer.C():
		t.Fatal("timer fired early")
	default:
	}

	clock.Advance(time.Second)
	if got := <-timer.C(); !got.Equal(start.Add(10 * time.Second)) {
		t.Fatalf("timer time = %s", got)
	}
}

func TestVirtualClockReportsDeadlineWhenAdvanceJumpsPastTimer(t *testing.T) {
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	clock := NewVirtualClock(start)
	timer := clock.NewTimer(5 * time.Second)
	clock.Advance(10 * time.Second)
	if got := <-timer.C(); !got.Equal(start.Add(5 * time.Second)) {
		t.Fatalf("timer time = %s, want deadline", got)
	}
}

func TestRecorderSnapshotsOrderCountersAndRedaction(t *testing.T) {
	recorder := NewRecorder("instance-1")
	recorder.SetRevision("rev-2")
	recorder.AddCounter("requests", 2)
	recorder.Record(Event{
		Direction: "send",
		Kind:      "request",
		Metadata: map[string]string{
			"Authorization": "Bearer secret",
			"model":         "local-model",
		},
	})
	recorder.Record(Event{Direction: "receive", Kind: "response"})

	snapshot := recorder.Snapshot()
	if snapshot.Revision != "rev-2" || snapshot.Counters["requests"] != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.Events[0].Sequence != 1 || snapshot.Events[1].Sequence != 2 {
		t.Fatalf("event order = %+v", snapshot.Events)
	}
	if got := snapshot.Events[0].Metadata["Authorization"]; got != RedactedValue {
		t.Fatalf("authorization = %q, want redacted", got)
	}
}

func TestRecorderKeepsMonotonicOrderWhenBounded(t *testing.T) {
	recorder := NewRecorder("bounded")
	for range 1026 {
		recorder.Record(Event{Kind: "event"})
	}
	snapshot := recorder.Snapshot()
	if len(snapshot.Events) != 1024 {
		t.Fatalf("events = %d, want 1024", len(snapshot.Events))
	}
	if snapshot.Events[0].Sequence != 3 || snapshot.Events[1023].Sequence != 1026 {
		t.Fatalf("event range = %d..%d", snapshot.Events[0].Sequence, snapshot.Events[1023].Sequence)
	}
}

func TestHeldListenerReservesAddressUntilServe(t *testing.T) {
	listener := NewLoopbackListener(t)
	addr := listener.Addr().String()

	var listenConfig net.ListenConfig
	second, err := listenConfig.Listen(context.Background(), "tcp", addr)
	if err == nil {
		_ = second.Close()
		t.Fatalf("address %s was not held", addr)
	}

	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}),
		ReadHeaderTimeout: time.Second,
	}
	listener.Serve(t, server)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func TestTempSQLiteIsUsableAndCleanedUp(t *testing.T) {
	fixture := NewTempSQLite(t)
	ctx := context.Background()
	if _, err := fixture.DB.ExecContext(ctx, `CREATE TABLE sample (value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.DB.ExecContext(ctx, `INSERT INTO sample(value) VALUES ('ok')`); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := fixture.DB.QueryRowContext(ctx, `SELECT value FROM sample`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "ok" {
		t.Fatalf("value = %q", value)
	}
}

func TestTestCertificatesVerifyServerAndClient(t *testing.T) {
	certs := NewTestCertificates(t)
	for _, path := range []string{
		certs.CAPath,
		certs.ServerCertPath,
		certs.ServerKeyPath,
		certs.ClientCertPath,
		certs.ClientKeyPath,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	serverLeaf, err := x509.ParseCertificate(certs.Server.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := serverLeaf.Verify(x509.VerifyOptions{
		DNSName: "localhost",
		Roots:   certs.CAPool,
	}); err != nil {
		t.Fatal(err)
	}
	clientLeaf, err := x509.ParseCertificate(certs.Client.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientLeaf.Verify(x509.VerifyOptions{
		Roots:     certs.CAPool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestScriptMessagesSupportsLossReorderHalfWriteAndDisconnect(t *testing.T) {
	deliveries := ScriptMessages([][]byte{
		[]byte("zero"),
		[]byte("one"),
		[]byte("two"),
		[]byte("three"),
	}, MessageFaults{
		Order:           []int{1, 0, 2, 3},
		Drop:            map[int]bool{0: true},
		HalfWrite:       map[int]int{2: 2},
		DisconnectAfter: 2,
	})
	if len(deliveries) != 2 {
		t.Fatalf("deliveries = %q", deliveries)
	}
	if !bytes.Equal(deliveries[0], []byte("one")) || !bytes.Equal(deliveries[1], []byte("tw")) {
		t.Fatalf("deliveries = %q", deliveries)
	}
}

func TestControlledProcessCapturesExit(t *testing.T) {
	if os.Getenv("TESTUTIL_PROCESS_HELPER") == "1" {
		os.Exit(7)
	}
	process := NewControlledProcess(context.Background(), t, os.Args[0], "-test.run=TestControlledProcessCapturesExit")
	process.SetEnv(append(os.Environ(), "TESTUTIL_PROCESS_HELPER=1"))
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	result := <-process.Exited()
	if result.Code != 7 {
		t.Fatalf("exit code = %d, want 7 (err=%v)", result.Code, result.Err)
	}
}
