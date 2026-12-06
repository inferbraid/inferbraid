package perf_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

type candidateChatPayload struct {
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Error   json.RawMessage `json:"error"`
		Message json.RawMessage `json:"message"`
		Delta   struct {
			Content string `json:"content"`
			Refusal string `json:"refusal"`
		} `json:"delta"`
	} `json:"choices"`
}

func nonNull(value json.RawMessage) bool {
	return len(value) != 0 && !bytes.Equal(value, []byte("null"))
}

func (p candidateChatPayload) hasError() bool {
	if nonNull(p.Error) {
		return true
	}
	for _, choice := range p.Choices {
		if nonNull(choice.Error) {
			return true
		}
	}
	return false
}

func candidateStreamTokens(body io.Reader, start time.Time) (time.Duration, error) {
	const maxEventBytes = 1 << 20
	lines := bufio.NewScanner(body)
	lines.Buffer(make([]byte, 4096), maxEventBytes)
	var event strings.Builder
	var firstToken time.Duration
	var done bool
	for lines.Scan() {
		line := lines.Text()
		switch {
		case strings.HasPrefix(line, "event:") && strings.TrimSpace(strings.TrimPrefix(line, "event:")) == "error":
			return 0, errors.New("SSE error event")
		case strings.HasPrefix(line, "data:"):
			data := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if done || event.Len()+len(data) >= maxEventBytes {
				return 0, errors.New("unexpected or oversized SSE data")
			}
			event.WriteString(data)
			event.WriteByte('\n')
		case line == "" && event.Len() > 0:
			data := strings.TrimSpace(event.String())
			event.Reset()
			if data == "[DONE]" {
				done = true
				continue
			}
			var payload candidateChatPayload
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				return 0, fmt.Errorf("decode SSE data: %w", err)
			}
			if payload.hasError() {
				return 0, errors.New("SSE payload reports a chat error")
			}
			for _, choice := range payload.Choices {
				if firstToken == 0 && (choice.Delta.Content != "" || choice.Delta.Refusal != "") {
					firstToken = time.Since(start)
					break
				}
			}
		}
	}
	if err := lines.Err(); err != nil {
		return 0, fmt.Errorf("read SSE: %w", err)
	}
	if !done || firstToken == 0 {
		return 0, errors.New("SSE ended without text content and a terminal [DONE] event")
	}
	return firstToken, nil
}

func TestCandidateStreamUsesContentAndRequiresCompletedSequence(t *testing.T) {
	const role = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	const content = "data: {\"choices\":[{\"delta\":{\"content\":\"text [DONE] in output\"}}]}\n\n"
	const finish = "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	const done = "data: [DONE]\n\n"
	for _, tt := range []struct {
		name string
		body string
		ok   bool
	}{
		{"complete", role + content + finish + done, true},
		{"multiline", "data: {\"choices\":\r\ndata: [{\"delta\":{\"content\":\"ok\"}}]}\r\n\r\n" + finish + done, true},
		{"role_only", role + finish + done, false},
		{"truncated", role + content + finish, false},
		{"in_band_error", role + content + "data: {\"error\":{\"message\":\"failed\"}}\n\n" + finish + done, false},
		{"event_error", "event: error\ndata: {}\n\n" + content + finish + done, false},
		{"error_after_done", content + finish + done + "event: error\ndata: {}\n\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := candidateStreamTokens(strings.NewReader(tt.body), time.Now())
			if (err == nil) != tt.ok || (tt.ok && got <= 0) {
				t.Fatalf("first token=%v error=%v, want completed=%t", got, err, tt.ok)
			}
		})
	}
}
