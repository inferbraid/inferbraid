package configjson_test

import (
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
