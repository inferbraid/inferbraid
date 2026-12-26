package planv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/inferbraid/inferbraid/api/configjson"
)

// DecodeJSON decodes the frozen plan wire shape without ignoring unknown
// fields. Callers must still validate plan identity, digest and capability
// requirements before using it. Stage config remains opaque plugin JSON.
func DecodeJSON(data []byte) (Plan, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var plan *Plan
	if err := decoder.Decode(&plan); err != nil {
		return Plan{}, fmt.Errorf("decode execution plan: %w", err)
	}
	if plan == nil {
		return Plan{}, errors.New("execution plan must be a JSON object")
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return Plan{}, errors.New("unexpected trailing data after execution plan")
	}
	// Check the original bytes as duplicate stage/config containers are no
	// longer visible on the decoded struct.
	if err := configjson.ValidateFor(data, plan); err != nil {
		return Plan{}, fmt.Errorf("decode execution plan: %w", err)
	}
	return *plan, nil
}
