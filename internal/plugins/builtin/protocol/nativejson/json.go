// Package nativejson checks wire keys before encoding/json can fold or overwrite them.
package nativejson

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Valid checks exact protocol spelling and rejects conflicting keys at every level.
// Schema and tool payloads contain application-defined, case-sensitive keys.
func Valid(raw []byte, fields string) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	names := map[string]string{}
	for key := range strings.FieldsSeq(fields) {
		names[strings.ToUpper(key)] = key
	}
	return value(dec, names, 0)
}

func value(dec *json.Decoder, names map[string]string, depth int) bool {
	token, err := dec.Token()
	if err != nil || depth > 128 {
		return false
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			keyToken, err := dec.Token()
			key, ok := keyToken.(string)
			if err != nil || !ok {
				return false
			}
			id := key
			if names != nil {
				id = strings.ToUpper(key)
				if canonical, known := names[id]; known && canonical != key {
					return false
				}
			}
			if seen[id] {
				return false
			}
			seen[id] = true
			child := names
			switch key {
			case "schema", "input_schema", "parameters", "input":
				child = nil
			}
			if !value(dec, child, depth+1) {
				return false
			}
		}
	case json.Delim('['):
		for dec.More() {
			if !value(dec, names, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err = dec.Token()
	return err == nil
}
