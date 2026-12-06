package transport_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRoundTripSent(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)

	c := transport.NewHTTPClient(time.Second)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, state, err := c.RoundTrip(req.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if state != plugin.SendStateSent {
		t.Fatalf("send state = %q", state)
	}
}

func TestRoundTripCanceledBeforeSendNotSent(t *testing.T) {
	t.Parallel()
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(block)
		srv.Close()
	})

	c := transport.NewHTTPClient(time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, state, err := c.RoundTrip(ctx, req)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if state != plugin.SendStateNotSent {
		t.Fatalf("send state = %q want not_sent", state)
	}
}

func TestRoundTripCancelAfterWriteUnknown(t *testing.T) {
	t.Parallel()
	handlerStarted := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(handlerStarted)
		_, _ = io.ReadAll(r.Body)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	c := &transport.HTTPClient{Client: &http.Client{Transport: http.DefaultTransport}}
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewBufferString("payload"))
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var state plugin.SendState
	var roundErr error
	go func() {
		defer close(done)
		var resp *http.Response
		resp, state, roundErr = c.RoundTrip(ctx, req)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-handlerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	cancel()
	<-done
	if roundErr == nil || !errors.Is(roundErr, context.Canceled) {
		t.Fatalf("err = %v", roundErr)
	}
	if state != plugin.SendStateUnknown {
		t.Fatalf("send state = %q want unknown", state)
	}
}

func TestExecuteRejectsLoopbackBeforeSending(t *testing.T) {
	t.Parallel()
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls++
	}))
	t.Cleanup(srv.Close)

	client := transport.NewHTTPClient(time.Second)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, evidence, err := client.Execute(context.Background(), transport.Attempt{
		Request:          req,
		TargetID:         "endpoint-a",
		TargetGeneration: "generation-1",
		Revalidate: func(id, generation string) bool {
			return id == "endpoint-a" && generation == "generation-1"
		},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, attempt.ErrTargetRejected) {
		t.Fatalf("err = %v", err)
	}
	if evidence.State != plugin.SendStateNotSent || evidence.NotSentReason != attempt.NotSentAddressDenied {
		t.Fatalf("evidence = %#v", evidence)
	}
	if calls != 0 {
		t.Fatalf("upstream calls = %d", calls)
	}
}

func TestExecuteAllowsLoopbackAndInjectsCredentialAfterValidation(t *testing.T) {
	t.Parallel()
	var gotAuth, gotAPIKey, gotCookie string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("X-Api-Key")
		gotCookie = r.Header.Get("Cookie")
	}))
	t.Cleanup(srv.Close)

	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: time.Second,
		AllowLoopback:  true,
		Resolver:       net.DefaultResolver,
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer caller")
	req.Header.Set("X-Api-Key", "caller-secret")
	req.Header.Set("Cookie", "session=caller-secret")
	resp, evidence, err := client.Execute(context.Background(), transport.Attempt{
		Request:          req,
		TargetID:         "endpoint-a",
		TargetGeneration: "generation-1",
		Revalidate:       func(_, _ string) bool { return true },
		CallerAuthFields: []string{"X-Api-Key"},
		Credential:       &transport.Credential{Header: "Authorization", Value: "Bearer upstream"},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		t.Fatal(err)
	}
	if evidence.State != plugin.SendStateSent {
		t.Fatalf("evidence = %#v", evidence)
	}
	if gotAuth != "Bearer upstream" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if gotAPIKey != "" {
		t.Fatalf("x-api-key leaked upstream: %q", gotAPIKey)
	}
	if gotCookie != "" {
		t.Fatalf("cookie leaked upstream: %q", gotCookie)
	}
}

func TestExecuteRejectsChangedGeneration(t *testing.T) {
	t.Parallel()
	client := transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, evidence, err := client.Execute(context.Background(), transport.Attempt{
		Request:          req,
		TargetID:         "endpoint-a",
		TargetGeneration: "old",
		Revalidate:       func(_, generation string) bool { return generation == "new" },
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, attempt.ErrTargetRejected) {
		t.Fatalf("err = %v", err)
	}
	if evidence.NotSentReason != attempt.NotSentTargetChanged {
		t.Fatalf("evidence = %#v", evidence)
	}
}

func TestExecutePinsValidatedAddressWhenDNSRebinds(t *testing.T) {
	t.Parallel()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
	}))
	t.Cleanup(srv.Close)
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resolver := &sequencedResolver{answers: [][]netip.Addr{
		{netip.MustParseAddr("127.0.0.1")},
		{netip.MustParseAddr("203.0.113.50")},
	}}
	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: time.Second,
		ConnectTimeout: 200 * time.Millisecond,
		AllowLoopback:  true,
		Resolver:       resolver,
	})
	target := "http://rebind.example.test:" + parsed.Port() + "/v1/chat"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer caller")
	resp, evidence, err := client.Execute(context.Background(), transport.Attempt{
		Request:          req,
		TargetID:         "endpoint-a",
		TargetGeneration: "generation-1",
		Revalidate:       func(_, _ string) bool { return true },
		Credential:       &transport.Credential{Value: "Bearer upstream"},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		t.Fatal(err)
	}
	if evidence.State != plugin.SendStateSent {
		t.Fatalf("evidence = %#v", evidence)
	}
	if gotAuth != "Bearer upstream" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if calls := resolver.lookups(); calls != 1 {
		t.Fatalf("resolver calls = %d", calls)
	}
}

func TestExecuteRejectsPrivateResolutionBeforeDial(t *testing.T) {
	t.Parallel()
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls++
	}))
	t.Cleanup(srv.Close)
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resolver := &sequencedResolver{answers: [][]netip.Addr{
		{netip.MustParseAddr("10.1.2.3"), netip.MustParseAddr("203.0.113.10")},
		{netip.MustParseAddr("127.0.0.1")},
	}}
	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: time.Second,
		AllowLoopback:  true,
		Resolver:       resolver,
	})
	target := "http://rebind.example.test:" + parsed.Port() + "/"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, evidence, err := client.Execute(context.Background(), transport.Attempt{
		Request:          req,
		TargetID:         "endpoint-a",
		TargetGeneration: "generation-1",
		Revalidate:       func(_, _ string) bool { return true },
		Credential:       &transport.Credential{Value: "Bearer upstream"},
	})
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, attempt.ErrTargetRejected) {
		t.Fatalf("err = %v", err)
	}
	if evidence.State != plugin.SendStateNotSent || evidence.NotSentReason != attempt.NotSentAddressDenied {
		t.Fatalf("evidence = %#v", evidence)
	}
	if calls != 0 {
		t.Fatalf("upstream calls = %d", calls)
	}
	if lookups := resolver.lookups(); lookups != 1 {
		t.Fatalf("resolver calls = %d", lookups)
	}
}

type sequencedResolver struct {
	mu      sync.Mutex
	calls   int
	answers [][]netip.Addr
}

func (r *sequencedResolver) lookups() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *sequencedResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	index := r.calls - 1
	if index >= len(r.answers) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.50")}, nil
	}
	return append([]netip.Addr(nil), r.answers[index]...), nil
}
