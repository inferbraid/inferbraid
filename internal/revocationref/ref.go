// Package revocationref defines the identities shared by revocation producers
// and consumers. The local factory key is not a revocation identity.
package revocationref

import (
	"strings"
	"unicode"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

func VersionID(namespace, name, version string) string {
	if namespace == "" {
		namespace = adminv1.DefaultNamespace
	}
	return namespace + "/" + name + "@" + version
}

// Namespace parses a canonical namespace/name@version without normalizing or
// accepting an ambiguous identity.
func Namespace(id string) (string, bool) {
	namespace, ref, _ := strings.Cut(id, "/")
	name, version, _ := strings.Cut(ref, "@")
	valid := func(value string) bool {
		return value != "" && !strings.ContainsAny(value, "/@") &&
			strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
	}
	return namespace, valid(namespace) && valid(name) && valid(version)
}

// Ref identifies a version independently of versions with the same spelling
// in the other kind.
type Ref struct {
	Kind      syncv1.RevocationKind
	VersionID string
}

// PlanVersions includes direct references as well as the dependency table so
// older plans without a complete pin table remain subject to revocation.
func PlanVersions(plan planv1.Plan) map[Ref]struct{} {
	refs := make(map[Ref]struct{})
	for _, pin := range plan.PluginVersions {
		refs[Ref{syncv1.RevocationKindPlugin, VersionID(pin.Namespace, pin.Name, pin.Version)}] = struct{}{}
	}
	for _, stage := range plan.Stages {
		if stage.PluginName != "" && stage.PluginVersion != "" {
			refs[Ref{syncv1.RevocationKindPlugin, VersionID(stage.Namespace, stage.PluginName, stage.PluginVersion)}] = struct{}{}
		}
	}
	for _, pin := range plan.CredentialVersions {
		refs[Ref{syncv1.RevocationKindCredential, VersionID(pin.Namespace, pin.Name, pin.Version)}] = struct{}{}
	}
	for _, pool := range plan.Pools {
		if pool.CredentialVersionID != "" {
			refs[Ref{syncv1.RevocationKindCredential, pool.CredentialVersionID}] = struct{}{}
		}
	}
	return refs
}
