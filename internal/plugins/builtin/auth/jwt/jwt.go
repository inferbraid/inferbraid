// Package jwt implements the builtin JWT Auth plugin.
package jwt

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers jwt@builtin.
type Factory struct {
	// Clock overrides wall time for expiry checks in tests.
	Clock func() time.Time
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "jwt",
		Version:  "builtin",
		Category: plugin.CategoryAuth,
		Runtime:  plugin.RuntimeBuiltin,
		// Auth Verify/Enrich carriers are closed by the stage contract.
		Stages: []string{plugin.StageAuthenticate},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"header":{"type":"string","minLength":1},
				"issuer":{"type":"string","minLength":1},
				"audience":{"type":"string","minLength":1},
				"audiences":{"type":"array","items":{"type":"string"}},
				"algorithm":{"type":"string","enum":["HS256","RS256"]},
				"hmacSecret":{"type":"string"},
				"rsaPublicKeyPEM":{"type":"string"},
				"subjectClaim":{"type":"string"},
				"authDomain":{"type":"string"},
				"attrClaims":{"type":"object"},
				"allowedModelsClaim":{"type":"string"},
				"allowedAttrKeys":{"type":"array","items":{"type":"string"}},
				"mode":{"type":"string","enum":["authenticate","verify","enrich"]},
				"clockSkewSeconds":{"type":"integer","minimum":0}
			},
			"required":["issuer","algorithm"],
			"additionalProperties":false
		}`,
	}
}

type config struct {
	Header             string            `json:"header"`
	Issuer             string            `json:"issuer"`
	Audience           string            `json:"audience"`
	Audiences          []string          `json:"audiences"`
	Algorithm          string            `json:"algorithm"`
	HMACSecret         string            `json:"hmacSecret"`
	RSAPublicKeyPEM    string            `json:"rsaPublicKeyPEM"`
	SubjectClaim       string            `json:"subjectClaim"`
	Domain             string            `json:"authDomain"`
	AttrClaims         map[string]string `json:"attrClaims"`
	AllowedModelsClaim string            `json:"allowedModelsClaim"`
	AllowedAttrKeys    []string          `json:"allowedAttrKeys"`
	Mode               string            `json:"mode"`
	ClockSkewSeconds   int               `json:"clockSkewSeconds"`
}

type instance struct {
	cfg    config
	clock  func() time.Time
	rsaKey *rsa.PublicKey
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{
		Header:       "Authorization",
		SubjectClaim: "sub",
		Domain:       "jwt",
		Mode:         "authenticate",
		Algorithm:    "HS256",
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid jwt config", err)
		}
	}
	if cfg.Header == "" {
		cfg.Header = "Authorization"
	}
	if cfg.SubjectClaim == "" {
		cfg.SubjectClaim = "sub"
	}
	if cfg.Domain == "" {
		cfg.Domain = "jwt"
	}
	if cfg.Mode == "" {
		cfg.Mode = "authenticate"
	}
	if cfg.Issuer == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "jwt issuer is required")
	}
	switch cfg.Algorithm {
	case "HS256":
		if cfg.HMACSecret == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "jwt hmacSecret is required for HS256")
		}
	case "RS256":
		if strings.TrimSpace(cfg.RSAPublicKeyPEM) == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "jwt rsaPublicKeyPEM is required for RS256")
		}
	default:
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "jwt algorithm must be HS256 or RS256")
	}
	audiences := append([]string(nil), cfg.Audiences...)
	if cfg.Audience != "" {
		audiences = append(audiences, cfg.Audience)
	}
	if len(audiences) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "jwt audience is required")
	}
	cfg.Audiences = audiences

	inst := &instance{cfg: cfg, clock: f.Clock}
	if inst.clock == nil {
		inst.clock = time.Now
	}
	if cfg.Algorithm == "RS256" {
		key, err := parseRSAPublicKey(cfg.RSAPublicKeyPEM)
		if err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid rsa public key", err)
		}
		inst.rsaKey = key
	}
	return inst, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Authenticate verifies signature, issuer, audience, and expiry.
func (i *instance) Authenticate(_ context.Context, in plugin.AuthInput) (plugin.AuthResult, error) {
	token := extractBearer(headerValue(in.Headers, i.cfg.Header))
	if token == "" {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "missing bearer token"}, nil
	}
	claims, err := i.verifyJWT(token)
	if err != nil {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: err.Error()}, nil
	}
	subjectID, _ := claims[i.cfg.SubjectClaim].(string)
	if strings.TrimSpace(subjectID) == "" {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "missing subject claim"}, nil
	}
	attrs := meta.Attrs{}
	for claim, attrKey := range i.cfg.AttrClaims {
		if len(i.cfg.AllowedAttrKeys) > 0 && !contains(i.cfg.AllowedAttrKeys, attrKey) {
			continue
		}
		if v, ok := claims[claim]; ok {
			attrs[attrKey] = fmt.Sprint(v)
		}
	}
	var models *[]string
	if i.cfg.AllowedModelsClaim != "" {
		if raw, ok := claims[i.cfg.AllowedModelsClaim]; ok {
			parsed, perr := parseStringList(raw)
			if perr != nil {
				return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "invalid allowed models claim"}, nil
			}
			models = &parsed
		}
	}
	return plugin.AuthResult{
		Subject:           meta.Subject{ID: subjectID, AuthDomain: i.cfg.Domain},
		Attrs:             attrs,
		AllowedModels:     models,
		CredentialHeaders: credentialHeaders(i.cfg.Header),
	}, nil
}

func (i *instance) verifyJWT(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed jwt")
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid jwt header encoding")
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return nil, fmt.Errorf("invalid jwt header")
	}
	if !strings.EqualFold(header.Alg, i.cfg.Algorithm) {
		return nil, fmt.Errorf("unexpected jwt algorithm")
	}
	signingInput := parts[0] + "." + parts[1]
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid jwt signature encoding")
	}
	switch i.cfg.Algorithm {
	case "HS256":
		mac := hmac.New(sha256.New, []byte(i.cfg.HMACSecret))
		_, _ = mac.Write([]byte(signingInput))
		if !hmac.Equal(mac.Sum(nil), sig) {
			return nil, fmt.Errorf("invalid jwt signature")
		}
	case "RS256":
		sum := sha256.Sum256([]byte(signingInput))
		if err := rsa.VerifyPKCS1v15(i.rsaKey, crypto.SHA256, sum[:], sig); err != nil {
			return nil, fmt.Errorf("invalid jwt signature")
		}
	}
	payloadJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid jwt payload encoding")
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadJSON, &claims); err != nil {
		return nil, fmt.Errorf("invalid jwt payload")
	}
	if iss, _ := claims["iss"].(string); iss != i.cfg.Issuer {
		return nil, fmt.Errorf("invalid jwt issuer")
	}
	if !audienceMatches(claims["aud"], i.cfg.Audiences) {
		return nil, fmt.Errorf("invalid jwt audience")
	}
	now := i.clock().UTC()
	skew := time.Duration(i.cfg.ClockSkewSeconds) * time.Second
	if exp, ok := numericTime(claims["exp"]); ok {
		if now.After(exp.Add(skew)) {
			return nil, fmt.Errorf("jwt expired")
		}
	} else {
		return nil, fmt.Errorf("jwt missing exp")
	}
	if nbf, ok := numericTime(claims["nbf"]); ok {
		if now.Before(nbf.Add(-skew)) {
			return nil, fmt.Errorf("jwt not yet valid")
		}
	}
	return claims, nil
}

func audienceMatches(raw any, want []string) bool {
	switch v := raw.(type) {
	case string:
		return contains(want, v)
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if ok && contains(want, s) {
				return true
			}
		}
	}
	return false
}

func numericTime(raw any) (time.Time, bool) {
	switch v := raw.(type) {
	case float64:
		sec, frac := math.Modf(v)
		return time.Unix(int64(sec), int64(frac*1e9)).UTC(), true
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return time.Time{}, false
		}
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)).UTC(), true
	default:
		return time.Time{}, false
	}
}

func parseStringList(raw any) ([]string, error) {
	switch v := raw.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("non-string model")
			}
			out = append(out, s)
		}
		return out, nil
	case string:
		if strings.TrimSpace(v) == "" {
			return []string{}, nil
		}
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported models claim type")
	}
}

func parseRSAPublicKey(pemBytes string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemBytes))
	if block == nil {
		return nil, fmt.Errorf("no PEM block")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rsaKey, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("not an RSA public key")
	}
	return rsaKey, nil
}

func headerValue(headers map[string]string, name string) string {
	if headers == nil {
		return ""
	}
	if raw := headers[name]; raw != "" {
		return raw
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// CallerAuthFields lists inbound fields that can carry caller JWT credentials.
func CallerAuthFields(raw []byte) []string {
	var cfg struct {
		Header string `json:"header"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	return credentialHeaders(cfg.Header)
}

func credentialHeaders(header string) []string {
	if strings.TrimSpace(header) == "" {
		header = "Authorization"
	}
	if strings.EqualFold(header, "Cookie") {
		return []string{header}
	}
	return []string{header, "Cookie"}
}

func extractBearer(raw string) string {
	token := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(token), "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	return token
}

func contains(items []string, want string) bool {
	return slices.Contains(items, want)
}

var _ plugin.Factory = Factory{}
var _ plugin.Authenticator = (*instance)(nil)
