package nativejson

import (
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
	// Trailer permits a protocol-specific accounting event after completion.
	Trailer func([]byte) bool
	done    bool
}

// Frame validates one bounded event before forwarding. Empty input denotes EOF.
func (s *Stream) Frame(frame string) error {
	if frame == "" && !s.done {
		return errors.New("missing terminal event")
	}
	for line := range strings.SplitSeq(frame, "\n") {
		if event, ok := strings.CutPrefix(line, "event:"); ok && strings.TrimSpace(event) == "error" {
			return errors.New("upstream error event")
		}
	}
	for data := range meta.SSEData([]byte(frame)) {
		if s.done && (s.Trailer == nil || !s.Trailer(data)) {
			return errors.New("data after terminal event")
		}
		terminal, err := s.Check(data)
		if err != nil {
			return err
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
	return nil
}
