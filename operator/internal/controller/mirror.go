package controller

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	"github.com/inferbraid/inferbraid/operator/internal/translate"
)

// MirrorResult is the outcome of projecting one CRD generation into Admin.
type MirrorResult struct {
	Accepted      bool
	AdminRevision string
	AdminUID      string
	SourceUID     string
	Skipped       bool
}

func crdSourceContext(ctx context.Context, ref ObjectRef) context.Context {
	return adminclient.WithCRDSource(ctx, ref.UID, strconv.FormatInt(ref.Generation, 10))
}

func (r *Reconciler) upsertEntry(ctx context.Context, snapshot DeclarationSnapshot) (MirrorResult, error) {
	ctx = crdSourceContext(ctx, snapshot.Ref)
	ref := snapshot.Ref
	desired := translate.Entry(snapshot.Entry)
	switch desired.Spec.MatchMode {
	case "by_model", "by_path", "passthrough":
	default:
		return MirrorResult{}, fmt.Errorf("unsupported Entry matchMode")
	}
	primary := desired.Spec.PrimaryAuth
	switch desired.AuthMode {
	case "public":
		if primary == nil {
			return MirrorResult{}, fmt.Errorf("public Entry requires primaryAuth")
		}
	case "trusted":
		if primary == nil && len(desired.Spec.AuthPipeline) > 0 {
			return MirrorResult{}, fmt.Errorf("authPipeline requires primaryAuth")
		}
	default:
		return MirrorResult{}, fmt.Errorf("explicit Entry authMode required")
	}
	if primary != nil && strings.TrimSpace(primary.Active) == "" {
		return MirrorResult{}, fmt.Errorf("primaryAuth requires an active plugin")
	}
	existing, err := r.Admin.GetEntry(ctx, ref.Namespace, ref.Name)
	return r.project(snapshot, existing.Meta, err, false, func(match string) (adminv1.ResourceMeta, error) {
		written, err := r.Admin.PutEntryWithAuthMode(ctx, ref.Namespace, ref.Name, match, desired.Spec, desired.AuthMode)
		return written.Meta, err
	})
}

func (r *Reconciler) upsertRoute(ctx context.Context, snapshot DeclarationSnapshot) (MirrorResult, error) {
	ctx = crdSourceContext(ctx, snapshot.Ref)
	ref := snapshot.Ref
	desired := translate.ModelRoute(snapshot.ModelRoute)
	if desired.EntryID == "" || desired.Spec.OperationID == "" || len(desired.Spec.Targets) == 0 {
		return MirrorResult{}, fmt.Errorf("route requires entryRef, operationId and targets")
	}
	existing, err := r.Admin.GetRoute(ctx, ref.Namespace, desired.EntryID, ref.Name)
	return r.project(snapshot, existing.Meta, err, false, func(match string) (adminv1.ResourceMeta, error) {
		written, err := r.Admin.PutRoute(ctx, ref.Namespace, desired.EntryID, ref.Name, match, desired.Spec)
		return written.Meta, err
	})
}

func (r *Reconciler) upsertPool(ctx context.Context, snapshot DeclarationSnapshot) (MirrorResult, error) {
	ctx = crdSourceContext(ctx, snapshot.Ref)
	ref := snapshot.Ref
	desired := translate.BackendPool(snapshot.BackendPool)
	if (desired.Spec.Kind != "external" && desired.Spec.Kind != "self_hosted") || desired.Spec.Protocol.Active == "" {
		return MirrorResult{}, fmt.Errorf("pool requires a supported kind and protocol")
	}
	existing, err := r.Admin.GetPool(ctx, ref.Namespace, ref.Name)
	return r.project(snapshot, existing.Meta, err, false, func(match string) (adminv1.ResourceMeta, error) {
		written, err := r.Admin.PutPool(ctx, ref.Namespace, ref.Name, match, desired.Spec)
		return written.Meta, err
	})
}

func (r *Reconciler) upsertPluginVersion(ctx context.Context, snapshot DeclarationSnapshot) (MirrorResult, error) {
	ctx = crdSourceContext(ctx, snapshot.Ref)
	ref := snapshot.Ref
	desired := translate.PluginVersion(snapshot.PluginVersion)
	if desired.Spec.Version == "" || desired.Spec.Category == "" || desired.Spec.Carrier == "" || desired.Spec.ImplementationID == "" || len(desired.Spec.Stages) == 0 {
		return MirrorResult{}, fmt.Errorf("incomplete plugin version")
	}
	existing, err := r.Admin.GetPluginVersion(ctx, ref.Namespace, ref.Name, desired.Spec.Version)
	return r.project(snapshot, existing.Meta, err, false, func(match string) (adminv1.ResourceMeta, error) {
		written, err := r.Admin.PutPluginVersion(ctx, ref.Namespace, ref.Name, desired.Spec.Version, match, desired.Spec)
		return written.Meta, err
	})
}

func pluginVersion(snapshot DeclarationSnapshot) string {
	return snapshot.PluginVersion.Spec.Version
}

// project accepts only revisions with matching server-authenticated CRD provenance.
// Core records kind=crd and the Kubernetes UID only when the sync headers are
// present. A shared Admin subject is not proof of ownership.
func (r *Reconciler) project(
	snapshot DeclarationSnapshot, meta adminv1.ResourceMeta, getErr error, unchanged bool,
	put func(ifMatch string) (adminv1.ResourceMeta, error),
) (MirrorResult, error) {
	ref := snapshot.Ref
	match := ""
	switch {
	case getErr == nil:
		if meta.Revision == "" || !isCRDSource(meta, ref) {
			return MirrorResult{}, fmt.Errorf("Admin draft is not owned by this Kubernetes UID")
		}
		generation, err := strconv.ParseInt(meta.Source.Generation, 10, 64)
		if err != nil || generation < 1 || generation > ref.Generation {
			return MirrorResult{}, fmt.Errorf("invalid or newer Admin source generation")
		}
		// Core may normalize a draft. A new generation still needs a source update.
		unchanged = generation == ref.Generation && (ref.Kind != KindCredential || unchanged)
		if unchanged {
			return MirrorResult{Accepted: true, AdminRevision: meta.Revision, AdminUID: meta.UID, SourceUID: ref.UID, Skipped: true}, nil
		}
		match = meta.Revision
	case !isNotFound(getErr):
		return MirrorResult{}, getErr
	}
	written, err := put(match)
	if err != nil {
		return MirrorResult{}, err
	}
	if !isCRDSource(written, ref) || written.Source.Generation != strconv.FormatInt(ref.Generation, 10) {
		return MirrorResult{}, fmt.Errorf("Admin did not acknowledge the CRD source generation")
	}
	if written.Revision == "" {
		return MirrorResult{}, fmt.Errorf("declaration revision missing from Admin write response")
	}
	r.mu.Lock()
	r.receipts[ref.UID] = written.Revision
	r.mu.Unlock()
	return MirrorResult{Accepted: true, AdminRevision: written.Revision, AdminUID: written.UID, SourceUID: ref.UID}, nil
}

func isCRDSource(meta adminv1.ResourceMeta, ref ObjectRef) bool {
	return meta.Source.Kind == translate.SourceKind && ref.UID != "" && meta.Source.ExternalID == ref.UID
}

// deleteMirrorIfOwned deletes the Admin mirror only when ExternalID still matches
// the deleted CRD UID. Recreated objects with a new UID are preserved.
// Deleting a control-plane mirror is never requested by CRD deletion waiters in
// reverse: callers must not delete Kubernetes objects when Admin deletes.
func (r *Reconciler) deleteMirrorIfOwned(ctx context.Context, ref ObjectRef, entryRef, pluginVersion string) error {
	switch ref.Kind {
	case KindEntry:
		existing, err := r.Admin.GetEntry(ctx, ref.Namespace, ref.Name)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !isCRDSource(existing.Meta, ref) {
			return nil
		}
		return r.Admin.DeleteEntry(ctx, ref.Namespace, ref.Name, existing.Meta.Revision)
	case KindModelRoute:
		existing, err := r.Admin.GetRoute(ctx, ref.Namespace, entryRef, ref.Name)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !isCRDSource(existing.Meta, ref) {
			return nil
		}
		return r.Admin.DeleteRoute(ctx, ref.Namespace, entryRef, ref.Name, existing.Meta.Revision)
	case KindBackendPool:
		existing, err := r.Admin.GetPool(ctx, ref.Namespace, ref.Name)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !isCRDSource(existing.Meta, ref) {
			return nil
		}
		return r.Admin.DeletePool(ctx, ref.Namespace, ref.Name, existing.Meta.Revision)
	case KindPluginVersion:
		existing, err := r.Admin.GetPluginVersion(ctx, ref.Namespace, ref.Name, pluginVersion)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !isCRDSource(existing.Meta, ref) {
			return nil
		}
		return r.Admin.DeletePluginVersion(ctx, ref.Namespace, ref.Name, pluginVersion, existing.Meta.Revision)
	case KindCredential:
		existing, err := r.Admin.GetCredential(ctx, ref.Namespace, ref.Name)
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !isCRDSource(existing.Meta, ref) {
			return nil
		}
		return r.Admin.DeleteCredential(ctx, ref.Namespace, ref.Name, existing.Meta.Revision)
	default:
		return fmt.Errorf("unsupported kind %q", ref.Kind)
	}
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	if adminv1.IsCode(err, "not_found") {
		return true
	}
	var apiErr *adminv1.APIError
	if errors.As(err, &apiErr) && apiErr.Status == 404 {
		return true
	}
	return false
}
