-- +goose Up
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

-- +goose Down
DROP INDEX IF EXISTS kb.idx_kb_login_logs_user_id;
DROP INDEX IF EXISTS kb.idx_kb_login_logs_status;
DROP INDEX IF EXISTS kb.idx_kb_login_logs_client_ip;
DROP INDEX IF EXISTS kb.idx_kb_login_logs_identifier;
DROP INDEX IF EXISTS kb.idx_kb_login_logs_created_at;
DROP TABLE IF EXISTS kb.login_logs;
