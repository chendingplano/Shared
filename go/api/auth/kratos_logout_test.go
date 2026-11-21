package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chendingplano/shared/go/api/loggerutil"
	"github.com/labstack/echo/v4"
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
