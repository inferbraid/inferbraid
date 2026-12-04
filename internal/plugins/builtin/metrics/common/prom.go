package common

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Sample is one parsed Prometheus gauge/counter value.
type Sample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// ParsePromText parses a minimal Prometheus text exposition format.
// HELP/TYPE lines and comments are ignored. Histograms/summaries are skipped
// unless exposed as plain numeric samples.
func ParsePromText(body []byte) ([]Sample, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	out := make([]Sample, 0)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sample, ok, err := parseSampleLine(line)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, sample)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func parseSampleLine(line string) (Sample, bool, error) {
	// metric{labels} value  OR  metric value
	var nameEnd int
	labels := map[string]string{}
	var rest string
	if i := strings.IndexByte(line, '{'); i >= 0 {
		nameEnd = i
		closeIdx := strings.LastIndexByte(line, '}')
		if closeIdx < i {
			return Sample{}, false, fmt.Errorf("metrics: malformed labels: %q", line)
		}
		var err error
		labels, err = parseLabels(line[i+1 : closeIdx])
		if err != nil {
			return Sample{}, false, err
		}
		rest = strings.TrimSpace(line[closeIdx+1:])
	} else {
		parts := strings.Fields(line)
		if len(parts) < 2 {
			return Sample{}, false, nil
		}
		nameEnd = len(parts[0])
		rest = strings.Join(parts[1:], " ")
	}
	name := strings.TrimSpace(line[:nameEnd])
	if name == "" {
		return Sample{}, false, nil
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return Sample{}, false, fmt.Errorf("metrics: missing value for %q", name)
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return Sample{}, false, fmt.Errorf("metrics: bad value for %s: %w", name, err)
	}
	return Sample{Name: name, Labels: labels, Value: value}, true, nil
}

func parseLabels(raw string) (map[string]string, error) {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out, nil
	}
	for raw != "" {
		eq := strings.IndexByte(raw, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("metrics: bad label pair %q", raw)
		}
		key := strings.TrimSpace(raw[:eq])
		raw = strings.TrimSpace(raw[eq+1:])
		if !strings.HasPrefix(raw, `"`) {
			return nil, fmt.Errorf("metrics: label %s missing quoted value", key)
		}
		raw = raw[1:]
		var b strings.Builder
		escaped := false
		closed := false
		for i := 0; i < len(raw); i++ {
			ch := raw[i]
			if escaped {
				b.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				raw = strings.TrimSpace(raw[i+1:])
				closed = true
				break
			}
			b.WriteByte(ch)
		}
		if !closed {
			return nil, fmt.Errorf("metrics: unclosed label value for %s", key)
		}
		out[key] = b.String()
		if strings.HasPrefix(raw, ",") {
			raw = strings.TrimSpace(raw[1:])
		}
	}
	return out, nil
}

// FirstValue returns the first sample matching name, or false if absent.
func FirstValue(samples []Sample, name string) (float64, bool) {
	for _, s := range samples {
		if s.Name == name {
			return s.Value, true
		}
	}
	return 0, false
}
