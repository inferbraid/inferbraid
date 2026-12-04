// Package syncv1 defines JSON-friendly control-sync message bodies mirroring sync.proto.
package syncv1

import (
	"errors"
	"fmt"
)

// ControlMessage carries at most one body (logical oneof).
type ControlMessage struct {
	Hello            *Hello            `json:"hello,omitempty"`
	HelloAck         *HelloAck         `json:"helloAck,omitempty"`
	Prepare          *Prepare          `json:"prepare,omitempty"`
	Prepared         *Prepared         `json:"prepared,omitempty"`
	Nack             *Nack             `json:"nack,omitempty"`
	Activate         *Activate         `json:"activate,omitempty"`
	Applied          *Applied          `json:"applied,omitempty"`
	RequestAdmission *RequestAdmission `json:"requestAdmission,omitempty"`
	AdmissionGranted *AdmissionGranted `json:"admissionGranted,omitempty"`
	Drain            *Drain            `json:"drain,omitempty"`
	Draining         *Draining         `json:"draining,omitempty"`
	InstanceDrained  *InstanceDrained  `json:"instanceDrained,omitempty"`
	Refresh          *Refresh          `json:"refresh,omitempty"`
	RefreshResult    *RefreshResult    `json:"refreshResult,omitempty"`
	Drained          *Drained          `json:"drained,omitempty"`
	Snapshot         *Snapshot         `json:"snapshot,omitempty"`
	Delta            *Delta            `json:"delta,omitempty"`
	Resync           *Resync           `json:"resync,omitempty"`
}

// Validate rejects malformed logical oneof values and acknowledgements that
// are not bound to a session generation.
func (m ControlMessage) Validate() error {
	bodies := []bool{
		m.Hello != nil, m.HelloAck != nil, m.Prepare != nil, m.Prepared != nil,
		m.Nack != nil, m.Activate != nil, m.Applied != nil,
		m.RequestAdmission != nil, m.AdmissionGranted != nil, m.Drain != nil,
		m.Draining != nil, m.InstanceDrained != nil, m.Refresh != nil,
		m.RefreshResult != nil, m.Drained != nil, m.Snapshot != nil,
		m.Delta != nil, m.Resync != nil,
	}
	count := 0
	for _, present := range bodies {
		if present {
			count++
		}
	}
	if count != 1 {
		return fmt.Errorf("control message must contain exactly one body, got %d", count)
	}
	switch {
	case m.Prepared != nil && m.Prepared.SessionGeneration == "":
		return errors.New("prepared acknowledgement requires sessionGeneration")
	case m.Applied != nil && m.Applied.SessionGeneration == "":
		return errors.New("applied acknowledgement requires sessionGeneration")
	case m.Drained != nil && m.Drained.SessionGeneration == "":
		return errors.New("drained acknowledgement requires sessionGeneration")
	case m.Draining != nil && m.Draining.SessionGeneration == "":
		return errors.New("draining acknowledgement requires sessionGeneration")
	case m.InstanceDrained != nil && m.InstanceDrained.SessionGeneration == "":
		return errors.New("instanceDrained acknowledgement requires sessionGeneration")
	}
	return nil
}

// Hello is sent by the data plane when opening a control session.
type Hello struct {
	InstanceID      string                  `json:"instanceId"`
	AppliedRevision string                  `json:"appliedRevision"`
	SyncVersions    []string                `json:"syncVersions,omitempty"`
	PlanVersions    []string                `json:"planVersions,omitempty"`
	Capabilities    []string                `json:"capabilities,omitempty"`
	StreamCursors   []StreamCursor          `json:"streamCursors,omitempty"`
	BuiltinVersions []ImplementationVersion `json:"builtinVersions,omitempty"`
}

// HelloAck completes version negotiation and assigns session generation.
type HelloAck struct {
	ReleaseGroup        string `json:"releaseGroup"`
	SelectedSyncVersion string `json:"selectedSyncVersion"`
	SessionGeneration   string `json:"sessionGeneration"`
}

// Prepare announces a warming candidate to a data-plane member.
type Prepare struct {
	ReleaseID           string `json:"releaseId"`
	ReleaseGroup        string `json:"releaseGroup"`
	CandidateRevision   string `json:"candidateRevision"`
	PlanDigest          string `json:"planDigest"`
	AdmissionGeneration string `json:"admissionGeneration"`
	SessionGeneration   string `json:"sessionGeneration"`
}

// Prepared acknowledges successful local preparation for a release.
type Prepared struct {
	ReleaseID           string `json:"releaseId"`
	CandidateRevision   string `json:"candidateRevision"`
	PlanDigest          string `json:"planDigest"`
	AdmissionGeneration string `json:"admissionGeneration"`
	SessionGeneration   string `json:"sessionGeneration"`
}

// Nack rejects a staged command.
type Nack struct {
	ReleaseID string `json:"releaseId,omitempty"`
	Stage     string `json:"stage"`
	Reason    string `json:"reason"`
}

// Activate switches new request handling to a committed revision.
type Activate struct {
	ReleaseID         string `json:"releaseId"`
	ReleaseGroup      string `json:"releaseGroup"`
	Revision          string `json:"revision"`
	PlanDigest        string `json:"planDigest"`
	SessionGeneration string `json:"sessionGeneration"`
}

// Applied reports that Activate was applied locally.
type Applied struct {
	ReleaseID         string `json:"releaseId,omitempty"`
	ReleaseGroup      string `json:"releaseGroup,omitempty"`
	Revision          string `json:"revision"`
	PlanDigest        string `json:"planDigest"`
	SessionGeneration string `json:"sessionGeneration,omitempty"`
}

// Drained reports that an old plan no longer has live request references.
type Drained struct {
	ReleaseGroup      string `json:"releaseGroup"`
	Revision          string `json:"revision"`
	PlanDigest        string `json:"planDigest"`
	SessionGeneration string `json:"sessionGeneration"`
}

// RequestAdmission asks for ingress authorization after local apply.
type RequestAdmission struct {
	ReleaseID         string `json:"releaseId,omitempty"`
	ReleaseGroup      string `json:"releaseGroup,omitempty"`
	Revision          string `json:"revision"`
	PlanDigest        string `json:"planDigest"`
	SessionGeneration string `json:"sessionGeneration,omitempty"`
}

// AdmissionGranted returns a durable admission generation.
type AdmissionGranted struct {
	AdmissionGeneration string `json:"admissionGeneration"`
	Revision            string `json:"revision"`
	PlanDigest          string `json:"planDigest"`
	SessionGeneration   string `json:"sessionGeneration,omitempty"`
}

// Drain begins controlled drain for an instance.
type Drain struct {
	WithdrawalID        string `json:"withdrawalId"`
	InstanceID          string `json:"instanceId"`
	AdmissionGeneration string `json:"admissionGeneration"`
	SessionGeneration   string `json:"sessionGeneration"`
}

// Draining acknowledges drain has started.
type Draining struct {
	WithdrawalID      string `json:"withdrawalId"`
	SessionGeneration string `json:"sessionGeneration,omitempty"`
}

// InstanceDrained reports drain completion.
type InstanceDrained struct {
	WithdrawalID      string `json:"withdrawalId"`
	SessionGeneration string `json:"sessionGeneration,omitempty"`
}

// Refresh requests a freshness anchor for a partition.
type Refresh struct {
	RefreshID         string      `json:"refreshId"`
	Scope             StreamScope `json:"scope"`
	Version           string      `json:"version,omitempty"`
	SessionGeneration string      `json:"sessionGeneration"`
	Partition         string      `json:"partition,omitempty"` // Deprecated.
}

// RefreshResult delivers authoritative data for a refresh.
type RefreshResult struct {
	RefreshID         string      `json:"refreshId"`
	Scope             StreamScope `json:"scope"`
	Version           string      `json:"version"`
	Digest            string      `json:"digest"`
	Snapshot          []byte      `json:"snapshot,omitempty"`
	SessionGeneration string      `json:"sessionGeneration"`
	ViewOrDigest      []byte      `json:"viewOrDigest,omitempty"` // Deprecated.
}

// CredentialMaterial is credential ciphertext or a reject reason.
type CredentialMaterial struct {
	VersionID    string `json:"versionId"`
	Ciphertext   []byte `json:"ciphertext,omitempty"`
	RejectCode   string `json:"rejectCode,omitempty"`
	RejectReason string `json:"rejectReason,omitempty"`
	Version      string `json:"version,omitempty"` // Deprecated.
}

// StreamKind identifies one independently versioned update stream.
type StreamKind string

const (
	StreamConfig      StreamKind = "config"
	StreamEndpoints   StreamKind = "endpoints"
	StreamRevocations StreamKind = "revocations"
)

// StreamScope is assigned by the control plane from trusted runtime identity.
type StreamScope struct {
	Kind         StreamKind `json:"kind"`
	ReleaseGroup string     `json:"releaseGroup,omitempty"`
	PoolUID      string     `json:"poolUid,omitempty"`
	BindingID    string     `json:"bindingId,omitempty"`
}

type StreamCursor struct {
	Scope    StreamScope `json:"scope"`
	Baseline string      `json:"baseline,omitempty"`
	Version  string      `json:"version,omitempty"`
}

type ImplementationVersion struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Snapshot fully replaces one scoped view and establishes a delta baseline.
type Snapshot struct {
	Scope             StreamScope `json:"scope"`
	Baseline          string      `json:"baseline"`
	Version           string      `json:"version"`
	Digest            string      `json:"digest"`
	Payload           []byte      `json:"payload"`
	SessionGeneration string      `json:"sessionGeneration"`
}

// Delta applies only to its exact baseline and previous stream version.
type Delta struct {
	Scope             StreamScope `json:"scope"`
	Baseline          string      `json:"baseline"`
	PreviousVersion   string      `json:"previousVersion"`
	Version           string      `json:"version"`
	Digest            string      `json:"digest"`
	Payload           []byte      `json:"payload"`
	SessionGeneration string      `json:"sessionGeneration"`
}

// Resync requests a full Snapshot for one stream scope.
type Resync struct {
	Scope             StreamScope `json:"scope"`
	KnownBaseline     string      `json:"knownBaseline,omitempty"`
	KnownVersion      string      `json:"knownVersion,omitempty"`
	Reason            string      `json:"reason"`
	SessionGeneration string      `json:"sessionGeneration"`
}

type GetVersionsRequest struct {
	PlanIdentity       string   `json:"planIdentity"`
	CredentialVersions []string `json:"credentialVersions"`
	SessionGeneration  string   `json:"sessionGeneration"`
}

type GetVersionsResponse struct {
	Credentials []CredentialMaterial `json:"credentials"`
}
