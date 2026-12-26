package perf_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/tests/perf"
)

// Validate the unmodified response with the shared reader before enforcing
// the narrower single-choice, exact-text contract of the synthetic fixture.
func comparisonAnswer(response *http.Response, stream bool, model string) (perf.LatencySample, error) {
	var sample perf.LatencySample
	const limit = 1 << 20
	var buf bytes.Buffer
	replay := *response
	replay.Body = io.NopCloser(io.TeeReader(io.LimitReader(response.Body, limit+1), &buf))
	if err := readChat(&replay, stream, time.Now(), &sample); err != nil {
		return sample, err
	}
	raw := buf.Bytes()
	if len(raw) > limit {
		return sample, errors.New("oversized smoke response")
	}
	if !stream {
		var payload candidateChatPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			return sample, err
		}
		if len(payload.Choices) != 1 || payload.Choices[0].FinishReason != "stop" {
			return sample, errors.New("expected exactly one stopped choice")
		}
		var msg struct{ Content string }
		if err := json.Unmarshal(payload.Choices[0].Message, &msg); err != nil {
			return sample, err
		}
		if msg.Content != "mock reply from "+model+": perf" {
			return sample, errors.New("unexpected JSON reply")
		}
		return sample, nil
	}
	var content strings.Builder
	stopped := false
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[len("data:"):])
		if bytes.Equal(data, []byte("[DONE]")) {
			break
		}
		var payload candidateChatPayload
		if err := json.Unmarshal(data, &payload); err != nil {
			return sample, err
		}
		if len(payload.Choices) == 0 {
			continue
		}
		if len(payload.Choices) != 1 || stopped {
			return sample, errors.New("unexpected additional stream choice")
		}
		choice := payload.Choices[0]
		content.WriteString(choice.Delta.Content)
		if choice.FinishReason != "" {
			if choice.FinishReason != "stop" {
				return sample, fmt.Errorf("unexpected finish reason %q", choice.FinishReason)
			}
			stopped = true
		}
	}
	if !stopped || content.String() != "perf" {
		return sample, errors.New("incomplete or incorrect streamed reply")
	}
	return sample, nil
}

func TestComparisonAnswer(t *testing.T) {
	const completion = `{"choices":[{"message":{"content":"mock reply from mock-gpt: perf"},"finish_reason":"stop"}]}`
	const content = "data: " + `{"choices":[{"delta":{"content":"perf"}}]}` + "\n\n"
	const stop = "data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	const done = "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, body    string
		stream, valid bool
	}{
		{"json", completion, false, true},
		{"short JSON", strings.Replace(completion, "perf", "per", 1), false, false},
		{"limited JSON", strings.Replace(completion, "stop", "length", 1), false, false},
		{"complete", content + stop + done, true, true},
		{"short", strings.Replace(content, "perf", "per", 1) + stop + done, true, false},
		{"missing stop", content + done, true, false},
		{"limited", content + strings.Replace(stop, "stop", "length", 1) + done, true, false},
		{"missing done", content + stop, true, false},
		{"late content", content + stop + content + done, true, false},
		{"error", content + strings.Replace(stop, "stop", "error", 1) + done, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.body))}
			if _, err := comparisonAnswer(response, tc.stream, "mock-gpt"); (err == nil) != tc.valid {
				t.Fatalf("valid=%t error=%v", tc.valid, err)
			}
		})
	}
}
