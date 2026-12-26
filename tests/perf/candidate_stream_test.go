package perf_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/tests/perf"
)

type candidateChatPayload struct {
	Usage struct {
		Completion *int64 `json:"completion_tokens"`
	} `json:"usage"`
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Error        json.RawMessage `json:"error"`
		FinishReason string          `json:"finish_reason"`
		Message      json.RawMessage `json:"message"`
		Delta        struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
}

func nonNull(value json.RawMessage) bool {
	return len(value) != 0 && !bytes.Equal(value, []byte("null"))
}

func (p candidateChatPayload) validate() error {
	if nonNull(p.Error) {
		return errors.New("chat payload reports an error")
	}
	for _, choice := range p.Choices {
		if nonNull(choice.Error) || strings.EqualFold(strings.TrimSpace(choice.FinishReason), "error") {
			return errors.New("chat choice reports an error")
		}
	}
	if n := p.Usage.Completion; n != nil && *n < 0 {
		return errors.New("negative completion_tokens")
	}
	return nil
}

// Observe the first body byte without losing a simultaneous read error.
type timedBody struct {
	io.Reader
	sample *perf.LatencySample
	start  time.Time
}

func (b timedBody) Read(buf []byte) (int, error) {
	n, err := b.Reader.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		b.sample.ReadError = true
	}
	if n > 0 && b.sample.FirstByte == 0 {
		b.sample.FirstByte = time.Since(b.start)
	}
	return n, err
}

func readChat(response *http.Response, stream bool, start time.Time, sample *perf.LatencySample) error {
	sample.Stream = stream
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("chat status=%d", response.StatusCode)
	}
	body := timedBody{response.Body, sample, start}
	if stream {
		media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if err != nil || media != "text/event-stream" {
			return errors.New("expected text/event-stream")
		}
		err = readStream(body, start, sample)
		sample.Truncated = sample.Terminal == 0
		return err
	}
	const limit = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return fmt.Errorf("read completion: %w", err)
	}
	if len(raw) > limit {
		return errors.New("oversized completion")
	}
	var payload candidateChatPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("decode completion: %w", err)
	}
	if err := payload.validate(); err != nil {
		return err
	}
	var msg struct {
		Content string `json:"content"`
	}
	if len(payload.Choices) == 0 || json.Unmarshal(payload.Choices[0].Message, &msg) != nil || msg.Content == "" {
		return errors.New("missing successful text completion")
	}
	sample.OutputTokens = payload.Usage.Completion
	return nil
}

func readStream(body io.Reader, start time.Time, sample *perf.LatencySample) error {
	const maxEventBytes = 1 << 20
	lines := bufio.NewScanner(body)
	lines.Buffer(make([]byte, 4096), maxEventBytes)
	var event strings.Builder

	var done bool
	var payloadErr error
	for lines.Scan() {
		line := lines.Text()
		switch {
		case strings.HasPrefix(line, "event:") && strings.TrimSpace(strings.TrimPrefix(line, "event:")) == "error":
			return errors.New("SSE error event")
		case strings.HasPrefix(line, "data:"):
			data := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if done || event.Len()+len(data) >= maxEventBytes {
				return errors.New("unexpected or oversized SSE data")
			}
			event.WriteString(data)
			event.WriteByte('\n')
		case line == "" && event.Len() > 0:
			data := strings.TrimSpace(event.String())
			event.Reset()
			if data == "[DONE]" {
				done = true
				sample.Terminal = time.Since(start)
				continue
			}
			var payload candidateChatPayload
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				return fmt.Errorf("decode SSE data: %w", err)
			}
			// Keep consuming through EOF so a semantic failure with a terminal
			// event remains distinct from a truncated transport.
			if err := payload.validate(); err != nil && payloadErr == nil {
				payloadErr = err
			}
			if payloadErr != nil {
				continue
			}
			if payload.Usage.Completion != nil {
				sample.OutputTokens = payload.Usage.Completion
			}
			for _, choice := range payload.Choices {
				if choice.Delta.Content != "" {
					sample.LastContent = time.Since(start)
					sample.ContentFrames++
					if sample.ContentFrames == 1 {
						sample.FirstContent = sample.LastContent
					}
					break
				}
			}
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read SSE: %w", err)
	}
	if payloadErr != nil {
		return payloadErr
	}
	if !done || sample.ContentFrames == 0 {
		return errors.New("SSE ended without text content and a terminal [DONE] event")
	}
	return nil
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
			var sample perf.LatencySample
			err := readStream(strings.NewReader(tt.body), time.Now(), &sample)
			got := sample.FirstContent
			if (err == nil) != tt.ok || (tt.ok && got <= 0) {
				t.Fatalf("first token=%v error=%v, want completed=%t", got, err, tt.ok)
			}
		})
	}
}
