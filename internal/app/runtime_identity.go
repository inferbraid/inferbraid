package app

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"strings"

	"github.com/inferbraid/inferbraid/internal/control/credentials"
)

const (
	peerTrustDomain = "inferbraid.com"
	peerAdmin       = "admin"
	peerOperator    = "operator"
	peerProbe       = "probe"
)

// peerIdentity returns only a sole canonical URI SAN. TLS still verifies the
// certificate chain and its ClientAuth usage before a request reaches us.
func peerIdentity(cert *x509.Certificate) string {
	if cert == nil || len(cert.URIs) != 1 || cert.URIs[0] == nil {
		return ""
	}
	uri := cert.URIs[0]
	if uri.Scheme != "spiffe" || uri.Host != peerTrustDomain || uri.User != nil ||
		uri.Opaque != "" || uri.RawPath != "" || uri.RawQuery != "" ||
		uri.ForceQuery || uri.Fragment != "" || uri.RawFragment != "" {
		return ""
	}
	return strings.TrimPrefix(uri.Path, "/")
}

func verifiedPeerIdentity(state *tls.ConnectionState) string {
	if state == nil || len(state.PeerCertificates) == 0 || len(state.VerifiedChains) == 0 {
		return ""
	}
	return peerIdentity(state.PeerCertificates[0])
}

func dataPlanePeerIdentity(identity string) (credentials.DeliveryIdentity, bool) {
	parts := strings.Split(identity, "/")
	if len(parts) != 3 || parts[0] != "dp" || !validPeerSegment(parts[1]) || !validPeerSegment(parts[2]) {
		return credentials.DeliveryIdentity{}, false
	}
	return credentials.DeliveryIdentity{ReleaseGroup: parts[1], InstanceID: parts[2]}, true
}

func validPeerSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	for _, c := range segment {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func splitAdminPeerHandler(next http.Handler, operatorToken string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role := verifiedPeerIdentity(r.TLS)
		probe := (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			(r.URL.Path == "/healthz" || r.URL.Path == "/readyz")
		operator := appBearerMatches(r, operatorToken)
		if (role == peerAdmin && !operator) || (role == peerOperator && (operator || probe)) ||
			(role == peerProbe && probe) {
			next.ServeHTTP(w, r)
			return
		}
		writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "admin_peer_identity_denied"})
	})
}
