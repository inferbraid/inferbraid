package admin

import (
	"testing"
)

func TestA3MountDelta(t *testing.T) {
	old := references{"permissions": {Change: "hidden"}, "x": {Path: "match[1]"}, "y": {}}
	current := references{"permissions": {Change: "other"}, "x": {Path: "match[0]"}, "z": {}}
	p := compareRefs(current, old, "r1")
	changes := map[string]bool{}
	for _, m := range p.Items {
		changes[m.Change] = true
	}
	for _, k := range []string{"removed", "added", "permissions", "reordered"} {
		if !changes[k] {
			t.Fatal(p)
		}
	}
	if !p.InUse || p.Baseline != "r1" {
		t.Fatal(p)
	}
}

func TestA3SchemaPolicy(t *testing.T) {
	for raw, want := range map[string]string{"": "missing", "{": "invalid", `{"type":"object","$ref":"https://example.test"}`: "unapproved"} {
		if status, policy := schemaPolicy("third@builtin", raw); status != want || policy != "unknown" {
			t.Fatal(status, policy)
		}
	}
	f, _ := approvedRegistry().Get("telemetry@builtin")
	if status, policy := schemaPolicy("telemetry@builtin", f.Manifest().ConfigSchema); status != "approved" || policy != "deny" {
		t.Fatal(status, policy)
	}
}
