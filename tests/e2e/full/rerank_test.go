package full_test

import (
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestRerankGateway(t *testing.T) {
	const path = "/v1/rerank"
	const valid = `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0}]}`
	var calls atomic.Int32
	send := nativeGateway(t, "rerank@builtin", "rerank.v1", "false", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string
			Documents []string
		}
		if r.URL.Path != path || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "mock-a" || len(req.Documents) != 2 {
			t.Error("unexpected upstream request")
		}
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			_, _ = io.WriteString(w, valid)
		case 2:
			_, _ = io.WriteString(w, `{"results":[{"index":1,"relevance_score":1},{"index":1,"relevance_score":0}]}`)
		default:
			_, _ = io.WriteString(w, `{"results":[{"index":2,"relevance_score":1}]}`)
		}
	})
	const prefix = `{"model":"mock-gpt","query":"q","documents":`
	for _, suffix := range []string{`["a"],"ſtream":true,"stream":false}`, `["a"],"\u017ftream":false}`, `["a"],"stream":true,"Stream":false}`, `["a"],"stream":true,"stream":false}`, `["a"],"Query":"b"}`, `[]}`, `["a"],"stream":true}`, `["a"],"top_n":2}`} {
		send(path, prefix+suffix, 400)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request sent")
	}
	const batch = prefix + `["a","b"]`
	if got := send(path, batch+"}", 200); got != valid {
		t.Fatal(got)
	}
	send(path, batch+"}", 502)
	send(path, batch+`,"top_n":1}`, 502)
	if calls.Load() != 3 {
		t.Fatalf("calls %d", calls.Load())
	}
}
