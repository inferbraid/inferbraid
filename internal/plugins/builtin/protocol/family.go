package protocol

import (
	"fmt"
	"slices"
	"strings"
)

// FamilyCombo describes an entry→upstream pairing over a content family.
type FamilyCombo struct {
	Family        string
	FamilyVersion string
	EntryOp       OperationDecl
	UpstreamOp    OperationDecl
	Direction     string
	Features      []string // required features for this request
}

// ValidateFamilyCombo checks operation-family identity, direction support, and
// that every required feature is supported by both sides. Unsupported required
// features must be rejected before send.
func ValidateFamilyCombo(combo FamilyCombo) error {
	if combo.Family == "" || combo.FamilyVersion == "" {
		return fmt.Errorf("family and familyVersion are required")
	}
	if combo.EntryOp.Family != combo.Family || combo.UpstreamOp.Family != combo.Family {
		return fmt.Errorf("entry/upstream family mismatch for %s", combo.Family)
	}
	if combo.EntryOp.FamilyVersion != combo.FamilyVersion || combo.UpstreamOp.FamilyVersion != combo.FamilyVersion {
		return fmt.Errorf("entry/upstream family version mismatch for %s@%s", combo.Family, combo.FamilyVersion)
	}
	if combo.Direction == "" {
		return fmt.Errorf("direction is required")
	}
	if !slices.Contains(combo.EntryOp.Directions, combo.Direction) &&
		!slices.Contains(combo.EntryOp.Directions, DirectionSameProtocol) {
		return fmt.Errorf("entry operation %s does not support direction %s", combo.EntryOp.ID, combo.Direction)
	}
	if !slices.Contains(combo.UpstreamOp.Directions, combo.Direction) &&
		!slices.Contains(combo.UpstreamOp.Directions, DirectionSameProtocol) {
		return fmt.Errorf("upstream operation %s does not support direction %s", combo.UpstreamOp.ID, combo.Direction)
	}
	for _, feature := range combo.Features {
		if feature == "" {
			continue
		}
		if !featureSupported(combo.EntryOp, feature) {
			return fmt.Errorf("entry cannot satisfy required feature %q", feature)
		}
		if !featureSupported(combo.UpstreamOp, feature) {
			return fmt.Errorf("upstream cannot satisfy required feature %q; reject before send", feature)
		}
	}
	return nil
}

func featureSupported(op OperationDecl, feature string) bool {
	if slices.Contains(op.RequiredFeatures, feature) || slices.Contains(op.OptionalFeatures, feature) {
		return true
	}
	// Same-protocol passthrough of frames may list the feature under stream modes.
	for _, mode := range op.StreamModes {
		if strings.EqualFold(mode, feature) {
			return true
		}
	}
	return false
}
