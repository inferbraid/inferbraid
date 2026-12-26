package planv1

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestCanonicalPlanByteVector(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile("testdata/canonical-input.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := DecodeJSON(src)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/canonical-expected.json")
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.CanonicalJSON()
	if err != nil || !bytes.Equal(got, bytes.TrimSuffix(want, []byte{'\n'})) {
		t.Fatalf("canonical bytes differ: %s (%v)", got, err)
	}
	const digest = "sha256:0695d3252f29d4733a325ac9a81b62c1e74265a30a8297303ce7a1db46b74780"
	if got, err := p.ComputeDigest(); err != nil || got != digest {
		t.Fatalf("digest = %q (%v), want %q", got, err, digest)
	}
	stamped, err := p.WithDigest()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(stamped)
	wantWire := bytes.Replace(got, []byte(`"digest":""`), []byte(`"digest":"`+digest+`"`), 1)
	if err != nil || !bytes.Equal(wire, wantWire) {
		t.Fatalf("published bytes differ from the stamped vector: %s (%v)", wire, err)
	}
	after, err := json.Marshal(p)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("canonicalizing the plan changed the input: %s (%v)", after, err)
	}
}

func TestStageConfigPrecisionAndUniqueNames(t *testing.T) {
	for _, compat := range []bool{false, true} {
		plan := func(raw string) Plan {
			stage := Stage{Config: json.RawMessage(raw)}
			if compat {
				stage = Stage{ConfigJSON: []byte(raw)}
			}
			return Plan{Stages: []Stage{stage}}
		}
		if _, err := plan(`{"x":1,"\u0078":2}`).WithDigest(); err == nil {
			t.Fatal("duplicate member accepted")
		}
		a, err := plan(`{"x":9007199254740993}`).WithDigest()
		if err != nil {
			t.Fatal(err)
		}
		b, err := plan(`{"x":9007199254740992}`).WithDigest()
		if err != nil || a.Digest == b.Digest {
			t.Fatalf("distinct integers collapsed: %v", err)
		}
		got := a.Stages[0].Config
		if compat {
			got = a.Stages[0].ConfigJSON
		}
		if string(got) != `{"x":9007199254740993}` {
			t.Fatalf("integer changed: %s", got)
		}
	}
	if _, err := DecodeJSON([]byte(`{"stages":[{"config":{},"config":{}}]}`)); err == nil {
		t.Fatal("duplicate config container accepted")
	}
}
