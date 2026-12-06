package adminv1

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// EffectiveSource resolves the discovery source kind from explicit and implied fields.
func (d *DiscoverySpec) EffectiveSource() string {
	if d == nil {
		return ""
	}
	if source := strings.TrimSpace(d.Source); source != "" {
		return source
	}
	if len(d.Selector) > 0 {
		return "selector"
	}
	if strings.TrimSpace(d.ServiceName) != "" {
		return "service"
	}
	return ""
}

// EffectiveScheme returns the normalized upstream URL scheme for discovered endpoints.
func (d *DiscoverySpec) EffectiveScheme() string {
	if d == nil {
		return "http"
	}
	scheme := strings.ToLower(strings.TrimSpace(d.Scheme))
	if scheme == "" {
		return "http"
	}
	return scheme
}

// EffectiveAddressMode returns the normalized address mode for discovered endpoints.
func (d *DiscoverySpec) EffectiveAddressMode() string {
	if d == nil {
		return "perReplica"
	}
	mode := strings.TrimSpace(d.AddressMode)
	if mode == "" {
		return "perReplica"
	}
	return mode
}

// EffectiveDefinitionRevision returns the explicit DefinitionRevision or a
// deterministic content-based revision so changing selector/port creates a new
// immutable discovery partition instead of mutating a referenced binding.
func (d *DiscoverySpec) EffectiveDefinitionRevision() string {
	if d == nil {
		return ""
	}
	if rev := strings.TrimSpace(d.DefinitionRevision); rev != "" {
		return rev
	}
	keys := make([]string, 0, len(d.Selector))
	for k := range d.Selector {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "source=%s|svc=%s|port=%d|portName=%s|scheme=%s|mode=%s",
		d.EffectiveSource(),
		strings.TrimSpace(d.ServiceName),
		d.Port,
		strings.TrimSpace(d.PortName),
		d.EffectiveScheme(),
		d.EffectiveAddressMode(),
	)
	for _, k := range keys {
		_, _ = fmt.Fprintf(&b, "|%s=%s", k, d.Selector[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "auto-" + hex.EncodeToString(sum[:8])
}

// EffectiveBindingID returns the explicit BindingID or derives a stable,
// URL-path-safe immutable partition ID from poolUID and EffectiveDefinitionRevision.
func (d *DiscoverySpec) EffectiveBindingID(poolUID string) string {
	if d == nil {
		return ""
	}
	if id := strings.TrimSpace(d.BindingID); id != "" {
		return id
	}
	rev := d.EffectiveDefinitionRevision()
	sum := sha256.Sum256([]byte(poolUID + "@" + rev))
	return "bind-" + hex.EncodeToString(sum[:8])
}
