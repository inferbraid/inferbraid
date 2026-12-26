package nativejson

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// Stream belongs to one upstream attempt. Only cumulative counters survive a frame.
type Stream struct {
	Check   func(data []byte) (terminal bool, err error)
	Parse   func(data []byte) (meta.Usage, bool)
	Usage   meta.Usage
	NoTotal bool
	// StopOnTerminal ends the response without waiting for HTTP EOF.
	StopOnTerminal bool
	// AllowMessage permits the default SSE event without a JSON type field.
	AllowMessage bool
	// Trailer permits a protocol-specific accounting event after completion.
	Trailer func([]byte) bool
	done    bool
}

// Frame validates one bounded event before forwarding. Empty input denotes EOF.
func (s *Stream) Frame(frame string) (final bool, err error) {
	if frame == "" && !s.done {
		return false, errors.New("missing terminal event")
	}
	var event string
	explicit := false
	for line := range strings.SplitSeq(frame, "\n") {
		line = strings.TrimSuffix(line, "\r")
		name, ok := strings.CutPrefix(line, "event:")
		if !ok && line != "event" {
			continue
		}
		name = strings.TrimPrefix(name, " ")
		if name == "" || name == "error" || (explicit && event != name) {
			return false, errors.New("invalid upstream event name")
		}
		explicit, event = true, name
	}
	for data := range meta.SSEData([]byte(frame)) {
		if explicit && (!s.AllowMessage || event != "message") {
			var envelope struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &envelope) != nil || envelope.Type != event {
				return false, errors.New("upstream event name does not match data type")
			}
		}
		if s.done && (s.Trailer == nil || !s.Trailer(data)) {
			return false, errors.New("data after terminal event")
		}
		terminal, err := s.Check(data)
		if err != nil {
			return false, err
		}
		s.done = s.done || terminal
		if u, ok := s.Parse(data); ok {
			if u.InputTokens != nil {
				s.Usage.InputTokens = u.InputTokens
			}
			if u.OutputTokens != nil {
				s.Usage.OutputTokens = u.OutputTokens
			}
			if u.TotalTokens != nil {
				s.Usage.TotalTokens = u.TotalTokens
			}
			s.Usage.Semantics = "cumulative"
			s.Usage.Availability = meta.UsagePartial
			if s.Usage.InputTokens != nil && s.Usage.OutputTokens != nil && (s.Usage.TotalTokens != nil || s.NoTotal) {
				s.Usage.Availability = meta.UsageReported
			}
		}
	}
	return s.StopOnTerminal && s.done, nil
}
