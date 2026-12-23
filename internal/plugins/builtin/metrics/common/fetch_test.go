package common_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
)

func TestScrapeDoesNotFollowRedirects(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer server.Close()
	if _, err := (common.HTTPFetcher{}).Fetch(t.Context(), server.URL); err == nil || calls.Load() != 1 {
		t.Fatalf("calls %d err %v", calls.Load(), err)
	}
}
