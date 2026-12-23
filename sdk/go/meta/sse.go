package meta

import (
	"bytes"
	"iter"
)

// SSEData yields joined data fields from complete events in wire order.
// Live callers pass one bounded frame at a time.
func SSEData(payload []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		var data []byte
		for line := range bytes.SplitSeq(payload, []byte("\n")) {
			line = bytes.TrimSuffix(line, []byte("\r"))
			if len(line) == 0 {
				if len(data) > 0 && !yield(data[:len(data)-1]) {
					return
				}
				data = nil
				continue
			}
			if field, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				data = append(data, bytes.TrimPrefix(field, []byte(" "))...)
				data = append(data, '\n')
			}
		}
	}
}
