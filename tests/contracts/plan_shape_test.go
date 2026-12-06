package contracts_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

type planJSONShape struct {
	Ref                  string                   `json:"$ref"`
	Type                 string                   `json:"type"`
	Const                string                   `json:"const"`
	Enum                 []string                 `json:"enum"`
	ContentEncoding      string                   `json:"contentEncoding"`
	Required             []string                 `json:"required"`
	Properties           map[string]planJSONShape `json:"properties"`
	AdditionalProperties json.RawMessage          `json:"additionalProperties"`
	Items                *planJSONShape           `json:"items"`
}

func TestPlanGoJSONShapeMatchesSchema(t *testing.T) {
	t.Parallel()
	var schema struct {
		planJSONShape
		Definitions map[string]planJSONShape `json:"$defs"`
	}
	readJSON(t, "../../api/plan/v1/plan.schema.json", &schema)
	assertPlanJSONShape(t, "plan", reflect.TypeFor[planv1.Plan](), schema.planJSONShape, schema.Definitions)
}

func assertPlanJSONShape(t *testing.T, path string, typ reflect.Type, shape planJSONShape, defs map[string]planJSONShape) {
	t.Helper()
	if shape.Ref != "" {
		ref, ok := strings.CutPrefix(shape.Ref, "#/$defs/")
		resolved, found := defs[ref]
		if !ok || !found {
			t.Fatalf("%s: unresolved schema reference %s", path, shape.Ref)
		}
		shape = resolved
	}
	switch {
	case typ == reflect.TypeFor[json.RawMessage]():
		if shape.Type != "" || shape.Const != "" || len(shape.Enum) != 0 {
			t.Errorf("%s: an inline config may contain any JSON value", path)
		}
		return
	case typ == reflect.TypeFor[[]byte]():
		if shape.Type != "string" || shape.ContentEncoding != "base64" {
			t.Errorf("%s: byte fields must be base64 JSON strings", path)
		}
		return
	}

	var want string
	switch typ.Kind() {
	case reflect.Struct:
		want = "object"
		if string(shape.AdditionalProperties) != "false" || len(shape.Properties) != typ.NumField() {
			t.Errorf("%s: Go has %d fields; the closed schema describes %d", path, typ.NumField(), len(shape.Properties))
		}
		for field := range typ.Fields() {
			name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			property, ok := shape.Properties[name]
			if !ok {
				t.Errorf("%s: missing schema property for %s", path, field.Name)
				continue
			}
			optional := slices.Contains(strings.Split(options, ","), "omitempty")
			if slices.Contains(shape.Required, name) != !optional {
				t.Errorf("%s.%s: schema required list does not match the Go JSON tag", path, name)
			}
			assertPlanJSONShape(t, path+"."+name, field.Type, property, defs)
		}
	case reflect.Slice:
		want = "array"
		if shape.Items == nil {
			t.Errorf("%s: array schema has no item type", path)
		} else {
			assertPlanJSONShape(t, path+"[]", typ.Elem(), *shape.Items, defs)
		}
	case reflect.Map:
		want = "object"
		var values planJSONShape
		if typ.Key().Kind() != reflect.String || json.Unmarshal(shape.AdditionalProperties, &values) != nil {
			t.Errorf("%s: missing schema value type for %s", path, typ)
		} else {
			assertPlanJSONShape(t, path+"{}", typ.Elem(), values, defs)
		}
	case reflect.String:
		want = "string"
		if shape.Type == "" && (shape.Const != "" || len(shape.Enum) != 0) {
			return // The const and enum are already constrained to strings.
		}
	case reflect.Bool:
		want = "boolean"
	case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		want = "integer"
	case reflect.Float32, reflect.Float64:
		want = "number"
	default:
		t.Fatalf("%s: define the JSON shape for new field type %s", path, typ)
	}
	if shape.Type != want {
		t.Errorf("%s: JSON schema type %q, want %q for %s", path, shape.Type, want, typ)
	}
}
