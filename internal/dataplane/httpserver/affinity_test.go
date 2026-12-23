package httpserver

import (
	"net/http"
	"strings"
	"testing"
)

func TestSessionDigest(t *testing.T) {
	const key = "X-InferBraid-Session"
	headers := http.Header{}
	headers.Set(key, "session-a")
	digest := sessionDigest(headers, nil, "one", "alice", "route")
	if len(digest) != 64 || digest == sessionDigest(headers, nil, "two", "alice", "route") || digest == sessionDigest(headers, nil, "one", "bob", "route") || digest == sessionDigest(headers, nil, "one", "alice", "other") {
		t.Fatal("session digest is not scoped")
	}
	if sessionDigest(headers, []string{strings.ToLower(key)}, "one", "alice", "route") != "" || sessionDigest(headers, nil, "one", "", "route") != "" {
		t.Fatal("credential or unauthenticated hint accepted")
	}
	headers.Add(key, "other")
	if sessionDigest(headers, nil, "one", "alice", "route") != "" {
		t.Fatal("duplicate accepted")
	}
	headers.Set(key, strings.Repeat("a", 129))
	if sessionDigest(headers, nil, "one", "alice", "route") != "" {
		t.Fatal("oversize accepted")
	}
}
