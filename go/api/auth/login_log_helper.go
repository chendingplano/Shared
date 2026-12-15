package auth

import (
	"github.com/chendingplano/shared/go/api/loggerutil"
	"github.com/chendingplano/shared/go/api/securitylog"
	"github.com/chendingplano/shared/go/api/sysdatastores"
	"github.com/labstack/echo/v4"
)

// LoginLogParams holds the login-specific fields for a login attempt.
type LoginLogParams struct {
	LoginMethod    string
	FlowType       string
	FlowID         string
	Status         string
	FailureReason  string
	HTTPStatus     int
	Identifier     string
	IdentifierType string
	UserID         string
	SessionID      string
	Details        map[string]any
}

// LogLoginAttempt extracts connection metadata from the Echo context and
// records the login attempt in kb.login_logs. It also records it as a
// security event (auth.login_succeeded or auth.login_failed), which reaches
// ClickHouse default.security_logs.
func LogLoginAttempt(c echo.Context, params LoginLogParams) {
	recordLoginSecurityEvent(c, params)

	rec := sysdatastores.LoginLogDef{
		LoginMethod:    params.LoginMethod,
		FlowType:       params.FlowType,
		FlowID:         params.FlowID,
		Status:         params.Status,
		FailureReason:  params.FailureReason,
		HTTPStatus:     params.HTTPStatus,
		Identifier:     params.Identifier,
		IdentifierType: params.IdentifierType,
		UserID:         params.UserID,
		SessionID:      params.SessionID,
		Details:        params.Details,
	}

	if c != nil {
		req := c.Request()
		reqID := c.Response().Header().Get(echo.HeaderXRequestID)
		if reqID == "" {
			reqID = req.Header.Get(echo.HeaderXRequestID)
		}
		rec.RequestID = reqID
		rec.ClientIP = c.RealIP()
		rec.RemoteAddr = req.RemoteAddr
		rec.XForwardedFor = req.Header.Get("X-Forwarded-For")
		rec.XRealIP = req.Header.Get("X-Real-IP")
		rec.UserAgent = req.UserAgent()
		rec.Referer = req.Referer()
		rec.Origin = req.Header.Get("Origin")
		rec.Host = req.Host
		rec.RequestMethod = req.Method
		rec.RequestPath = req.URL.Path
		rec.AcceptLanguage = req.Header.Get("Accept-Language")
	}

	sysdatastores.AddLoginLog(rec)
}

// recordLoginSecurityEvent logs a login attempt as a security event.
// Any status other than "failed" (for example "succeeded" or "2fa_required")
// means the step that was attempted succeeded.
func recordLoginSecurityEvent(c echo.Context, params LoginLogParams) {
	logger := loggerutil.CreateDefaultLogger("20261215-470")
	event, outcome := securitylog.EventLoginSucceeded, securitylog.OutcomeSucceeded
	message := "Security event: login step succeeded (MID-20261215-75)"
	loc := "MID-20261215-75"
	if params.Status == "failed" {
		event, outcome = securitylog.EventLoginFailed, securitylog.OutcomeFailed
		message = "Security event: login step failed (MID-20261215-79)"
		loc = "MID-20261215-79"
	}
	securitylog.RecordEcho(c, logger, event, outcome, message,
		"loc", loc,
		"login_method", params.LoginMethod,
		"login_status", params.Status,
		"failure_reason", params.FailureReason,
		"http_status", params.HTTPStatus,
		"identifier", params.Identifier,
		"identifier_type", params.IdentifierType,
		"user_id", params.UserID)
}
