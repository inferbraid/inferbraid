package protocol

// Role names which side of the gateway an operation declaration applies to.
const (
	RoleEntry    = "entry"
	RoleUpstream = "upstream"
)

// Direction names conversion directions for an operation-family combo.
const (
	DirectionSameProtocol     = "same_protocol"
	DirectionEntryToFamily    = "entry_to_family"
	DirectionFamilyToUpstream = "family_to_upstream"
)

// OperationDecl is the per-operation delivery checklist required by the
// inference protocol contract.
type OperationDecl struct {
	ID               string   `json:"id"`
	Version          string   `json:"version"`
	Roles            []string `json:"roles"`
	Method           string   `json:"method"`
	Path             string   `json:"path"`
	ContentTypes     []string `json:"contentTypes"`
	StreamModes      []string `json:"streamModes"`
	Family           string   `json:"family"`
	FamilyVersion    string   `json:"familyVersion"`
	Directions       []string `json:"directions"`
	RequiredFeatures []string `json:"requiredFeatures,omitempty"`
	OptionalFeatures []string `json:"optionalFeatures,omitempty"`
	StateScope       string   `json:"stateScope"`  // none | shared_domain | pool | endpoint
	UsageSource      string   `json:"usageSource"` // upstream_tokens | not_applicable
	UsageFields      []string `json:"usageFields,omitempty"`
	Termination      []string `json:"termination,omitempty"`
}

// AdapterDecl groups the operations an adapter artifact exposes.
type AdapterDecl struct {
	Name       string          `json:"name"`
	Version    string          `json:"version"`
	Operations []OperationDecl `json:"operations"`
}

// Declarer exposes adapter operation declarations for host validation.
type Declarer interface {
	Operations() AdapterDecl
}

// FindOperation returns the first operation matching id, or false.
func (d AdapterDecl) FindOperation(id string) (OperationDecl, bool) {
	for _, op := range d.Operations {
		if op.ID == id {
			return op, true
		}
	}
	return OperationDecl{}, false
}

// SupportsMount reports whether method/path is declared for the given role.
func (d AdapterDecl) SupportsMount(role, method, path string) bool {
	for _, op := range d.Operations {
		if op.Method != method || normalizePath(op.Path) != normalizePath(path) {
			continue
		}
		for _, r := range op.Roles {
			if r == role || r == "both" {
				return true
			}
		}
	}
	return false
}

func normalizePath(path string) string {
	if path == "" {
		return path
	}
	if path[0] != '/' {
		return "/" + path
	}
	return path
}
