package httpserver_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type failingObserver struct {
	err error
	ack plugin.EventAck
}

func (f failingObserver) Close(context.Context) error { return nil }
func (f failingObserver) ConsumeEvents(context.Context, plugin.EventBatch) (plugin.EventAck, error) {
	return f.ack, f.err
}

func TestObserverFailureCounters(t *testing.T) {
	for _, test := range []struct {
		name                              string
		observer                          failingObserver
		invalid, timeout, failed, dropped uint64
	}{
		{"carrier invalid", failingObserver{err: plugin.NewError(plugin.KindInvalidOutput, "invalid_event_ack", "invalid")}, 2, 0, 0, 0},
		{"negative", failingObserver{ack: plugin.EventAck{Accepted: 2, Dropped: -1}}, 2, 0, 0, 0},
		{"mismatch", failingObserver{}, 2, 0, 0, 0},
		{"deadline", failingObserver{err: context.DeadlineExceeded}, 0, 2, 0, 0},
		{"plugin timeout", failingObserver{err: plugin.NewError(plugin.KindTimeout, "timeout", "timeout")}, 0, 2, 0, 0},
		{"error", failingObserver{err: errors.New("transport")}, 0, 0, 2, 0},
		{"valid drop", failingObserver{ack: plugin.EventAck{Dropped: 1}}, 0, 0, 0, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[]}`))
			}))
			defer upstream.Close()
			server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: test.observer})
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, chatRequest())
			waitForObserverDeliveries(t, server)
			got := server.ObserverAckStats()
			if rec.Code != 200 || got.InvalidAcks != test.invalid || got.Timeouts != test.timeout || got.Errors != test.failed || got.PluginDropped != test.dropped || got.LocalDropped != 0 {
				t.Fatalf("status %d counters %+v", rec.Code, got)
			}
		})
	}
}
