package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

// endpointProjection is the DP-readable endpoint identity carried by endpoint
// refresh results. It intentionally carries identity and dial address only.
type endpointProjection struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
	Address    string `json:"address"`
}

// EndpointInventoryPayload is the DP-readable snapshot carried by endpoint
// refresh results.
type EndpointInventoryPayload struct {
	Endpoints []endpointProjection `json:"endpoints"`
}

// RefreshService connects authoritative bindings, observation rounds, and
// stream RefreshResult payloads. It never holds a data-plane Store or dials a
// discovered endpoint.
type RefreshService struct {
	Authority    *Authority
	ReleaseGroup string
}

func NewRefreshService(authority *Authority, releaseGroup string) *RefreshService {
	return &RefreshService{Authority: authority, ReleaseGroup: releaseGroup}
}

// Claim freezes pending refreshes for the trusted writer.
func (s *RefreshService) Claim(
	ctx context.Context,
	key BindingKey,
	claimID string,
	writer WriterLease,
) (ObservationRound, error) {
	if s == nil || s.Authority == nil {
		return ObservationRound{}, fmt.Errorf("discovery refresh: nil authority")
	}
	return s.Authority.ClaimObservation(ctx, key, ClaimObservationRequest{
		ClaimID: claimID, WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	})
}

// Observe publishes a complete authoritative inventory for one frozen round.
func (s *RefreshService) Observe(
	ctx context.Context,
	key BindingKey,
	round ObservationRound,
	version uint64,
	endpoints []Endpoint,
) (ObservationAck, error) {
	if s == nil || s.Authority == nil {
		return ObservationAck{}, fmt.Errorf("discovery refresh: nil authority")
	}
	candidate, err := buildInventory(version, round.WriterGeneration, endpoints, s.Authority.now())
	if err != nil {
		return ObservationAck{}, err
	}
	return s.Authority.AcknowledgeObservation(ctx, key, ObservationResult{
		RoundID: round.RoundID, WriterID: roundWriter(ctx, s, key, round.WriterGeneration),
		WriterGeneration: round.WriterGeneration, InventoryVersion: version,
		InventoryDigest: candidate.Digest, FullInventory: true, Endpoints: endpoints,
	})
}

// EncodeInventoryPayload projects an authoritative inventory into the canonical
// JSON payload and digest expected by data-plane discovery views.
func EncodeInventoryPayload(inventory Inventory) (payload []byte, digest string, err error) {
	projection := make([]endpointProjection, 0, len(inventory.Endpoints))
	for _, endpoint := range inventory.Endpoints {
		projection = append(projection, endpointProjection{
			ID: endpoint.ID, Generation: endpoint.InstanceGeneration, Address: endpoint.Address,
		})
	}
	payload, err = json.Marshal(EndpointInventoryPayload{Endpoints: projection})
	if err != nil {
		return nil, "", fmt.Errorf("discovery refresh: encode inventory: %w", err)
	}
	return payload, syncv1.Digest(payload), nil
}

// SnapshotMessage converts an authoritative inventory into an ordinary
// control-stream Snapshot message for a single data-plane session.
func SnapshotMessage(
	releaseGroup string,
	key BindingKey,
	sessionGeneration string,
	inventory Inventory,
) (syncv1.Snapshot, error) {
	if inventory.Version == 0 {
		return syncv1.Snapshot{}, fmt.Errorf("discovery snapshot: inventory version must be positive")
	}
	payload, digest, err := EncodeInventoryPayload(inventory)
	if err != nil {
		return syncv1.Snapshot{}, err
	}
	version := strconv.FormatUint(inventory.Version, 10)
	return syncv1.Snapshot{
		Scope: syncv1.StreamScope{
			Kind:         syncv1.StreamEndpoints,
			ReleaseGroup: releaseGroup,
			PoolUID:      key.PoolUID,
			BindingID:    key.BindingID,
		},
		Baseline:          version,
		Version:           version,
		Digest:            digest,
		Payload:           payload,
		SessionGeneration: sessionGeneration,
	}, nil
}

// RefreshResults converts one acknowledgement into session-bound stream
// messages. The payload is the exact complete inventory a DP view applies.
func (s *RefreshService) RefreshResults(key BindingKey, ack ObservationAck) ([]syncv1.RefreshResult, error) {
	if ack.RoundID == "" || ack.Inventory.Version == 0 {
		return nil, fmt.Errorf("discovery refresh: incomplete acknowledgement")
	}
	payload, digest, err := EncodeInventoryPayload(ack.Inventory)
	if err != nil {
		return nil, err
	}
	version := strconv.FormatUint(ack.Inventory.Version, 10)
	out := make([]syncv1.RefreshResult, 0, len(ack.Refreshes))
	for _, refresh := range ack.Refreshes {
		out = append(out, syncv1.RefreshResult{
			RefreshID: refresh.RefreshID,
			Scope: syncv1.StreamScope{
				Kind: syncv1.StreamEndpoints, ReleaseGroup: s.ReleaseGroup,
				PoolUID: key.PoolUID, BindingID: key.BindingID,
			},
			Version: version, Digest: digest, Snapshot: append([]byte(nil), payload...),
			SessionGeneration: refresh.SessionGeneration,
		})
	}
	return out, nil
}

func roundWriter(ctx context.Context, s *RefreshService, key BindingKey, generation uint64) string {
	snapshot, err := s.Authority.Snapshot(ctx, key)
	if err != nil || snapshot.Writer.Generation != generation {
		return ""
	}
	return snapshot.Writer.WriterID
}
