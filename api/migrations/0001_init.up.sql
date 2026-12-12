-- 0001_init: core relational schema
CREATE TABLE tenants (
    id            BIGSERIAL PRIMARY KEY,
    name          TEXT NOT NULL UNIQUE,
    device_limit  INT  NOT NULL DEFAULT 0, -- 0 = chưa enforce (v1), chuẩn bị cho billing
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id            BIGSERIAL PRIMARY KEY,
    tenant_id     BIGINT NOT NULL REFERENCES tenants(id),
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL CHECK (role IN ('admin', 'viewer')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_users_tenant ON users (tenant_id);

CREATE TABLE devices (
    id            BIGSERIAL PRIMARY KEY,
    tenant_id     BIGINT NOT NULL REFERENCES tenants(id),
    name          TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);

-- Chỉ lưu hash SHA-256; token plaintext hiển thị đúng 1 lần khi tạo/rotate
CREATE TABLE device_tokens (
    id            BIGSERIAL PRIMARY KEY,
    device_id     BIGINT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    tenant_id     BIGINT NOT NULL REFERENCES tenants(id),
    token_hash    TEXT NOT NULL UNIQUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at    TIMESTAMPTZ
);
CREATE INDEX idx_device_tokens_device ON device_tokens (device_id) WHERE revoked_at IS NULL;

CREATE TABLE alert_rules (
    id                   BIGSERIAL PRIMARY KEY,
    tenant_id            BIGINT NOT NULL REFERENCES tenants(id),
    device_id            BIGINT REFERENCES devices(id) ON DELETE CASCADE, -- NULL = mọi device
    metric_key           TEXT NOT NULL,
    op                   TEXT NOT NULL CHECK (op IN ('>', '>=', '<', '<=')),
    threshold            DOUBLE PRECISION NOT NULL,
    severity             TEXT NOT NULL CHECK (severity IN ('info', 'warn', 'critical')),
    min_interval_seconds INT  NOT NULL DEFAULT 900,
    enabled              BOOLEAN NOT NULL DEFAULT true,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_alert_rules_tenant ON alert_rules (tenant_id) WHERE enabled;

CREATE TABLE alert_events (
    id              BIGSERIAL PRIMARY KEY,
    tenant_id       BIGINT NOT NULL REFERENCES tenants(id),
    rule_id         BIGINT NOT NULL REFERENCES alert_rules(id),
    device_id       BIGINT NOT NULL REFERENCES devices(id),
    metric_key      TEXT NOT NULL,
    value           DOUBLE PRECISION NOT NULL,
    threshold       DOUBLE PRECISION NOT NULL,
    severity        TEXT NOT NULL,
    fired_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at     TIMESTAMPTZ,
    acknowledged_by BIGINT REFERENCES users(id),
    acknowledged_at TIMESTAMPTZ
);
CREATE INDEX idx_alert_events_tenant_time ON alert_events (tenant_id, fired_at DESC);
CREATE INDEX idx_alert_events_active ON alert_events (tenant_id) WHERE resolved_at IS NULL;