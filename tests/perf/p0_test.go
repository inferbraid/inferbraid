package perf_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inferbraid/inferbraid/tests/perf"
)

const contentFrame = "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"

func TestP0Truncated(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "500")
		fmt.Fprint(w, contentFrame)
	}))
	defer s.Close()
	if got := doChat(t.Context(), s.Client(), s.URL, "", "", true); got.Err == nil || !got.ReadError || !got.Truncated || got.FirstContent == 0 {
		t.Errorf("accepted partial read %+v", got)
	}
}

func TestP0Units(t *testing.T) {
	got := perf.SampleSelfResources()
	var u unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &u); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" && got.RSSBytes > u.Maxrss {
		t.Errorf("RSS %d > Darwin peak %d", got.RSSBytes, u.Maxrss)
	}
	if p := perf.Summarize([]perf.LatencySample{{Total: 1}, {Total: 2}}, time.Second).LatencyP95; p != 2 {
		t.Errorf("P95=%v", p)
	}
}

func TestP0ResponseSemantics(t *testing.T) {
	const usage = "data: {\"choices\":[],\"usage\":{\"completion_tokens\":32}}\n\n"
	const done = "data: [DONE]\n\n"
	const empty = "data: {\"choices\":[{\"delta\":{\"content\":\"\"}}]}\n\n"
	const completion = `{"choices":[{"message":{"content":"text"}}],"usage":{"completion_tokens":32}}`
	for _, tc := range []struct {
		name, body    string
		stream, valid bool
		frames        int
	}{
		{"json32", completion, false, true, 0},
		{"jsonTrailing", completion + "x", false, false, 0},
		{"jsonInvalid", `{"choices":[{"message":{}}]}`, false, false, 0},
		{"emptyOnly", empty + done, true, false, 0},
		{"single32", empty + contentFrame + usage + done, true, true, 1},
		{"multiple", contentFrame + contentFrame + usage + done, true, true, 2},
		{"missingUsage", contentFrame + contentFrame + done, true, true, 2},
		{"oneToken", contentFrame + contentFrame + strings.Replace(usage, "32", "1", 1) + done, true, true, 2},
		{"noDone", contentFrame, true, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sample perf.LatencySample
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.body))}
			sample.Err = readChat(resp, tc.stream, time.Now(), &sample)
			if (sample.Err == nil) != tc.valid || sample.ContentFrames != tc.frames || sample.FirstByte <= 0 {
				t.Fatal(sample)
			}
			if !tc.valid {
				return
			}
			if tc.stream != (sample.FirstContent > 0 && sample.Terminal >= sample.FirstContent) {
				t.Fatal(sample)
			}
			if strings.Contains(tc.body, "32") && (sample.OutputTokens == nil || *sample.OutputTokens != 32) {
				t.Fatal(sample)
			}
			d, ok := sample.FrameTPOT()
			if ok != (tc.name == "multiple") || ok && d != (sample.LastContent-sample.FirstContent)/31 {
				t.Fatal(sample)
			}
		})
	}
}

func TestP0Window(t *testing.T) {
	w := candidateWorkload{RequestRateRPS: 2, Concurrency: 2, WindowSeconds: 1, LongStreamShare: 1, InputTokenLengths: []int{1, 2}, OutputTokenLengths: []int{1, 2}}
	result, err := w.measure(t.Context(), 2*time.Second, func(_ context.Context, _ bool, n, _ int) candidateSample {
		var s candidateSample
		if n == 2 {
			time.Sleep(600 * time.Millisecond)
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(contentFrame))}
			s.Err = readChat(resp, true, time.Now(), &s.LatencySample)
		}
		return s
	})
	if err != nil || len(result.samples) != 2 || result.streamCuts != 1 {
		t.Fatal(result, err)
	}
	last := result.samples[1]
	stats := perf.Summarize(result.samples, w.window())
	if last.PlannedOffset != 500*time.Millisecond || last.Total+last.PlannedOffset <= w.window() || stats.OK != 1 || stats.Throughput != 1 || stats.Complete(2) {
		t.Fatal(last, stats)
	}
}

func TestP0LateSuccess(t *testing.T) {
	w := candidateWorkload{RequestRateRPS: 1, Concurrency: 1, WindowSeconds: 1, LongStreamShare: 1, InputTokenLengths: []int{1, 1}, OutputTokenLengths: []int{1, 1}}
	result, err := w.measure(t.Context(), 100*time.Millisecond, func(ctx context.Context, _ bool, _, _ int) candidateSample {
		<-ctx.Done()
		return candidateSample{perf.LatencySample{Terminal: 101 * time.Millisecond}}
	})
	if err != nil || !result.samples[0].TimedOut || result.samples[0].Terminal == 0 || result.samples[0].Err == nil {
		t.Fatal(result, err)
	}
}

func TestP0EmptyFirstFrame(t *testing.T) {
	const empty = `data: {"choices":[{"delta":{}}]}

`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, empty)
		w.(http.Flusher).Flush()
		time.Sleep(20 * time.Millisecond)
		fmt.Fprint(w, contentFrame, "data: [DONE]\n\n")
	}))
	defer s.Close()
	got := doChat(t.Context(), s.Client(), s.URL, "", "", true)
	if got.Err != nil || got.FirstContent <= got.FirstByte || got.Terminal < got.FirstContent || got.ContentFrames != 1 {
		t.Fatal(got)
	}
}
