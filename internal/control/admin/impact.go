package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var errInUse = errors.New("plugin version is referenced")

// Walk only declaration mount slots. Plugin configuration is opaque.
func mounts(raw []byte, visit func(string, api.PluginMount) error) error {
	var doc struct{ Spec map[string]json.RawMessage }
	if json.Unmarshal(raw, &doc) != nil || doc.Spec == nil {
		return errScope
	}
	for k, v := range doc.Spec {
		switch k {
		case "protocol", "primaryAuth":
			var m api.PluginMount
			if json.Unmarshal(v, &m) != nil {
				return errScope
			}
			if err := visit(k, m); err != nil {
				return err
			}
		case "authPipeline", "observerPlugins", "metricsCollectors", "requestAdmitPipeline", "l1Pipeline", "l2Pipeline":
			groups := map[string][]api.PluginMount{}
			if k == "l1Pipeline" || k == "l2Pipeline" {
				if json.Unmarshal(v, &groups) != nil {
					return errScope
				}
			} else {
				var ms []api.PluginMount
				if json.Unmarshal(v, &ms) != nil {
					return errScope
				}
				groups[""] = ms
			}
			for stage, ms := range groups {
				for i, m := range ms {
					path := k
					if stage != "" {
						path += "." + stage
					}
					if err := visit(fmt.Sprintf("%s[%d]", path, i), m); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

type references map[string]api.MountImpact

func (refs references) add(obj store.Object, key store.Key, g TokenGrant, group string) error {
	if obj.Key.Namespace != key.Namespace {
		return nil
	}
	_, version, _ := strings.Cut(key.Name, "@")
	item := api.MountImpact{Kind: obj.Key.Kind, Name: obj.Key.Name, Version: version}
	if obj.Key == key {
		var p api.PluginVersion
		if json.Unmarshal(obj.Payload, &p) != nil {
			return errScope
		}
		slices.Sort(p.Spec.Permissions)
		item.Path = "permissions"
		raw, _ := json.Marshal(slices.Compact(append([]string{}, p.Spec.Permissions...)))
		item.Change = string(raw)
		refs["permissions"] = item
		return nil
	}
	switch obj.Key.Kind {
	case "Entry", "ModelRoute", "BackendPool":
	default:
		return nil
	}
	occurrences := map[string]int{}
	return mounts(obj.Payload, func(path string, m api.PluginMount) error {
		if m.Active != key.Name {
			return nil
		}
		if !g.Allows(releaseReads[obj.Key.Kind], key.Namespace, group) || !g.visible(obj.Key.Kind, obj.Payload) {
			return errScope
		}
		if obj.Key.Kind == "Entry" {
			if declared, err := entryGroup(obj.Payload); err != nil || declared != group {
				return errScope
			}
		}
		item.Path = path
		identity := path
		if i := strings.IndexByte(path, '['); i >= 0 {
			identity = path[:i]
		}
		prefix := fmt.Sprintf("%q/%q/%q/%q", item.Kind, item.Name, identity, m.MountID)
		id := fmt.Sprintf("%s/%d", prefix, occurrences[prefix])
		occurrences[prefix]++
		refs[id] = item
		return nil
	})
}

func draftRefs(ctx context.Context, tx store.Txn, key store.Key, g TokenGrant, group string) (references, error) {
	l, ok := tx.(store.Lister)
	if !ok {
		return nil, store.ErrNotSupported
	}
	refs := references{}
	for _, kind := range []string{"Entry", "ModelRoute", "BackendPool", "PluginVersion"} {
		objs, err := l.List(ctx, store.ListFilter{Namespace: key.Namespace, Kind: kind})
		if err != nil {
			return nil, err
		}
		for _, obj := range objs {
			if err := refs.add(obj, key, g, group); err != nil {
				return nil, err
			}
		}
	}
	return refs, nil
}

func compareRefs(current, base references, revision string) api.PluginImpact {
	result := api.PluginImpact{Baseline: revision, Items: []api.MountImpact{}}
	for id, item := range current {
		old, ok := base[id]
		switch {
		case revision == "":
			item.Change = "unknown"
		case !ok:
			item.Change = "added"
		case id == "permissions" && item.Change != old.Change:
			item.Change = "permissions"
		case item.Path != old.Path:
			item.Change = "reordered"
		default:
			item.Change = "unchanged"
		}
		result.InUse = result.InUse || id != "permissions"
		result.Items = append(result.Items, item)
	}
	for id, item := range base {
		if _, ok := current[id]; !ok {
			item.Change = "removed"
			result.Items = append(result.Items, item)
		}
	}
	slices.SortFunc(result.Items, func(a, b api.MountImpact) int {
		return strings.Compare(a.Kind+"/"+a.Name+"/"+a.Path, b.Kind+"/"+b.Name+"/"+b.Path)
	})
	return result
}

func (s *Server) handleImpact(w http.ResponseWriter, r *http.Request) {
	ns, name := namespaceAndName(r, "name")
	group := r.URL.Query().Get("releaseGroup")
	g, ok := s.authorize(w, r, api.PermissionPluginRead, ns, group)
	if !ok {
		return
	}
	if group != s.localGroup() || !g.Allows(api.PermissionReleaseRead, ns, group) || g.AllowCRDSource {
		denied(w)
		return
	}
	if s.Store == nil {
		writeAPIError(w, unavailableError("store unavailable"))
		return
	}
	key := store.Key{Namespace: ns, Kind: "PluginVersion", Name: name + "@" + r.PathValue("ver")}
	ctx := r.Context()
	var current references
	var selected versions
	var revision string
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		var err error
		current, err = draftRefs(ctx, tx, key, g, group)
		if err != nil {
			return err
		}
		obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: group})
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var l publicationLedger
		if json.Unmarshal(obj.Payload, &l) != nil || l.ReleaseGroup != group {
			return errScope
		}
		if len(l.CommitRecords) == 0 {
			if l.DesiredRevision != "" {
				return errScope
			}
			return nil
		}
		head := l.CommitRecords[len(l.CommitRecords)-1]
		if head.ReleaseID != l.DesiredReleaseID || head.DesiredRevision != l.DesiredRevision || head.PlanDigest != l.DesiredPlanDigest {
			return errScope
		}
		p, err := l.committed(ctx, tx, head)
		if err != nil || !planAllowed(p, func(n, k string) bool { return g.Allows(releaseReads[k], normalizedNamespace(n), group) }) {
			return errScope
		}
		selected = planVersions(p)
		revision = p.Revision
		return nil
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	base := references{}
	for k, v := range selected {
		if k.Namespace != ns || k.Kind != "Entry" && k.Kind != "BackendPool" && k.Kind != "ModelRoute" && k != key {
			continue
		}
		raw, err := s.readSelection(ctx, k, v)
		if err != nil || base.add(store.Object{Key: k, Payload: raw}, key, g, group) != nil {
			denied(w)
			return
		}
	}
	writeJSON(w, 200, compareRefs(current, base, revision))
}
