package app

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/admin"
)

const (
	adminSessionCookieName = "inferbraid_admin_session"
	adminSessionHeaderName = "X-InferBraid-UI"
	adminSessionTTL        = 12 * time.Hour
	adminSessionPath       = "/admin/v1/session"
)

type adminSessionEntry struct {
	token     string
	expiresAt time.Time
}

type adminSessionStore struct {
	mu       sync.Mutex
	sessions map[string]adminSessionEntry
	now      func() time.Time
}

func newAdminSessionStore() *adminSessionStore {
	return &adminSessionStore{
		sessions: make(map[string]adminSessionEntry),
		now:      time.Now,
	}
}

func (s *adminSessionStore) create(token string) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.sessions {
		if !v.expiresAt.After(now) {
			delete(s.sessions, k)
		}
	}
	s.sessions[id] = adminSessionEntry{
		token:     token,
		expiresAt: now.Add(adminSessionTTL),
	}
	return id, nil
}

func (s *adminSessionStore) lookup(id string) (string, bool) {
	if strings.TrimSpace(id) == "" {
		return "", false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[id]
	if !ok {
		return "", false
	}
	if !entry.expiresAt.After(now) {
		delete(s.sessions, id)
		return "", false
	}
	return entry.token, true
}

func (s *adminSessionStore) remove(id string) {
	if strings.TrimSpace(id) == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

func resolveValidAdminToken(server *admin.Server, configuredToken, candidate string, strict bool) (string, bool) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || (strict && candidate == localAdminToken) || crdSourceGrant(server, candidate).AllowCRDSource {
		return "", false
	}
	if configuredToken != "" && configuredToken != localAdminToken && crdSourceGrant(server, candidate).Subject == "" {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(configuredToken)) == 1 {
			return configuredToken, true
		}
		return "", false
	}
	if server != nil && len(server.Tokens) > 0 {
		for known := range server.Tokens {
			if subtle.ConstantTimeCompare([]byte(candidate), []byte(known)) == 1 {
				return known, true
			}
		}
		return "", false
	}
	if !strict &&
		subtle.ConstantTimeCompare([]byte(candidate), []byte(localAdminToken)) == 1 {
		return localAdminToken, true
	}
	return "", false
}

func bearerFromRequest(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < len("Bearer ") || !strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[len("Bearer "):])
}

func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func writeSessionCookie(w http.ResponseWriter, r *http.Request, id string, maxAge int) {
	//nolint:gosec // Secure tracks request TLS/X-Forwarded-Proto so HTTPS deployments enforce Secure while local HTTP still works.
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   requestIsHTTPS(r),
		MaxAge:   maxAge,
	})
}

func adminSessionMiddleware(server *admin.Server, configuredToken string, next http.Handler, strict bool) http.Handler {
	store := newAdminSessionStore()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == adminSessionPath {
			handleAdminSession(w, r, server, configuredToken, store, strict)
			return
		}
		if r.Header.Get("Authorization") == "" {
			if cookie, err := r.Cookie(adminSessionCookieName); err == nil {
				if token, ok := store.lookup(cookie.Value); ok {
					if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
						if r.Header.Get(adminSessionHeaderName) == "" {
							writeAppJSON(w, http.StatusForbidden, map[string]any{
								"code":    "forbidden",
								"message": "missing UI session header",
								"status":  http.StatusForbidden,
							})
							return
						}
					}
					cloned := r.Clone(admin.WithBrowserSession(r.Context(), cookie.Value, func() bool {
						current, active := store.lookup(cookie.Value)
						return active && current == token
					}))
					cloned.Header = r.Header.Clone()
					cloned.Header.Set("Authorization", "Bearer "+token)
					next.ServeHTTP(w, cloned)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func handleAdminSession(
	w http.ResponseWriter,
	r *http.Request,
	server *admin.Server,
	configuredToken string,
	store *adminSessionStore,
	strict bool,
) {
	bearer := bearerFromRequest(r)
	if crdSourceGrant(server, bearer).AllowCRDSource {
		writeAppJSON(w, http.StatusUnauthorized, map[string]any{
			"code":    "unauthorized",
			"message": "invalid admin credentials",
			"status":  http.StatusUnauthorized,
		})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if bearer != "" {
			if _, ok := resolveValidAdminToken(server, configuredToken, bearer, strict); ok {
				writeAppJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
				return
			}
		}
		if cookie, err := r.Cookie(adminSessionCookieName); err == nil {
			if _, ok := store.lookup(cookie.Value); ok {
				writeAppJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
				return
			}
		}
		writeAppJSON(w, http.StatusUnauthorized, map[string]any{
			"code":    "unauthorized",
			"message": "admin session required",
			"status":  http.StatusUnauthorized,
		})
	case http.MethodPost:
		candidate := bearer
		if candidate == "" && r.Body != nil {
			var payload struct {
				Token string `json:"token"`
			}
			dec := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
			if err := dec.Decode(&payload); err == nil {
				candidate = payload.Token
			}
		}
		validToken, ok := resolveValidAdminToken(server, configuredToken, candidate, strict)
		if !ok {
			writeAppJSON(w, http.StatusUnauthorized, map[string]any{
				"code":    "unauthorized",
				"message": "invalid admin credentials",
				"status":  http.StatusUnauthorized,
			})
			return
		}
		id, err := store.create(validToken)
		if err != nil {
			writeAppJSON(w, http.StatusInternalServerError, map[string]any{
				"code":    "unavailable",
				"message": "unable to create session",
				"status":  http.StatusInternalServerError,
			})
			return
		}
		writeSessionCookie(w, r, id, int(adminSessionTTL/time.Second))
		writeAppJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
	case http.MethodDelete:
		if r.Header.Get(adminSessionHeaderName) == "" && bearer == "" {
			writeAppJSON(w, http.StatusForbidden, map[string]any{
				"code":    "forbidden",
				"message": "missing UI session header",
				"status":  http.StatusForbidden,
			})
			return
		}
		if cookie, err := r.Cookie(adminSessionCookieName); err == nil {
			store.remove(cookie.Value)
		}
		writeSessionCookie(w, r, "", -1)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
