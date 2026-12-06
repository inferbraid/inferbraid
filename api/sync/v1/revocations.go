package syncv1

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// RevocationKind identifies an independently revocable immutable version.
type RevocationKind string

const (
	RevocationKindCredential RevocationKind = "credential"
	RevocationKindPlugin     RevocationKind = "plugin"
)

// RevocationRecord is one authoritative revocation fact. It is deliberately
// Store-free so both control and data plane can exchange the same payload.
type RevocationRecord struct {
	RequestID      string         `json:"requestId"`
	ReleaseGroup   string         `json:"releaseGroup"`
	Kind           RevocationKind `json:"kind"`
	VersionID      string         `json:"versionId"`
	Watermark      uint64         `json:"watermark"`
	RevokedAt      time.Time      `json:"revokedAt"`
	CancelInFlight bool           `json:"cancelInFlight,omitempty"`
	HardDeadline   time.Time      `json:"hardDeadline,omitzero"`
}

// RevocationSnapshot is the complete revocation view for one release group.
// Watermark is monotonic: a lower value must never replace a newer view.
type RevocationSnapshot struct {
	ReleaseGroup string             `json:"releaseGroup"`
	Watermark    uint64             `json:"watermark"`
	Records      []RevocationRecord `json:"records"`
}

// Digest computes the canonical digest used by Snapshot and RefreshResult for
// revocation payloads. Control and data plane must use the same algorithm.
func Digest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}
