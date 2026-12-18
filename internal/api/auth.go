package api

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// authCookieName is the HttpOnly cookie the Web UI uses to authenticate.
const authCookieName = "reeve_token"

// WithAuthToken requires every /api/ request to present token, either as an
// "Authorization: Bearer" header (TUI, CLI) or as the auth cookie (Web UI).
// An empty token disables authentication (tests only).
func (s *Server) WithAuthToken(token string) *Server {
	s.authToken = token
	return s
}

// WithDevCORS enables permissive CORS for http://localhost:* and
// http://127.0.0.1:* origins, for local frontend development only.
func (s *Server) WithDevCORS(enabled bool) *Server {
	s.devCORS = enabled
	return s
}

func (s *Server) tokenMatches(candidate string) bool {
	if s.authToken == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.authToken)) == 1
}

func (s *Server) requestAuthenticated(r *http.Request) bool {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if s.tokenMatches(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))) {
			return true
		}
	}
	if c, err := r.Cookie(authCookieName); err == nil && s.tokenMatches(c.Value) {
		return true
	}
	return false
}

// authorize enforces API authentication. It returns false when it has already
// written a response (rejection or login redirect).
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) bool {
	if s.authToken == "" {
		return true
	}
	// Scoped MCP endpoints carry their own per-run token.
	if strings.HasPrefix(r.URL.Path, "/mcp/") {
		return true
	}
	// Web UI login: /?token=<secret> sets the auth cookie and strips the token from the URL.
	if q := r.URL.Query(); q.Has("token") && !strings.HasPrefix(r.URL.Path, "/api/") {
		if !s.tokenMatches(q.Get("token")) {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return false
		}
		http.SetCookie(w, &http.Cookie{
			Name:     authCookieName,
			Value:    s.authToken,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		q.Del("token")
		safePath := "/" + strings.TrimLeft(r.URL.Path, "/")
		loc := safePath
		if encoded := q.Encode(); encoded != "" {
			loc += "?" + encoded
		}
		http.Redirect(w, r, loc, http.StatusSeeOther)
		return false
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		// Static SPA assets hold no secrets.
		return true
	}
	if s.requestAuthenticated(r) {
		return true
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{
		"error": "unauthorised: open the Web UI with `reeve web`, or send the daemon.token as a bearer token",
	})
	return false
}
