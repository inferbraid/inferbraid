package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
)

func TestParseProbeModelsRejectsOversizedAndSecretIDs(t *testing.T) {
	t.Parallel()
	body := []byte(`{"data":[{"id":"gpt-4o"},{"id":"` + strings.Repeat("x", probeMaxModelIDBytes+1) +
		`"},{"id":"has space"},{"id":"Bearer sk-secret"},{"id":"x-secret-header"}]}`)
	models := parseProbeModels(body, []string{"Bearer sk-secret", "x-secret-header", ""})
	if len(models) != 1 || models[0] != "gpt-4o" {
		t.Fatalf("models = %#v", models)
	}
	if got := parseProbeModels([]byte(`{"data":[{"id":"gpt-4o:2026-01-01"},{"id":"ft:gpt-4o:org::id"}]}`), nil); len(got) != 2 {
		t.Fatalf("allowlisted model ids rejected: %#v", got)
	}
}

func TestReadProbeBodyHandsOnlyFirstTwoMiBToParsing(t *testing.T) {
	t.Parallel()
	raw := bytes.Repeat([]byte("a"), probeMaxBodyBytes+4096)
	body, truncated, err := readProbeBody(bytes.NewReader(raw))
	if err != nil || !truncated || len(body) != probeMaxBodyBytes {
		t.Fatalf("body length = %d, truncated = %v, err = %v", len(body), truncated, err)
	}
	short, truncated, err := readProbeBody(bytes.NewReader([]byte(`{"data":[]}`)))
	if err != nil || truncated || string(short) != `{"data":[]}` {
		t.Fatalf("short body = %q, truncated = %v, err = %v", short, truncated, err)
	}
}

func TestProbeFailureResponseSeparatesAddressDenialFromNetworkFailures(t *testing.T) {
	t.Parallel()
	denied := probeFailureResponse(attempt.ErrAddressDenied, 1, &http.Response{StatusCode: 200})
	if denied.ErrorCode != "target_address_denied" || denied.StatusCode != 200 ||
		strings.Contains(denied.Message, "target address denied") {
		t.Fatalf("denied = %#v", denied)
	}
	timedOut := probeFailureResponse(context.DeadlineExceeded, 1, nil)
	if timedOut.ErrorCode != "control_plane_network_unreachable" {
		t.Fatalf("timedOut = %#v", timedOut)
	}
	other := probeFailureResponse(errors.New("sk-secret leaked"), 1, nil)
	if other.ErrorCode != "upstream_probe_failed" || strings.Contains(other.Message, "sk-secret") {
		t.Fatalf("generic failure echoed an error: %#v", other)
	}
}

func TestProbeTimeoutRejectsExplicitOutOfRangeValues(t *testing.T) {
	t.Parallel()
	timeout, err := probeTimeout(0)
	if err != nil || timeout != probeDefaultTimeout {
		t.Fatalf("absent timeout = %v, %v", timeout, err)
	}
	for _, value := range []int{500, 2000, 10000} {
		got, apiErr := probeTimeout(value)
		if apiErr != nil || got != time.Duration(value)*time.Millisecond {
			t.Fatalf("timeoutMs %d = %v, %v", value, got, apiErr)
		}
	}
	for _, value := range []int{-1, 1, 499, 10001, 60000} {
		_, apiErr := probeTimeout(value)
		if apiErr == nil || apiErr.Status != http.StatusBadRequest ||
			apiErr.Code != adminv1.ErrorInvalidArgument {
			t.Fatalf("timeoutMs %d error = %+v, want 400 invalid argument", value, apiErr)
		}
	}
}

func TestProbeRateLimiterPrunesIdleActors(t *testing.T) {
	t.Parallel()
	limiter := newProbeRateLimiter(2, time.Minute)
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for i := range 200 {
		if !limiter.allow(fmt.Sprintf("actor-%d", i), now) {
			t.Fatalf("actor %d was limited on its first call", i)
		}
	}
	if len(limiter.byActor) != 200 {
		t.Fatalf("actors = %d, want 200", len(limiter.byActor))
	}
	later := now.Add(2 * time.Minute)
	for range probeLimiterSweepInterval {
		limiter.allow("sweeper", later)
	}
	if len(limiter.byActor) != 1 || len(limiter.byActor["sweeper"]) == 0 {
		t.Fatalf("idle actors were not pruned: %d entries remain", len(limiter.byActor))
	}
}

func TestProbeDeniedValuesCollectsMaterialAndHeaders(t *testing.T) {
	t.Parallel()
	denied := probeDeniedValues(&transport.Credential{Value: "Bearer sk-secret"}, http.Header{
		"X-Upstream-Secret": {"header-value"},
	})
	models := parseProbeModels([]byte(`{"data":[{"id":"Bearer sk-secret"},{"id":"header-value"},{"id":"safe"}]}`), denied)
	if len(models) != 1 || models[0] != "safe" {
		t.Fatalf("models = %#v", models)
	}
}
