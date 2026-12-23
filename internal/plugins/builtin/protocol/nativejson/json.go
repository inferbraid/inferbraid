// Package nativejson checks wire keys before encoding/json can fold or overwrite them.
package nativejson

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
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
		names[fold(key)] = key
	}
	return value(dec, names, 0, false)
}

func value(dec *json.Decoder, names map[string]string, depth int, usage bool) bool {
	token, err := dec.Token()
	if err != nil || depth > 128 {
		return false
	}
	if usage && token != nil && token != json.Delim('{') {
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
				id = fold(key)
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
			if usage && names[id] != "" && (strings.HasSuffix(key, "_tokens") || strings.HasSuffix(key, "TokenCount")) {
				var count *int64
				if dec.Decode(&count) != nil || (count != nil && *count < 0) {
					return false
				}
				continue
			}
			if !value(dec, child, depth+1, names[id] != "" && (key == "usage" || key == "usageMetadata")) {
				return false
			}
		}
	case json.Delim('['):
		for dec.More() {
			if !value(dec, names, depth+1, false) {
				return false
			}
		}
	default:
		return true
	}
	_, err = dec.Token()
	return err == nil
}

// fold uses the smallest rune in each Unicode simple-fold cycle, as encoding/json does.
func fold(key string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, key)
}
