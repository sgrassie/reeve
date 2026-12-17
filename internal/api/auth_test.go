package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stuart/mousagetes/internal/adapter"
	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/coordinator"
	"github.com/stuart/mousagetes/internal/events"
	"github.com/stuart/mousagetes/internal/gitwt"
	"github.com/stuart/mousagetes/internal/models"
	"github.com/stuart/mousagetes/internal/quota"
	"github.com/stuart/mousagetes/internal/store"
)

func newAuthTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	qe := quota.NewEngine(st)
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil)})
	return NewServer(coord).WithAuthToken("s3cret")
}

func TestAPIRequiresToken(t *testing.T) {
	srv := newAuthTestServer(t)

	do := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := do(httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	if rec := do(req); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	if rec := do(req); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d", rec.Code)
	}

	// Browser login: ?token= sets the cookie and redirects without the token.
	rec := do(httptest.NewRequest(http.MethodGet, "/?token=s3cret&tab=quotas", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?tab=quotas" {
		t.Fatalf("expected redirect stripping token, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != authCookieName || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected auth cookie: %+v", cookies)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.AddCookie(cookies[0])
	if rec := do(req); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with auth cookie, got %d", rec.Code)
	}

	if rec := do(httptest.NewRequest(http.MethodGet, "/?token=nope", nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad login token, got %d", rec.Code)
	}
}

func TestCORSOnlyInDevMode(t *testing.T) {
	srv := newAuthTestServer(t)
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/projects", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("CORS header must not be set outside dev mode")
	}

	srv.WithDevCORS(true)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" || rec.Code != http.StatusNoContent {
		t.Fatalf("expected dev CORS preflight, got %d %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
}
