package nativejson

import "testing"

func TestFoldWireKeys(t *testing.T) {
	for _, raw := range []string{`{"max_toKens":1}`, `{"max_to\u212aens":1,"max_tokens":0}`, `{"ſtream":true}`, `{"input":{"x":1,"x":2}}`} {
		if Valid([]byte(raw), "max_tokens stream input") {
			t.Errorf("accepted %s", raw)
		}
	}
	if !Valid([]byte(`{"input":{"K":1,"K":2},"schema":{"properties":{"Key":{},"key":{}}}}`), "input schema key") {
		t.Fatal("application-defined keys must remain case-sensitive")
	}
}
