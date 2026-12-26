package v1alpha1_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	v1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
)

// Check both directions so adding a DTO field cannot silently leave it
// subject to pruning by the Kubernetes API server.
func checkFields(t *testing.T, path string, typ reflect.Type, schema map[string]any) {
	t.Helper()
	if schema["x-kubernetes-preserve-unknown-fields"] == true {
		return
	}
	switch typ.Kind() {
	case reflect.Pointer:
		checkFields(t, path, typ.Elem(), schema)
	case reflect.Slice:
		items, ok := schema["items"].(map[string]any)
		if !ok || schema["type"] != "array" {
			t.Errorf("%s: expected array schema", path)
			return
		}
		checkFields(t, path+"[]", typ.Elem(), items)
	case reflect.Map:
		values, ok := schema["additionalProperties"].(map[string]any)
		if !ok || schema["type"] != "object" || typ.Key().Kind() != reflect.String {
			t.Errorf("%s: expected string-keyed map", path)
			return
		}
		checkFields(t, path+"{}", typ.Elem(), values)
	case reflect.Struct:
		if schema["type"] != "object" {
			t.Errorf("%s: expected object", path)
		}
		props, _ := schema["properties"].(map[string]any)
		fields := map[string]reflect.Type{}
		for _, field := range reflect.VisibleFields(typ) {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name != "" && name != "-" {
				fields[name] = field.Type
			}
		}
		for name, field := range fields {
			child, ok := props[name].(map[string]any)
			if !ok {
				t.Errorf("%s.%s missing in schema", path, name)
				continue
			}
			checkFields(t, path+"."+name, field, child)
		}
		for name := range props {
			if fields[name] == nil {
				t.Errorf("%s.%s missing in Go", path, name)
			}
		}
	default:
		want := map[reflect.Kind]string{reflect.String: "string", reflect.Bool: "boolean", reflect.Int32: "integer", reflect.Int64: "integer"}[typ.Kind()]
		if schema["type"] != want {
			t.Errorf("%s: schema type %v, Go %s", path, schema["type"], typ)
		}
	}
}

func TestCRDsHaveStructuralSchemaAndStatusSubresource(t *testing.T) {
	path := filepath.Join("..", "..", "config", "crd", "bases", "inferbraid.com_resources.yaml")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open CRDs: %v", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 64<<10)
	specs := map[string]any{
		"Entry":         v1.Entry{}.Spec,
		"ModelRoute":    v1.ModelRoute{}.Spec,
		"BackendPool":   v1.BackendPool{}.Spec,
		"PluginVersion": v1.PluginVersion{}.Spec,
		"Credential":    v1.Credential{}.Spec,
	}
	found := map[string]bool{}
	for {
		var object unstructured.Unstructured
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode CRD: %v", err)
		}
		kind, _, _ := unstructured.NestedString(
			object.Object,
			"spec", "names", "kind",
		)
		found[kind] = true
		versions, ok, err := unstructured.NestedSlice(object.Object, "spec", "versions")
		if err != nil || !ok || len(versions) != 1 {
			t.Fatalf("%s versions are invalid: %v", kind, err)
		}
		version := versions[0].(map[string]any)
		if _, ok := version["schema"]; !ok {
			t.Errorf("%s has no structural schema", kind)
		}
		spec, ok, err := unstructured.NestedMap(version, "schema", "openAPIV3Schema", "properties", "spec")
		if !ok || err != nil || specs[kind] == nil {
			t.Fatalf("unexpected schema for %s: %v", kind, err)
		}
		checkFields(t, kind, reflect.TypeOf(specs[kind]), spec)
		subresources, ok := version["subresources"].(map[string]any)
		if !ok {
			t.Errorf("%s has no subresources", kind)
			continue
		}
		if _, ok := subresources["status"]; !ok {
			t.Errorf("%s has no status subresource", kind)
		}
	}

	for _, kind := range []string{"Entry", "ModelRoute", "BackendPool", "PluginVersion", "Credential"} {
		if !found[kind] {
			t.Errorf("missing %s CRD", kind)
		}
	}
}

func TestEntryCRDSpecSchema(t *testing.T) {
	path := filepath.Join("..", "..", "config", "crd", "bases", "inferbraid.com_resources.yaml")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open CRDs: %v", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 64<<10)
	var object unstructured.Unstructured
	if err := decoder.Decode(&object); err != nil {
		t.Fatalf("decode Entry CRD: %v", err)
	}
	versions, _, _ := unstructured.NestedSlice(object.Object, "spec", "versions")
	version := versions[0].(map[string]any)
	schema := version["schema"].(map[string]any)
	openAPI := schema["openAPIV3Schema"].(map[string]any)
	properties := openAPI["properties"].(map[string]any)
	spec := properties["spec"].(map[string]any)
	specProperties := spec["properties"].(map[string]any)
	releaseGroup := specProperties["releaseGroup"].(map[string]any)
	if got := releaseGroup["default"]; got != "default" {
		t.Fatalf("releaseGroup default = %#v", got)
	}
	mode, ok := specProperties["authMode"].(map[string]any)
	if !ok {
		t.Fatal("Entry CRD is missing spec.authMode")
	}
	if mode["type"] != "string" {
		t.Errorf("authMode type = %v, want string", mode["type"])
	}
	enum, _, err := unstructured.NestedStringSlice(mode, "enum")
	if err != nil || !slices.Equal(enum, []string{"public", "trusted"}) {
		t.Errorf("authMode enum = %v, want [public trusted] (%v)", enum, err)
	}
	required, _, err := unstructured.NestedStringSlice(spec, "required")
	if err != nil || slices.Contains(required, "authMode") {
		t.Errorf("authMode must remain optional, required = %v (%v)", required, err)
	}
	if _, defaulted := mode["default"]; defaulted {
		t.Error("authMode must not have a default")
	}
}

func TestRBACCannotManageModelWorkloads(t *testing.T) {
	path := filepath.Join("..", "..", "config", "rbac", "operator.yaml")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open RBAC: %v", err)
	}
	defer file.Close()

	decoder := yaml.NewYAMLOrJSONDecoder(file, 64<<10)
	for {
		var object unstructured.Unstructured
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode RBAC: %v", err)
		}
		if object.GetKind() != "Role" {
			continue
		}
		rules, _, _ := unstructured.NestedSlice(object.Object, "rules")
		for _, rawRule := range rules {
			rule := rawRule.(map[string]any)
			apiGroups, _, _ := unstructured.NestedStringSlice(rule, "apiGroups")
			resources, _, _ := unstructured.NestedStringSlice(rule, "resources")
			verbs, _, _ := unstructured.NestedStringSlice(rule, "verbs")
			if contains(apiGroups, "apps") || contains(resources, "deployments") {
				t.Fatalf("Operator RBAC grants workload access: %#v", rule)
			}
			if contains(resources, "pods") {
				for _, verb := range verbs {
					if verb != "get" && verb != "list" && verb != "watch" {
						t.Fatalf("Operator RBAC grants non-read pod verb %q: %#v", verb, rule)
					}
				}
			}
		}
	}
}

func contains(values []string, target string) bool {
	return slices.Contains(values, target)
}
