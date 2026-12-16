package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chendingplano/shared/go/api/loggerutil"
	"github.com/labstack/echo/v4"
	ory "github.com/ory/client-go"
)

func TestKratosLogoutExpiredSessionClearsCookiesWithoutAlerts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"No active session"}}`))
	}))
	defer server.Close()

	original := kratosClient
	t.Cleanup(func() { kratosClient = original })
	t.Setenv("KRATOS_PUBLIC_URL", server.URL)
	InitKratosClient()
	var alerts []loggerutil.AlertRecord
	loggerutil.SetAlertSink(func(record loggerutil.AlertRecord) { alerts = append(alerts, record) })
	t.Cleanup(func() { loggerutil.SetAlertSink(nil) })

	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: "expired-test-session"})
	resp := httptest.NewRecorder()
	if err := HandleLogoutKratos(echo.New().NewContext(req, resp)); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusOK {
		t.Fatalf("logout status = %d, want 200", resp.Code)
	}
	for _, cookie := range resp.Result().Cookies() {
		if cookie.Name == "session_token" && cookie.MaxAge < 0 {
			if len(alerts) != 0 {
				t.Fatalf("expired logout emitted %d alerts, starting with %q", len(alerts), alerts[0].Message)
			}
			return
		}
	}
	t.Fatal("logout did not clear the expired session cookie")
}

// fakeLogoutKratos stands in for Kratos's public and admin APIs during logout
// and records which logout route the handler used.
type fakeLogoutKratos struct {
	nativeLogoutStatus int
	nativeTokens       []string
	browserFlowCalls   int
	adminDeletes       []string
}

func newFakeLogoutKratos(t *testing.T, nativeLogoutStatus int) *fakeLogoutKratos {
	t.Helper()
	f := &fakeLogoutKratos{nativeLogoutStatus: nativeLogoutStatus}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/sessions/whoami":
			_, _ = w.Write([]byte(`{"id":"s1","active":true,"identity":{"id":"u1","schema_id":"default","schema_url":"http://kratos.test/s","traits":{"email":"root@example.com"}}}`))
		case r.URL.Path == "/self-service/logout/api" && r.Method == http.MethodDelete:
			var body ory.PerformNativeLogoutBody
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.nativeTokens = append(f.nativeTokens, body.SessionToken)
			w.WriteHeader(f.nativeLogoutStatus)
		case r.URL.Path == "/self-service/logout/browser":
			f.browserFlowCalls++
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"No active session"}}`))
		case strings.HasPrefix(r.URL.Path, "/admin/identities/") && r.Method == http.MethodDelete:
			f.adminDeletes = append(f.adminDeletes, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	original := kratosClient
	t.Cleanup(func() { kratosClient = original })
	t.Setenv("KRATOS_PUBLIC_URL", server.URL)
	t.Setenv("KRATOS_ADMIN_URL", server.URL)
	InitKratosClient()
	return f
}

func logoutWithSessionToken(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: "session_token", Value: token})
	resp := httptest.NewRecorder()
	if err := HandleLogoutKratos(echo.New().NewContext(req, resp)); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusOK {
		t.Fatalf("logout status = %d, want 200", resp.Code)
	}
	return resp
}

// A password login holds only the session_token cookie. Logout must end that
// session with its token, not try the browser flow (which always answers 401
// without an ory_kratos_session cookie) or end the user's other sessions.
func TestKratosLogoutTokenSessionUsesNativeLogout(t *testing.T) {
	f := newFakeLogoutKratos(t, http.StatusNoContent)
	logoutWithSessionToken(t, "token-logout-1")

	if len(f.nativeTokens) != 1 || f.nativeTokens[0] != "token-logout-1" {
		t.Fatalf("native logout tokens = %v, want [token-logout-1]", f.nativeTokens)
	}
	if f.browserFlowCalls != 0 {
		t.Fatalf("browser logout flow called %d times, want 0", f.browserFlowCalls)
	}
	if len(f.adminDeletes) != 0 {
		t.Fatalf("admin session deletes = %v, want none", f.adminDeletes)
	}
}

// If Kratos refuses the token logout for another reason, the handler still
// ends the user's sessions through the Admin API.
func TestKratosLogoutTokenFailureFallsBackToAdmin(t *testing.T) {
	f := newFakeLogoutKratos(t, http.StatusInternalServerError)
	logoutWithSessionToken(t, "token-logout-2")

	if len(f.adminDeletes) != 1 || f.adminDeletes[0] != "/admin/identities/u1/sessions" {
		t.Fatalf("admin session deletes = %v, want [/admin/identities/u1/sessions]", f.adminDeletes)
	}
	if f.browserFlowCalls != 0 {
		t.Fatalf("browser logout flow called %d times, want 0", f.browserFlowCalls)
	}
}
