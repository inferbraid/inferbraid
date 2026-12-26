package admin

import (
	"context"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// DeclarationCompiler is the side-effect-free compiler boundary used by
// preview and publish.
type DeclarationCompiler interface {
	Compile(context.Context, compiler.Input) (planv1.Plan, []adminv1.Issue)
}

// DeclarationVersionReader is the C-02 boundary for historical immutable
// declaration versions. Without it, M1 falls back to the Store's current
// snapshot and can only compile the current draft revision.
type DeclarationVersionReader interface {
	ReadDeclarationVersion(context.Context, store.Key, string) (store.Object, error)
}

// CredentialService is implemented by C-03. Credential material never passes
// through the declaration Store used by this package.
type CredentialService interface {
	PutCredential(
		context.Context,
		string,
		string,
		string,
		adminv1.CredentialWrite,
	) (adminv1.Credential, error)
	GetCredential(context.Context, string, string) (adminv1.Credential, error)
	DeleteCredential(context.Context, string, string, string) error
}

// ReleaseSubmitter is the narrow C-02 publish boundary. Implementations own
// idempotency, durable candidate storage, and desired-pointer transitions.
type ReleaseSubmitter interface {
	Submit(context.Context, adminv1.ReleaseRequest, planv1.Plan) (adminv1.Release, error)
}

// ReleaseReader is an optional C-02 query boundary.
type ReleaseReader interface {
	GetRelease(context.Context, string) (adminv1.Release, error)
}

// TokenGrant is the M1 bearer-token authorization record. Empty namespace and
// release-group maps mean unrestricted scope for the granted permissions.
type TokenGrant struct {
	Subject              string
	AuthorizationVersion uint64
	identity             [32]byte
	WriterGeneration     uint64
	group, action        string
	live                 func() bool
	Permissions          map[string]bool
	Namespaces           map[string]bool
	ReleaseGroups        map[string]bool
	AllowCRDSource       bool // Only the dedicated Operator grant may assert CRD provenance.
}

// PreviewDiff identifies the authoritative base and selected declaration
// versions without mutating either.
type PreviewDiff struct {
	BaseRevision      string                   `json:"baseRevision,omitempty"`
	CandidateRevision string                   `json:"candidateRevision"`
	Selected          []planv1.ResourceVersion `json:"selected"`
}

type sourceContextKey struct{}

// SourceFromContext returns server-authenticated declaration provenance for
// injected services such as C-03.
func SourceFromContext(ctx context.Context) (adminv1.Source, bool) {
	source, ok := ctx.Value(sourceContextKey{}).(adminv1.Source)
	return source, ok
}

func contextWithSource(ctx context.Context, source adminv1.Source) context.Context {
	return context.WithValue(ctx, sourceContextKey{}, source)
}
