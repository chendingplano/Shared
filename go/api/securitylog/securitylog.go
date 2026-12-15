// Package securitylog records security events (denied requests, failed and
// successful logins, logouts, requests to protected pages without a session)
// as ordinary log lines with a fixed set of attributes.
//
// Every event carries the attribute "security_event". The telemetry collector
// ships the log file to ClickHouse (default.otel_logs), and a materialized view
// there copies every line that has this attribute into default.security_logs,
// which keeps them for a year. The DDL lives in
// ChenWeb/observability/clickhouse/security_logs.sql.
//
// Events are logged at Info level on purpose: Warn and Error also write to the
// alert table, and an Internet scanner can produce hundreds of denials a minute.
package securitylog

import (
	"net"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/labstack/echo/v4"
)

// Event types. Keep them stable: they are stored and queried in ClickHouse.
const (
	EventUnauthenticated = "auth.unauthenticated"    // no valid session for a protected resource
	EventForbidden       = "auth.forbidden"          // signed in (or not) but not allowed; includes CSRF rejections
	EventLoginSucceeded  = "auth.login_succeeded"    // a login or second-factor step succeeded
	EventLoginFailed     = "auth.login_failed"       // a login or second-factor step failed
	EventLogout          = "auth.logout"             // a user signed out
	EventMethodRejected  = "request.method_rejected" // HTTP method not allowed (e.g. POST to a page)
	EventRateLimited     = "request.rate_limited"    // too many requests
)

// Outcomes.
const (
	OutcomeDenied    = "denied"
	OutcomeFailed    = "failed"
	OutcomeSucceeded = "succeeded"
)

// AttrEvent is the attribute that marks a log line as a security event.
const AttrEvent = "security_event"

// loggedKey is set on an Echo context once an event was recorded for the
// request, so Middleware does not record the same request a second time.
const loggedKey = "securitylog.recorded"

var (
	hostOnce sync.Once
	hostName string
)

func host() string {
	hostOnce.Do(func() {
		hostName, _ = os.Hostname()
	})
	return hostName
}

// ClientIP returns the client address: the first X-Forwarded-For entry, then
// X-Real-IP, then the socket peer. Behind Caddy the headers are set by Caddy;
// a request that reaches the Go server directly can forge them, which is why
// remote_addr is recorded as well.
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := strings.TrimSpace(first); ip != "" {
			return ip
		}
	}
	if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// requestAttrs returns the standard attributes of one event.
func requestAttrs(r *http.Request, event, outcome string) []any {
	attrs := []any{
		AttrEvent, event,
		"security_outcome", outcome,
		"host_name", host(),
	}
	if r == nil {
		return attrs
	}
	return append(attrs,
		"client_ip", ClientIP(r),
		"remote_addr", r.RemoteAddr,
		"forwarded_for", truncate(r.Header.Get("X-Forwarded-For"), 256),
		"method", r.Method,
		"path", truncate(r.URL.Path, 1024),
		"query", truncate(r.URL.RawQuery, 1024),
		"request_host", r.Host,
		"user_agent", truncate(r.UserAgent(), 512),
		"referer", truncate(r.Referer(), 1024),
		"origin", r.Header.Get("Origin"),
	)
}

// Record logs one security event. message must end with its MID LOC, written
// at the call site. args are extra key-value pairs (for example "user_email",
// "reason", "loc"); they follow the standard attributes.
func Record(logger ApiTypes.JimoLogger, r *http.Request, event, outcome, message string, args ...any) {
	if logger == nil {
		return
	}
	logger.Info(message, append(requestAttrs(r, event, outcome), args...)...)
}

// RecordEcho is Record for an Echo handler. It also marks the request as
// recorded, so Middleware does not log a second event for its status code.
func RecordEcho(c echo.Context, logger ApiTypes.JimoLogger, event, outcome, message string, args ...any) {
	var r *http.Request
	if c != nil {
		r = c.Request()
		c.Set(loggedKey, true)
	}
	Record(logger, r, event, outcome, message, args...)
}

// eventForStatus maps a response status to the security event it signals.
func eventForStatus(status int) (string, bool) {
	switch status {
	case http.StatusUnauthorized:
		return EventUnauthenticated, true
	case http.StatusForbidden:
		return EventForbidden, true
	case http.StatusMethodNotAllowed:
		return EventMethodRejected, true
	case http.StatusTooManyRequests:
		return EventRateLimited, true
	}
	return "", false
}

// Middleware records a security event for every response with status 401,
// 403, 405 or 429, unless the handler already recorded one with RecordEcho.
// Register it first (outermost), so it sees the final status, including
// errors returned to Echo's error handler.
func Middleware(logger ApiTypes.JimoLogger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			err := next(c)

			status := c.Response().Status
			if err != nil && !c.Response().Committed {
				status = http.StatusInternalServerError
				if he, ok := err.(*echo.HTTPError); ok {
					status = he.Code
				}
			}
			event, ok := eventForStatus(status)
			if !ok {
				return err
			}
			if done, _ := c.Get(loggedKey).(bool); done {
				return err
			}
			Record(logger, c.Request(), event, OutcomeDenied,
				"Security event: request denied (MID-20261215-74)",
				"http_status", status,
				"loc", "MID-20261215-74")
			return err
		}
	}
}
