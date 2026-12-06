package transport_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
)

func TestStreamingRoundTripBoundsNonSSEBody(t *testing.T) {
	// The budget has to survive scheduler delay during a full parallel run, and
	// stay well inside the caller deadline. The assertion is which context
	// cancels the body, not a 100ms timer.
	const budget = 5 * time.Second
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	client := transport.NewHTTPClient(budget)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, _, err := client.RoundTripStreaming(ctx, request, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	got, err := io.ReadAll(response.Body)
	if !errors.Is(err, context.DeadlineExceeded) || string(got) != `{"result":` || ctx.Err() != nil {
		t.Fatalf("body = %q, err = %v, caller context = %v", got, err, ctx.Err())
	}
}

func TestStreamingRoundTripBoundsSSEBodyWithTotalBudget(t *testing.T) {
	const budget = 5 * time.Second
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			select {
			case <-r.Context().Done():
				return
			default:
				_, _ = io.WriteString(w, "data: tick\n\n")
				w.(http.Flusher).Flush()
				time.Sleep(10 * time.Millisecond)
			}
		}
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	client := transport.NewHTTPClient(budget)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, _, err := client.RoundTripStreaming(ctx, request, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	start := time.Now()
	_, err = io.ReadAll(response.Body)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("err = %v, caller context = %v", err, ctx.Err())
	}
	// A missing stream budget would run until the caller deadline. Allow delay
	// after the timer fires, but not the rest of that deadline.
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("SSE outlived total budget: %s", elapsed)
	}
}

func TestStreamingRoundTripBoundsResponseHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client := transport.NewHTTPClient(time.Second)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, _, err := client.RoundTripStreaming(ctx, request, time.Second)
	if response != nil {
		_ = response.Body.Close()
	}
	if response != nil || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("response = %v, err = %v, caller context = %v", response, err, ctx.Err())
	}
}
