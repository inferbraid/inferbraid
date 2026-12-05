package syncv1

// CallerKeyEntry is the irreversible verification material pushed to data
// planes for one namespace-scoped caller API key. Raw secrets never cross
// the control-sync boundary.
type CallerKeyEntry struct {
	Namespace      string            `json:"namespace"`
	Name           string            `json:"name"`
	Revision       string            `json:"revision"`
	Algorithm      string            `json:"algorithm"`
	Salt           string            `json:"salt"`
	Hash           string            `json:"hash"`
	Subject        string            `json:"subject"`
	Attrs          map[string]string `json:"attrs,omitempty"`
	AllowedModels  *[]string         `json:"allowedModels,omitempty"`
	AllowedEntries []string          `json:"allowedEntries,omitempty"`
	Enabled        bool              `json:"enabled"`
	ExpiresAt      string            `json:"expiresAt,omitempty"`
}

// CallerKeySnapshot is an atomic point-in-time snapshot of all active caller
// keys synced from the control plane to data planes independently of releases.
type CallerKeySnapshot struct {
	Version uint64           `json:"version"`
	Keys    []CallerKeyEntry `json:"keys"`
}
