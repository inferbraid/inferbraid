// Package configjson checks declaration and plugin configuration JSON before
// conversion to structs or maps can hide duplicate object members.
package configjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
)

var (
	errInvalid   = errors.New("invalid configuration JSON")
	errDuplicate = errors.New("duplicate JSON object member in configuration")
)

// Validate checks exactly one JSON value. Names are compared after JSON escape
// decoding, within each object. Errors omit keys and values, which may be secret.
func Validate(raw []byte) error {
	return ValidateFor(raw, nil)
}

// ValidateFor also checks names that encoding/json maps to the same field
// of a host DTO. Raw plugin JSON and map keys remain case-sensitive.
func ValidateFor(raw []byte, target any) error {
	_, err := parse(raw, false, reflect.TypeOf(target))
	return err
}

// Canonical sorts object keys and preserves exact integer literals. Fractional
// and exponent forms retain the v1 plan's float64 normalization.
func Canonical(raw []byte) ([]byte, error) {
	value, err := parse(raw, true, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func parse(raw []byte, build bool, target reflect.Type) (any, error) {
	// Enforce the standard decoder's depth bound and reject trailing input before
	// walking tokens. Validation alone does not materialize arrays or values.
	if !json.Valid(raw) {
		return nil, errInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return make(shapes).readValue(dec, build, target)
}

// Cache only the DTOs reached in this document, including repeated mounts.
type shapes map[reflect.Type][]field

type field struct {
	name string
	typ  reflect.Type
}

// Host DTOs use JSON tags and promoted fields. Match exact names first,
// then use the same Unicode case folding as encoding/json.
func (types shapes) structFields(t reflect.Type) []field {
	if t == nil || t.Kind() != reflect.Struct {
		return nil
	}
	if fields, ok := types[t]; ok {
		return fields
	}
	var fields []field
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" || (f.Anonymous && name == "") {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields = append(fields, field{name, f.Type})
	}
	types[t] = fields
	return fields
}

func resolve(fields []field, name string) (string, reflect.Type) {
	var folded *field
	for i, f := range fields {
		if f.name == name {
			return name, f.typ
		}
		if folded == nil && strings.EqualFold(name, f.name) {
			folded = &fields[i]
		}
	}
	if folded != nil {
		return folded.name, folded.typ
	}
	return name, nil
}

func (types shapes) readValue(dec *json.Decoder, build bool, target reflect.Type) (any, error) {
	for target != nil && target.Kind() == reflect.Pointer {
		target = target.Elem()
	}
	if target == reflect.TypeFor[json.RawMessage]() {
		target = nil
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, errInvalid
	}
	switch tok {
	case json.Delim('{'):
		fields := make(map[string]any)
		declared := types.structFields(target)
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return nil, errInvalid
			}
			name, child := resolve(declared, name)
			if target != nil && target.Kind() == reflect.Map {
				child = target.Elem()
			}
			if _, exists := fields[name]; exists {
				return nil, errDuplicate
			}
			value, err := types.readValue(dec, build, child)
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
		var child reflect.Type
		if target != nil && (target.Kind() == reflect.Slice || target.Kind() == reflect.Array) {
			child = target.Elem()
		}
		items := []any{}
		for dec.More() {
			value, err := types.readValue(dec, build, child)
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
