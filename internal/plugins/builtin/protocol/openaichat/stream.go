package openaichat

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// NewStream tracks cumulative usage until the Chat [DONE] event. A finish
// reason alone is insufficient because a usage-only chunk can follow it.
func NewStream() *nativejson.Stream {
	return &nativejson.Stream{
		StopOnTerminal: true,
		AllowMessage:   true,
		Parse: func(data []byte) (meta.Usage, bool) {
			return meta.ParseOpenAIChatUsage(data, false)
		},
		Check: func(data []byte) (bool, error) {
			data = bytes.TrimSpace(data)
			if bytes.Equal(data, []byte("[DONE]")) {
				return true, nil
			}
			var envelope struct {
				Error json.RawMessage `json:"error"`
				Type  string          `json:"type"`
			}
			if len(data) == 0 || data[0] != '{' || json.Unmarshal(data, &envelope) != nil || envelope.Type == "error" ||
				(len(envelope.Error) > 0 && !bytes.Equal(envelope.Error, []byte("null"))) {
				return false, errors.New("invalid upstream chat event")
			}
			return false, nil
		},
	}
}
