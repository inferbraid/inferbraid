package admin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/ownership"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Only server-side grants carry this authority. A CRD generation is an
// object's version, never a writer credential.
const PermissionTransfer = "ownership.transfer"

type owner struct {
	ownership.Fence
	Objects map[string]receipt
}

type receipt struct {
	Key                       store.Key
	UID, Revision, Generation string
}

type registryState struct {
	Groups   map[string]*owner
	Legacy   map[string]bool
	revision string
}

var registryKey = ownership.RegistryKey()

// The registry row is the common lock for enrollment, mutation and handoff.
// Its initial create uses CAS, including when the first writer is human.
func lockRegistry(ctx context.Context, tx store.Txn) (*registryState, error) {
	obj, err := tx.Get(ctx, registryKey)
	if errors.Is(err, store.ErrNotFound) {
		state := &registryState{Groups: map[string]*owner{}, Legacy: map[string]bool{}}
		if l, ok := tx.(store.Lister); ok {
			for _, kind := range declarationKinds {
				rows, err := l.List(ctx, store.ListFilter{Kind: kind})
				if err != nil {
					return nil, err
				}
				for _, row := range rows {
					var doc struct{ Meta adminv1.ResourceMeta }
					if json.Unmarshal(row.Payload, &doc) != nil || doc.Meta.Source.Kind == adminv1.SourceKindCRD {
						state.Legacy[row.Key.Namespace] = true
					}
				}
			}
		} else {
			return nil, store.ErrNotSupported
		}
		err = state.save(ctx, tx)
		return state, err
	}
	if err != nil {
		return nil, err
	}
	var state registryState
	if json.Unmarshal(obj.Payload, &state) != nil || state.Groups == nil || state.Legacy == nil {
		return nil, errScope
	}
	for group, o := range state.Groups {
		if group == "" || o == nil || o.Writer == "" || o.Namespace == "" || o.Generation == 0 || o.Objects == nil {
			return nil, errScope
		}
	}
	state.revision = obj.Revision
	return &state, nil
}

var declarationKinds = []string{"Entry", "BackendPool", "ModelRoute", "PluginVersion", "credential"}

func (s *registryState) save(ctx context.Context, tx store.Txn) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	rev, err := newRevision()
	if err != nil {
		return err
	}
	if err := tx.Put(ctx, store.Object{Key: registryKey, Revision: rev, Payload: data}, s.revision); err != nil {
		return err
	}
	s.revision = rev
	return nil
}

func (s *registryState) check(g TokenGrant, group, ns string) (*owner, error) {
	if g.live != nil && !g.live() {
		return nil, errScope
	}
	o := s.Groups[group]
	if s.Legacy[ns] {
		return nil, errScope
	}
	for other, v := range s.Groups {
		if v == nil {
			return nil, errScope
		}
		if v.Namespace == ns && other != group {
			return nil, errScope
		}
	}
	if o == nil {
		if g.AllowCRDSource {
			return nil, errScope
		}
		return nil, nil
	}
	if o.Frozen || !g.AllowCRDSource || g.Subject != o.Writer || g.WriterGeneration != o.Generation || ns != "" && ns != o.Namespace ||
		!g.Namespaces[o.Namespace] || !g.ReleaseGroups[group] || len(g.Namespaces) != 1 || len(g.ReleaseGroups) != 1 {
		return nil, errScope
	}
	return o, nil
}

func groupHead(ctx context.Context, tx store.Txn, group string) (string, error) {
	obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: group})
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var h struct {
		DesiredRevision  *string
		WarmingReleaseID *string
	}
	if json.Unmarshal(obj.Payload, &h) != nil || h.WarmingReleaseID == nil || *h.WarmingReleaseID != "" || h.DesiredRevision == nil {
		return "", errScope
	}
	return *h.DesiredRevision, nil
}

// BindOperator bootstraps an empty namespace and group only. Reopening
// cannot acquire the current writer generation from persisted state.
func (s *Server) BindOperator(ctx context.Context, token, ns, group string, g TokenGrant) error {
	if token == "" || ns == "" || group == "" || g.Subject == "" || !g.AllowCRDSource || g.WriterGeneration == 0 {
		return errScope
	}
	g.ReleaseGroups = map[string]bool{group: true}
	g.Namespaces = map[string]bool{ns: true}
	err := s.Store.Txn(ctx, func(tx store.Txn) error {
		head, headErr := groupHead(ctx, tx, group)
		state, err := lockRegistry(ctx, tx)
		if err != nil {
			return err
		}
		if o := state.Groups[group]; o != nil {
			if _, err := state.check(g, group, ns); err != nil {
				return err
			}
			return o.checkMembership(ctx, tx, group)
		}
		if headErr != nil || head != "" || g.WriterGeneration != 1 {
			return errScope
		}
		if _, err := state.check(TokenGrant{}, group, ns); err != nil {
			return err
		}
		o := &owner{Fence: ownership.Fence{Namespace: ns, Writer: g.Subject, Generation: 1}, Objects: map[string]receipt{}}
		if err := o.checkMembership(ctx, tx, group); err != nil {
			return err
		}
		state.Groups[group] = o
		return state.save(ctx, tx)
	})
	if err == nil {
		s.Tokens[token] = g
	}
	return err
}

func objectID(key store.Key) string { return key.Kind + "/" + key.Name }

func (r receipt) matches(obj store.Object) bool {
	var doc struct{ Meta adminv1.ResourceMeta }
	return json.Unmarshal(obj.Payload, &doc) == nil && r.Key == obj.Key && doc.Meta.Namespace == r.Key.Namespace &&
		r.Revision != "" && r.Revision == obj.Revision && r.Revision == doc.Meta.Revision &&
		r.Generation != "" && r.UID != "" && r.UID == doc.Meta.UID &&
		doc.Meta.Source == (adminv1.Source{Kind: adminv1.SourceKindCRD, ExternalID: r.UID, Generation: r.Generation})
}

// DeclarationHead uses the same registry-before-object lock order as
// publication and transfer. The registry may be absent before the first CAS.
func DeclarationHead(ctx context.Context, tx store.Txn, key store.Key) (store.Object, error) {
	if _, err := tx.Get(ctx, registryKey); err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.Object{}, err
	}
	return tx.Get(ctx, key)
}

// entryGroup follows compiler defaulting. The listener group is not
// evidence of which group an Entry actually declares.
func entryGroup(payload []byte) (string, error) {
	var entry struct {
		Spec *struct{ ReleaseGroup string }
	}
	if json.Unmarshal(payload, &entry) != nil || entry.Spec == nil {
		return "", errScope
	}
	return defaultReleaseGroup(entry.Spec.ReleaseGroup), nil
}

// checkMembership runs under the registry lock. An Entry can claim a
// group from any namespace, so only other kinds can be listed locally.
func (o *owner) checkMembership(ctx context.Context, tx store.Txn, group string) error {
	lister, ok := tx.(store.Lister)
	if !ok {
		return store.ErrNotSupported
	}
	count := 0
	for _, kind := range declarationKinds {
		filter := store.ListFilter{Namespace: o.Namespace, Kind: kind}
		if kind == "Entry" {
			filter.Namespace = ""
		}
		rows, err := lister.List(ctx, filter)
		if err != nil {
			return err
		}
		for _, row := range rows {
			local := row.Key.Namespace == o.Namespace
			if kind == "Entry" {
				declared, err := entryGroup(row.Payload)
				if err != nil || local != (declared == group) {
					return errScope
				}
			}
			if !local {
				continue
			}
			r, ok := o.Objects[objectID(row.Key)]
			if !ok || !r.matches(row) {
				return errScope
			}
			count++
		}
	}
	if count != len(o.Objects) {
		return errScope
	}
	return nil
}

func (s *registryState) checkEntry(g TokenGrant, ns string, payload []byte) error {
	group, err := entryGroup(payload)
	if err != nil || !g.Allows(g.action, ns, group) {
		return errScope
	}
	_, err = s.check(g, group, ns)
	return err
}

// GuardDeclaration runs in the same transaction as the metadata head,
// including for encrypted credentials. No API deletes a managed draft.
func GuardDeclaration(ctx context.Context, tx store.Txn, key store.Key, current store.Object, src adminv1.Source, revision string, candidate []byte) error {
	g := requestGrant(ctx)
	state, err := lockRegistry(ctx, tx)
	if err != nil {
		return err
	}
	o, err := state.check(g, g.group, key.Namespace)
	if err != nil {
		return err
	}
	if key.Kind == "Entry" {
		if current.Revision != "" {
			if err := state.checkEntry(g, key.Namespace, current.Payload); err != nil {
				return err
			}
		}
		if revision != "" {
			if err := state.checkEntry(g, key.Namespace, candidate); err != nil {
				return err
			}
		}
	}
	if o == nil {
		var doc struct{ Meta adminv1.ResourceMeta }
		if src.Kind == adminv1.SourceKindCRD || len(current.Payload) > 0 && (json.Unmarshal(current.Payload, &doc) != nil || doc.Meta.Source.Kind == adminv1.SourceKindCRD) {
			return errScope
		}
		return nil
	}
	generation, err := strconv.ParseUint(src.Generation, 10, 64)
	if err != nil || generation == 0 || revision == "" || src.Kind != adminv1.SourceKindCRD || src.ExternalID == "" || !g.Allows(g.action, key.Namespace, g.group) {
		return errScope
	}
	id := objectID(key)
	prior, found := o.Objects[id]
	if found {
		old, err := strconv.ParseUint(prior.Generation, 10, 64)
		if err != nil || !prior.matches(current) || prior.UID != src.ExternalID || old > generation || old == generation && key.Kind != "credential" {
			return errScope
		}
	} else if current.Revision != "" {
		return errScope
	}
	o.Objects[id] = receipt{key, src.ExternalID, revision, src.Generation}
	return state.save(ctx, tx)
}

// CurrentOperator also fences status and reads that bypass declaration handlers.
func (s *Server) CurrentOperator(ctx context.Context, g TokenGrant) bool {
	if s.Store == nil || !g.AllowCRDSource {
		return false
	}
	obj, err := s.Store.Snapshot(ctx, registryKey)
	var state registryState
	if err != nil || json.Unmarshal(obj.Payload, &state) != nil || state.Legacy == nil || state.Groups == nil {
		return false
	}
	_, err = state.check(g, s.localGroup(), "")
	return err == nil
}

// GuardPublication executes before looking up an idempotency result and
// again under the coordinator's group lock, including duplicate candidates.
func GuardPublication(ctx context.Context, tx store.Txn, req adminv1.ReleaseRequest) error {
	return guardPublication(ctx, tx, req, nil)
}

func guardPublication(ctx context.Context, tx store.Txn, req adminv1.ReleaseRequest, candidate *planv1.Plan) error {
	g := requestGrant(ctx)
	state, err := lockRegistry(ctx, tx)
	if err != nil {
		return err
	}
	group := req.ReleaseGroup
	o, err := state.check(g, group, "")
	if err != nil {
		return err
	}
	if len(state.Legacy) != 0 {
		return errScope
	}
	if g.Subject != "" {
		if err := guardReplacement(ctx, tx, state, g, req, candidate); err != nil {
			return err
		}
	}
	if g.action == adminv1.PermissionReleasePreview {
		return nil
	}
	if g.Subject != "" && !g.Allows(adminv1.PermissionReleaseCreate, "", group) {
		return errScope
	}
	if o == nil && req.Inventory != nil {
		return errScope
	}
	if o != nil && (req.PreviewRef != "" || len(req.Selections) == 0) {
		return errScope
	}
	selections := req.Selections
	if inv := req.Inventory; inv != nil {
		if o == nil || inv.WriterGeneration != o.Generation || inv.Removed == nil {
			return errScope
		}
		selections = append(append([]adminv1.ResourceSelection{}, selections...), inv.Removed...)
	}
	seen := map[string]bool{}
	for _, sel := range selections {
		key := selectionKey(sel)
		if _, err := state.check(g, group, key.Namespace); err != nil {
			return err
		}
		if g.Subject != "" && !g.Allows(adminv1.PermissionReleaseCreate, key.Namespace, group) {
			return errScope
		}
		if o == nil {
			currentOnly := g.Subject != "" && !g.Allows(PermissionRollback, key.Namespace, group)
			checkGroup := key.Kind == "Entry" && len(state.Groups) > 0
			if currentOnly || checkGroup {
				obj, err := tx.Get(ctx, key)
				if errors.Is(err, store.ErrNotFound) && !currentOnly {
					continue
				}
				if err != nil || currentOnly && obj.Revision != sel.Revision {
					return errScope
				}
				if checkGroup {
					declared, err := entryGroup(obj.Payload)
					if err != nil || state.Groups[declared] != nil {
						return errScope
					}
				}
			}
			continue
		}
		id := objectID(key)
		r, ok := o.Objects[id]
		if !ok || seen[id] || r.Key != key || r.Revision != sel.Revision || !g.Allows(releaseReads[key.Kind], key.Namespace, group) {
			return errScope
		}
		seen[id] = true
	}
	if o == nil {
		if candidate != nil && g.Subject != "" && req.RequestID != "" {
			ref, err := intentRef(ctx, tx, g, req, *candidate)
			if err != nil {
				return err
			}
			if req.PreviewRef == "" || req.PreviewRef != ref {
				return &adminv1.APIError{Code: adminv1.ErrorConflict, Status: 409}
			}
		}
		return nil
	}
	if len(seen) == 0 || len(seen) != len(o.Objects) {
		return errScope
	}
	return o.checkMembership(ctx, tx, group)
}

func (g TokenGrant) guardBinding(ctx context.Context, tx store.Txn, key discovery.BindingKey) error {
	state, err := lockRegistry(ctx, tx)
	if err != nil {
		return err
	}
	o, err := state.check(g, g.group, key.Namespace)
	if err != nil {
		return discovery.ErrWriterForbidden
	}
	if o == nil {
		return nil
	}
	if !g.Allows(g.action, key.Namespace, g.group) {
		return discovery.ErrWriterForbidden
	}
	for _, r := range o.Objects {
		if r.Key.Kind != "BackendPool" || r.UID != key.PoolUID {
			continue
		}
		obj, err := tx.Get(ctx, r.Key)
		var pool adminv1.BackendPool
		if err == nil && r.matches(obj) && json.Unmarshal(obj.Payload, &pool) == nil && pool.Spec.Discovery != nil && pool.Spec.Discovery.EffectiveBindingID(r.UID) == key.BindingID {
			return nil
		}
	}
	return discovery.ErrWriterForbidden
}

// TransferRequest is an internal maintenance input. The expected generation
// prevents a delayed handoff from freezing a replacement writer.
type TransferRequest struct {
	Group, Namespace, BaseRevision, NextWriter string
	ExpectedGeneration                         uint64
}

type transferAudit struct {
	Actor, Previous, Next          string
	Group, Namespace, BaseRevision string
	Generation                     uint64
	At                             time.Time
}

// TransferOperator first durably fences the old principal. Validation or
// audit failure in the second transaction cannot undo the freeze. No
// default bearer, including the built-in administrator, has this action.
func (s *Server) TransferOperator(ctx context.Context, actor TokenGrant, req TransferRequest) error {
	if req.Group == "" || req.Namespace == "" || req.ExpectedGeneration == 0 || !actor.Allows(PermissionTransfer, req.Namespace, req.Group) {
		return errScope
	}
	phase := func(freeze bool) error {
		return s.Store.Txn(ctx, func(tx store.Txn) error {
			head, headErr := groupHead(ctx, tx, req.Group)
			state, err := lockRegistry(ctx, tx)
			if err != nil {
				return err
			}
			o := state.Groups[req.Group]
			if o == nil || o.Namespace != req.Namespace || o.Generation != req.ExpectedGeneration || !actor.Allows(PermissionTransfer, req.Namespace, req.Group) {
				return errScope
			}
			if freeze {
				if o.Frozen {
					return nil
				}
				o.Frozen = true
				return state.save(ctx, tx)
			}
			if headErr != nil || !o.Frozen || head != req.BaseRevision || strings.TrimSpace(req.NextWriter) == "" || req.NextWriter == o.Writer || o.Generation == math.MaxUint64 {
				return errScope
			}
			if len(o.Objects) == 0 {
				return errScope
			}
			if err := o.checkMembership(ctx, tx, req.Group); err != nil {
				return err
			}
			for _, r := range o.Objects {
				if r.Key.Kind != "BackendPool" {
					continue
				}
				obj, err := tx.Get(ctx, r.Key)
				if err != nil {
					return err
				}
				var pool adminv1.BackendPool
				if json.Unmarshal(obj.Payload, &pool) != nil {
					return errScope
				}
				if pool.Spec.Discovery != nil {
					key := discovery.BindingKey{Namespace: o.Namespace, PoolUID: r.UID, BindingID: pool.Spec.Discovery.EffectiveBindingID(r.UID)}
					if err := discovery.TransferWriter(ctx, tx, key, o.Writer, req.NextWriter); err != nil {
						return err
					}
				}
			}
			event := transferAudit{Actor: actor.Subject, Previous: o.Writer, Next: req.NextWriter, Namespace: o.Namespace, Group: req.Group, BaseRevision: head, Generation: o.Generation + 1, At: time.Now().UTC()}
			data, err := json.Marshal(event)
			if err != nil {
				return err
			}
			key := store.Key{Namespace: "_system", Kind: "ownership_transfer", Name: req.Group + "/" + strconv.FormatUint(event.Generation, 10)}
			if err := tx.Put(ctx, store.Object{Key: key, Revision: "1", Payload: data}, ""); err != nil {
				return err
			}
			o.Writer, o.Generation, o.Frozen = req.NextWriter, event.Generation, false
			return state.save(ctx, tx)
		})
	}
	if err := phase(true); err != nil {
		return err
	}
	return phase(false)
}

// PublicationGeneration binds accepted candidates and retries to a
// server-derived writer epoch, independent of CRD resource generations.
func PublicationGeneration(ctx context.Context) uint64 {
	g := requestGrant(ctx)
	if g.AllowCRDSource {
		return g.WriterGeneration
	}
	return 0
}
