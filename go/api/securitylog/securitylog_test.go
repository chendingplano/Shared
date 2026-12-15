package securitylog

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
)

type entry struct {
	msg  string
	args map[string]any
}

type fakeLogger struct{ entries []entry }

func (f *fakeLogger) add(msg string, args []any) {
	m := map[string]any{}
	for i := 0; i+1 < len(args); i += 2 {
		k, _ := args[i].(string)
		m[k] = args[i+1]
	}
	f.entries = append(f.entries, entry{msg, m})
}
func (f *fakeLogger) Debug(msg string, args ...any) {}
func (f *fakeLogger) Line(msg string, args ...any)  {}
func (f *fakeLogger) Info(msg string, args ...any)  { f.add(msg, args) }
func (f *fakeLogger) Warn(msg string, args ...any)  { f.add(msg, args) }
func (f *fakeLogger) Error(msg string, args ...any) { f.add(msg, args) }
func (f *fakeLogger) Trace(msg string)              {}
func (f *fakeLogger) Close()                        {}

func serve(t *testing.T, logger *fakeLogger, method, target string, h echo.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.Use(Middleware(logger))
	e.Any("/*", h)
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.7, 10.0.0.1")
	req.Header.Set("User-Agent", "scanner/1.0")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestMiddlewareRecordsDeniedStatuses(t *testing.T) {
	cases := []struct {
		status int
		event  string
	}{
		{http.StatusUnauthorized, EventUnauthenticated},
		{http.StatusForbidden, EventForbidden},
		{http.StatusMethodNotAllowed, EventMethodRejected},
		{http.StatusTooManyRequests, EventRateLimited},
	}
	for _, tc := range cases {
		logger := &fakeLogger{}
		serve(t, logger, http.MethodPost, "/x?a=1", func(c echo.Context) error {
			return c.String(tc.status, "no")
		})
		if len(logger.entries) != 1 {
			t.Fatalf("status %d: want 1 entry, got %d", tc.status, len(logger.entries))
		}
		a := logger.entries[0].args
		if a[AttrEvent] != tc.event || a["security_outcome"] != OutcomeDenied {
			t.Errorf("status %d: got event %v outcome %v", tc.status, a[AttrEvent], a["security_outcome"])
		}
		if a["client_ip"] != "203.0.113.7" || a["method"] != "POST" || a["path"] != "/x" ||
			a["query"] != "a=1" || a["user_agent"] != "scanner/1.0" || a["http_status"] != tc.status {
			t.Errorf("status %d: wrong request attributes %v", tc.status, a)
		}
	}
}

func TestMiddlewareUsesReturnedHTTPError(t *testing.T) {
	logger := &fakeLogger{}
	serve(t, logger, http.MethodGet, "/x", func(c echo.Context) error {
		return echo.NewHTTPError(http.StatusUnauthorized, "login")
	})
	if len(logger.entries) != 1 || logger.entries[0].args[AttrEvent] != EventUnauthenticated {
		t.Fatalf("want one auth.unauthenticated entry, got %+v", logger.entries)
	}
}

func TestMiddlewareIgnoresOtherStatuses(t *testing.T) {
	for _, st := range []int{http.StatusOK, http.StatusFound, http.StatusNotFound, http.StatusInternalServerError} {
		logger := &fakeLogger{}
		serve(t, logger, http.MethodGet, "/x", func(c echo.Context) error { return c.NoContent(st) })
		if len(logger.entries) != 0 {
			t.Errorf("status %d: want no entry, got %d", st, len(logger.entries))
		}
	}
}

func TestRecordEchoSuppressesMiddlewareDuplicate(t *testing.T) {
	logger := &fakeLogger{}
	serve(t, logger, http.MethodPost, "/login", func(c echo.Context) error {
		RecordEcho(c, logger, EventLoginFailed, OutcomeFailed, "failed (MID-test)")
		return c.String(http.StatusUnauthorized, "no")
	})
	if len(logger.entries) != 1 || logger.entries[0].args[AttrEvent] != EventLoginFailed {
		t.Fatalf("want only the explicit event, got %+v", logger.entries)
	}
}

func TestClientIPFallbacks(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "192.0.2.5:4444"
	if got := ClientIP(r); got != "192.0.2.5" {
		t.Errorf("remote addr: got %q", got)
	}
	r.Header.Set("X-Real-IP", "198.51.100.9")
	if got := ClientIP(r); got != "198.51.100.9" {
		t.Errorf("x-real-ip: got %q", got)
	}
}
