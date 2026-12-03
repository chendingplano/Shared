package sysdatastores

import (
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/databaseutil"
	"github.com/chendingplano/shared/go/api/loggerutil"
)

const LoginLogsTableName = "kb.login_logs"

// LoginLogDef represents a single login attempt (success or failure) with
// connection metadata and login details.
type LoginLogDef struct {
	RequestID      string         `json:"request_id"`
	LoginMethod    string         `json:"login_method"`
	FlowType       string         `json:"flow_type"`
	FlowID         string         `json:"flow_id"`
	Status         string         `json:"status"`
	FailureReason  string         `json:"failure_reason"`
	HTTPStatus     int            `json:"http_status"`
	Identifier     string         `json:"identifier"`
	IdentifierType string         `json:"identifier_type"`
	UserID         string         `json:"user_id"`
	SessionID      string         `json:"session_id"`
	ClientIP       string         `json:"client_ip"`
	RemoteAddr     string         `json:"remote_addr"`
	XForwardedFor  string         `json:"x_forwarded_for"`
	XRealIP        string         `json:"x_real_ip"`
	UserAgent      string         `json:"user_agent"`
	Referer        string         `json:"referer"`
	Origin         string         `json:"origin"`
	Host           string         `json:"host"`
	RequestMethod  string         `json:"request_method"`
	RequestPath    string         `json:"request_path"`
	AcceptLanguage string         `json:"accept_language"`
	Details        map[string]any `json:"details,omitempty"`
}

// CreateLoginLogsTable creates the kb.login_logs table and its indexes if they
// do not already exist.
func CreateLoginLogsTable(
	logger ApiTypes.JimoLogger,
	db *sql.DB,
	dbType string,
) error {
	if db == nil {
		return nil
	}
	if dbType != ApiTypes.PgName {
		return nil
	}

	logger.Info("Create table", "table_name", LoginLogsTableName)

	stmt := `
CREATE SCHEMA IF NOT EXISTS kb;

CREATE TABLE IF NOT EXISTS kb.login_logs (
    id              BIGSERIAL    PRIMARY KEY,
    request_id      VARCHAR(64)  NOT NULL DEFAULT '',
    login_method    VARCHAR(32)  NOT NULL,
    flow_type       VARCHAR(32)  NOT NULL DEFAULT '',
    flow_id         VARCHAR(128) NOT NULL DEFAULT '',
    status          VARCHAR(32)  NOT NULL,
    failure_reason  TEXT         NOT NULL DEFAULT '',
    http_status     INT          NOT NULL DEFAULT 0,
    identifier      VARCHAR(255) NOT NULL DEFAULT '',
    identifier_type VARCHAR(32)  NOT NULL DEFAULT '',
    user_id         VARCHAR(255) NOT NULL DEFAULT '',
    session_id      VARCHAR(256) NOT NULL DEFAULT '',
    client_ip       VARCHAR(64)  NOT NULL DEFAULT '',
    remote_addr     VARCHAR(64)  NOT NULL DEFAULT '',
    x_forwarded_for TEXT         NOT NULL DEFAULT '',
    x_real_ip       VARCHAR(64)  NOT NULL DEFAULT '',
    user_agent      TEXT         NOT NULL DEFAULT '',
    referer         TEXT         NOT NULL DEFAULT '',
    origin          TEXT         NOT NULL DEFAULT '',
    host            VARCHAR(255) NOT NULL DEFAULT '',
    request_method  VARCHAR(16)  NOT NULL DEFAULT '',
    request_path    TEXT         NOT NULL DEFAULT '',
    accept_language TEXT         NOT NULL DEFAULT '',
    details         JSONB        NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_kb_login_logs_created_at ON kb.login_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_kb_login_logs_identifier ON kb.login_logs(identifier);
CREATE INDEX IF NOT EXISTS idx_kb_login_logs_client_ip  ON kb.login_logs(client_ip);
CREATE INDEX IF NOT EXISTS idx_kb_login_logs_status     ON kb.login_logs(status);
CREATE INDEX IF NOT EXISTS idx_kb_login_logs_user_id    ON kb.login_logs(user_id);
`
	if err := databaseutil.ExecuteStatement(db, stmt); err != nil {
		err1 := fmt.Errorf("failed creating table '%s' (MID-20261203-75): %w", LoginLogsTableName, err)
		logger.Error("failed creating table", "table_name", LoginLogsTableName, "error", err, "loc", "MID-20261203-75")
		return err1
	}

	return nil
}

// AddLoginLog asynchronously records a login attempt in kb.login_logs.
func AddLoginLog(record LoginLogDef) {
	db := ApiTypes.SharedDBHandle
	if db == nil || ApiTypes.DBType != ApiTypes.PgName {
		return
	}

	go func() {
		detailsJSON := "{}"
		if len(record.Details) > 0 {
			if b, err := json.Marshal(record.Details); err == nil {
				detailsJSON = string(b)
			}
		}

		const query = `
INSERT INTO kb.login_logs (
    request_id, login_method, flow_type, flow_id, status, failure_reason,
    http_status, identifier, identifier_type, user_id, session_id,
    client_ip, remote_addr, x_forwarded_for, x_real_ip, user_agent,
    referer, origin, host, request_method, request_path, accept_language, details
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11,
    $12, $13, $14, $15, $16,
    $17, $18, $19, $20, $21, $22, $23::jsonb
)`
		_, err := db.Exec(
			query,
			record.RequestID,
			record.LoginMethod,
			record.FlowType,
			record.FlowID,
			record.Status,
			record.FailureReason,
			record.HTTPStatus,
			record.Identifier,
			record.IdentifierType,
			record.UserID,
			record.SessionID,
			record.ClientIP,
			record.RemoteAddr,
			record.XForwardedFor,
			record.XRealIP,
			record.UserAgent,
			record.Referer,
			record.Origin,
			record.Host,
			record.RequestMethod,
			record.RequestPath,
			record.AcceptLanguage,
			detailsJSON,
		)
		if err != nil {
			logger := loggerutil.CreateDefaultLogger("20261203-101")
			logger.Error("failed inserting login log (MID-20261203-39)", "error", err, "loc", "MID-20261203-39")
		}
	}()
}
