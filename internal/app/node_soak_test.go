package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type soakSummary struct {
	Started                                              time.Time
	Requested                                            string
	ElapsedSeconds                                       float64
	Cycles, Sent, Upstream, Missing, Duplicate, Finished int64
	JSONOK, SSEOK, CancelOK                              int64
	CompleteStreamRate                                   float64
	MaxStopMs, MaxCleanupMs                              int64
	FailureSamples                                       []string
	Status                                               string
}

func (s *soakSummary) verdict(duration, elapsed time.Duration) string {
	if s.Cycles == 0 || elapsed < duration || s.Sent != 3*s.Cycles || s.Upstream != s.Sent ||
		s.Missing+s.Duplicate != 0 || s.Finished != s.Sent || s.JSONOK != s.Cycles || s.CancelOK != s.Cycles ||
		s.SSEOK*1000 < 999*s.Cycles || s.MaxStopMs > 5000 || s.MaxCleanupMs > 5000 {
		return "failed"
	}
	if duration < 4*time.Hour {
		return "smoke_only"
	}
	if s.Cycles < 14400 {
		return "insufficient_cycles"
	}
	return "passed_4h"
}

func TestNodeSDKSoakGate(t *testing.T) {
	s := soakSummary{Cycles: 15000, Sent: 45000, Upstream: 45000, Finished: 45000, JSONOK: 15000, SSEOK: 14985, CancelOK: 15000, MaxCleanupMs: 5000}
	if s.verdict(time.Second, time.Second) != "smoke_only" || s.verdict(4*time.Hour, 4*time.Hour) != "passed_4h" {
		t.Fatal("duration or inclusive threshold")
	}
	for _, field := range []*int64{&s.SSEOK, &s.Finished, &s.Upstream, &s.CancelOK} {
		*field--
		if s.verdict(4*time.Hour, 4*time.Hour) != "failed" {
			t.Fatal("missed failure")
		}
		*field++
	}
	s.MaxCleanupMs++
	if s.verdict(4*time.Hour, 4*time.Hour) != "failed" {
		t.Fatal("cleanup exceeded deadline")
	}
}

// One serial triplet per second. The driver and both observers share the local clock.
func TestNodeSDKSoak(t *testing.T) {
	raw := os.Getenv("INFERBRAID_SDK_DURATION")
	if raw == "" {
		t.Skip("set INFERBRAID_SDK_DURATION and INFERBRAID_SDK_REPORT")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 {
		t.Fatal("invalid soak duration")
	}
	dir := os.Getenv("INFERBRAID_SDK_REPORT")
	if !filepath.IsAbs(dir) {
		t.Fatal("provide a new absolute report directory")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	type finish struct {
		reason plugin.FinishReason
		at     int64
	}
	finished := make(chan finish, 4)
	var calls, finishes atomic.Int64
	lease := &publicationLease{observe: func(reason plugin.FinishReason) {
		finishes.Add(1)
		select {
		case finished <- finish{reason, time.Now().UnixMilli()}:
		default:
		}
	}}
	rt, gateway, publish := publicationGateway(t, lease, nil)
	stopped := make(chan int64, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Messages []struct{ Content string }
			Stream   bool
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 1 {
			w.WriteHeader(400)
			return
		}
		mode, id, ok := strings.Cut(body.Messages[0].Content, " ")
		if !ok {
			w.WriteHeader(400)
			return
		}
		if !body.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, id)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", id)
		if mode == "cancel" {
			_ = http.NewResponseController(w).Flush()
			select {
			case <-r.Context().Done():
				select {
				case stopped <- time.Now().UnixMilli():
				default:
				}
			case <-time.After(7 * time.Second):
			}
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	publish("old", "", upstream.URL)
	ctx, cancel := context.WithTimeout(t.Context(), duration+time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../examples/node/soak.mjs", gateway.URL)
	cmd.Env = []string{"NO_PROXY=127.0.0.1"}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close(); cancel(); _ = cmd.Wait() }()
	decoder := json.NewDecoder(output)
	s := soakSummary{Started: time.Now(), Requested: raw, Status: "running"}
	save := func() {
		s.Upstream = calls.Load()
		s.Finished = finishes.Load()
		s.ElapsedSeconds = time.Since(s.Started).Seconds()
		if s.Cycles > 0 {
			s.CompleteStreamRate = float64(s.SSEOK) / float64(s.Cycles)
		}
		data, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(dir, "summary.tmp")
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "summary.json")); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		if t.Failed() || s.Status == "running" {
			s.Status = "failed"
		}
		save()
	}()
	save()
	sample := func(mode, reason string) {
		if len(s.FailureSamples) < 20 {
			s.FailureSamples = append(s.FailureSamples, fmt.Sprintf("%d %s %s", s.Sent, mode, reason))
		}
	}
	for time.Since(s.Started) < duration {
		cycle := s.Started.Add(time.Duration(s.Cycles) * time.Second)
		if err := rt.syncTick(ctx); err != nil {
			sample("control", "sync_failed")
			t.Fatal("sync failed")
		}
		s.Cycles++
		for _, mode := range []string{"json", "sse", "cancel"} {
			before := calls.Load()
			s.Sent++
			watchdog := time.AfterFunc(15*time.Second, cancel)
			_, err := fmt.Fprintln(input, mode, s.Sent)
			var result struct {
				OK      bool
				AbortMs int64
			}
			if err != nil || decoder.Decode(&result) != nil {
				sample(mode, "driver_error")
				t.Fatal("SDK driver failed")
			}
			watchdog.Stop()
			delta := calls.Load() - before
			if delta != 1 {
				if delta == 0 {
					s.Missing++
				} else {
					s.Duplicate += delta - 1
				}
				sample(mode, "upstream_count")
				t.Fatal("unexpected upstream count")
			}
			var f finish
			select {
			case f = <-finished:
			case <-time.After(6 * time.Second):
				sample(mode, "missing_finish")
				t.Fatal("missing lease finish")
			}
			if mode == "cancel" {
				var stop int64
				select {
				case stop = <-stopped:
				case <-time.After(6 * time.Second):
					sample(mode, "missing_stop")
					t.Fatal("missing upstream cancellation")
				}
				if result.AbortMs <= 0 || stop < result.AbortMs || f.at < result.AbortMs {
					sample(mode, "invalid_abort")
					t.Fatal("invalid abort timing")
				}
				s.MaxStopMs = max(s.MaxStopMs, stop-result.AbortMs)
				s.MaxCleanupMs = max(s.MaxCleanupMs, f.at-result.AbortMs)
				if !result.OK || f.reason != plugin.FinishReasonCanceled || s.MaxStopMs > 5000 || s.MaxCleanupMs > 5000 {
					sample(mode, "cancel_or_deadline")
					t.Fatal("cancellation failed")
				}
				s.CancelOK++
			} else if !result.OK || f.reason != plugin.FinishReasonCompleted {
				sample(mode, "incomplete")
			} else if mode == "json" {
				s.JSONOK++
			} else {
				s.SSEOK++
			}
		}
		if s.Cycles%60 == 0 {
			save()
		}
		time.Sleep(min(time.Second-time.Since(cycle), duration-time.Since(s.Started)))
	}
	save()
	s.Status = s.verdict(duration, time.Since(s.Started))
	if s.Status != "smoke_only" && s.Status != "passed_4h" {
		t.Fatal(s.Status)
	}
}
