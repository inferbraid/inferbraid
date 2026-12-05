package syncv1

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
)

const (
	CallerKeyAuthorityProtocol = "ordered/v1"
	CallerKeySyncRequired      = "required"
	CallerKeySyncSnapshot      = "snapshot"
	CallerKeySyncUnchanged     = "unchanged"
	CallerKeySyncUnavailable   = "unavailable"
	CallerKeySyncConflict      = "conflict"
)

// CallerKeyAuthority identifies the ordered sync protocol and the result of
// checking the data plane's cursor against authoritative state. Only snapshot
// and unchanged (with a matching cursor) can establish local freshness.
// Ordered authorization requires all CallerKey writers to advance the same
// Store generation and all serving data planes to enforce proof freshness.
type CallerKeyAuthority struct {
	Protocol   string `json:"protocol"`
	Status     string `json:"status"`
	Generation uint64 `json:"generation,omitempty"`
	Version    uint64 `json:"version,omitempty"`
}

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
	// Version identifies the content; it is not ordered.
	Version uint64 `json:"version"`
	// Generation increases on each committed CallerKey mutation in the
	// authoritative Store. Zero denotes a legacy, unordered snapshot.
	Generation uint64           `json:"generation,omitempty"`
	Keys       []CallerKeyEntry `json:"keys"`
}

// CallerKeyContentVersion identifies the ordered sequence of entries in a
// snapshot. Snapshot producers sort entries by namespace and name.
func CallerKeyContentVersion(entries []CallerKeyEntry) uint64 {
	if len(entries) == 0 {
		return 1
	}
	raw, _ := json.Marshal(entries) // CallerKeyEntry contains only JSON-safe values.
	sum := sha256.Sum256(raw)
	v := binary.BigEndian.Uint64(sum[:8])
	if v <= 1 {
		v += 2
	}
	return v
}
