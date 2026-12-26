package admin

import (
	"strings"
	"testing"
)

func TestBrowserSnapshot(t *testing.T) {
	raw := []byte(`{"meta":{"revision":"keep"},"spec":{"authPipeline":[{"active":"a","config":{"token":"private"}}],"staticEndpoints":[{"address":"private"}],"labels":{"key":"private"}}}`)
	got, err := browserSnapshot(raw)
	if err != nil || strings.Contains(string(got), "private") || !strings.Contains(string(got), "keep") {
		t.Fatalf("projection failed: %s %v", got, err)
	}
}
