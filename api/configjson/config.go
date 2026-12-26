// Package configjson checks declaration and plugin configuration JSON before
// conversion to structs or maps can hide duplicate object members.
package configjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

var (
	errInvalid   = errors.New("invalid configuration JSON")
	errDuplicate = errors.New("duplicate JSON object member in configuration")
)

// Validate checks exactly one JSON value. Names are compared after JSON escape
// decoding, within each object. Errors omit keys and values, which may be secret.
func Validate(raw []byte) error {
	_, err := parse(raw, false)
	return err
}

// Canonical sorts object keys and preserves exact integer literals. Fractional
// and exponent forms retain the v1 plan's float64 normalization.
func Canonical(raw []byte) ([]byte, error) {
	value, err := parse(raw, true)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func parse(raw []byte, build bool) (any, error) {
	// Enforce the standard decoder's depth bound and reject trailing input before
	// walking tokens. Validation alone does not materialize arrays or values.
	if !json.Valid(raw) {
		return nil, errInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return readValue(dec, build)
}

func readValue(dec *json.Decoder, build bool) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errInvalid
	}
	switch tok {
	case json.Delim('{'):
		fields := make(map[string]any)
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return nil, errInvalid
			}
			if _, exists := fields[name]; exists {
				return nil, errDuplicate
			}
			value, err := readValue(dec, build)
			if err != nil {
				return nil, err
			}
			if !build {
				value = nil
			}
			fields[name] = value
		}
		tok = fields
	case json.Delim('['):
		items := []any{}
		for dec.More() {
			value, err := readValue(dec, build)
			if err != nil {
				return nil, err
			}
			if build {
				items = append(items, value)
			}
		}
		tok = items
	default:
		if n, ok := tok.(json.Number); build && ok && strings.ContainsAny(n.String(), ".eE") {
			f, err := n.Float64()
			if err != nil {
				return nil, errInvalid
			}
			return f, nil
		}
		return tok, nil
	}
	if _, err := dec.Token(); err != nil {
		return nil, errInvalid
	}
	return tok, nil
}
