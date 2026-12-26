package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/version"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	grant, ok := s.authorize(w, r, adminv1.PermissionSnapshotRead, "", "")
	if !ok {
		return
	}
	lister, ok := s.Store.(store.Lister)
	if !ok {
		writeAPIError(w, unavailableError("store listing is not available"))
		return
	}

	resources := map[string][]json.RawMessage{
		"entries":     {},
		"pools":       {},
		"credentials": {},
		"callerKeys":  {},
		"routes":      {},
		"plugins":     {},
	}
	objects, err := listSnapshotObjects(r.Context(), lister, grant.Namespaces)
	if err != nil {
		writeAPIError(w, unavailableError("snapshot list failed"))
		return
	}
	// Snapshot access opens the container. Each collection still requires
	// its own read action, and denied collections stay empty.
	reads := map[string]string{
		"Entry": adminv1.PermissionEntryRead, "BackendPool": adminv1.PermissionPoolRead,
		"credential": adminv1.PermissionCredentialRead, callerkeys.StoreKind: adminv1.PermissionCallerKeyRead,
		"ModelRoute": adminv1.PermissionRouteRead, "PluginVersion": adminv1.PermissionPluginRead,
	}
	for _, obj := range objects {
		action, known := reads[obj.Key.Kind]
		if !known || !grant.Allows(action, obj.Key.Namespace, s.localGroup()) {
			continue
		}
		if !grant.visible(obj.Key.Kind, obj.Payload) {
			continue
		}
		if s.safeDeclaration(obj.Key, s.localGroup(), obj.Payload) != nil {
			continue
		}
		switch obj.Key.Kind {
		case "Entry":
			// Caller key material is write-only; snapshots carry only metadata.
			resources["entries"] = append(resources["entries"], sanitizeEntryPayload(obj.Payload))
		case "BackendPool":
			resources["pools"] = append(resources["pools"], json.RawMessage(obj.Payload))
		case "credential":
			// Credential Admin payloads are already redacted metadata.
			resources["credentials"] = append(resources["credentials"], json.RawMessage(obj.Payload))
		case callerkeys.StoreKind:
			if redacted, ok := callerkeys.RedactPayload(obj.Payload); ok {
				resources["callerKeys"] = append(resources["callerKeys"], redacted)
			}
		case "ModelRoute":
			resources["routes"] = append(resources["routes"], json.RawMessage(obj.Payload))
		case "PluginVersion":
			resources["plugins"] = append(resources["plugins"], json.RawMessage(obj.Payload))
		}
	}
	browser := r.Header.Get("X-InferBraid-UI") == "1"
	if browser {
		for _, records := range resources {
			for i, record := range records {
				projected, err := browserSnapshot(record)
				if err != nil {
					writeAPIError(w, unavailableError("snapshot projection failed"))
					return
				}
				records[i] = projected
			}
		}
	}
	raw, err := json.Marshal(resources)
	if err != nil {
		writeAPIError(w, unavailableError("snapshot encode failed"))
		return
	}
	writeJSON(w, http.StatusOK, adminv1.Snapshot{
		Version:   version.String(),
		Redacted:  browser,
		Resources: raw,
	})
}

func listSnapshotObjects(
	ctx context.Context,
	lister store.Lister,
	namespaces map[string]bool,
) ([]store.Object, error) {
	if len(namespaces) == 0 {
		return lister.List(ctx, store.ListFilter{})
	}
	var objects []store.Object
	for _, ns := range slices.Sorted(maps.Keys(namespaces)) {
		if ns == "" || !namespaces[ns] {
			continue
		}
		scoped, err := lister.List(ctx, store.ListFilter{Namespace: ns})
		if err != nil {
			return nil, err
		}
		for _, obj := range scoped {
			if obj.Key.Namespace == ns {
				objects = append(objects, obj)
			}
		}
	}
	return objects, nil
}

// The list view does not need opaque plugin configuration, endpoint addresses
// or free-form metadata. Editors read the authorized resource separately.
func browserSnapshot(raw json.RawMessage) (json.RawMessage, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode snapshot resource: %w", err)
	}
	var project func(any)
	project = func(v any) {
		switch node := v.(type) {
		case []any:
			for _, item := range node {
				project(item)
			}
		case map[string]any:
			for key, item := range node {
				switch strings.ToLower(key) {
				case "config", "configjson", "address", "labels", "metadata", "material", "externalid", "capabilities":
					delete(node, key)
				default:
					project(item)
				}
			}
		}
	}
	project(value)
	return json.Marshal(value)
}
