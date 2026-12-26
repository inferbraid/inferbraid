package configjson_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/api/configjson"
)

func TestRejectAmbiguousValues(t *testing.T) {
	for _, raw := range []string{
		`{"secret":1,"secret":2}`, `{"secret":null,"\u0073ecret":false}`,
		`{"nested":[{"secret":1,"secret":1}]}`, `{"":1,"":2}`,
		`{"😃":0,"\ud83d\ude03":1}`, `{} {}`, `[`, ``,
	} {
		if err := configjson.Validate([]byte(raw)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("validation: %v", err)
		}
		if _, err := configjson.Canonical([]byte(raw)); err == nil {
			t.Fatalf("canonicalized %s", raw)
		}
	}
}

func TestScopedKeysAndNumbers(t *testing.T) {
	const raw = `{"x":[{"x":9007199254740993},{"x":18446744073709551615}],"X":null,"y":[4.0,1.0e2,{},[]]}`
	const want = `{"X":null,"x":[{"x":9007199254740993},{"x":18446744073709551615}],"y":[4,100,{},[]]}`
	if err := configjson.Validate([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	got, err := configjson.Canonical([]byte(raw))
	if err != nil || string(got) != want {
		t.Fatalf("canonical = %s, %v", got, err)
	}
}

func TestHostAliasesStopAtOpaqueConfig(t *testing.T) {
	type mount struct {
		Config json.RawMessage `json:"config"`
	}
	type Spec struct {
		Mounts []*mount          `json:"mounts"`
		Labels map[string]string `json:"labels"`
	}
	var target struct{ Spec }
	for _, raw := range []string{
		`{"mounts":[],"Mounts":[]}`,
		`{"Mounts":[{"Config":{},"config":{}}]}`,
		`{"mounts":[{"config":{},"\u0043ONFIG":{}}]}`,
		`{"mounts":[],"Mount\u017f":[]}`,
	} {
		if err := configjson.ValidateFor([]byte(raw), &target); err == nil {
			t.Fatalf("accepted aliases: %s", raw)
		}
	}
	raw := []byte(`{"Mounts":[{"Config":{"config":1,"Config":9007199254740993}}],"labels":{"a":"1","A":"2"}}`)
	if err := configjson.ValidateFor(raw, &target); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &target); err != nil || len(target.Labels) != 2 || len(target.Mounts) != 1 || string(target.Mounts[0].Config) != `{"config":1,"Config":9007199254740993}` {
		t.Fatalf("lost case-sensitive keys or precision: %+v %v", target, err)
	}
}
