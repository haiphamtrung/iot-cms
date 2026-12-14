-- 0002_timescale: telemetry hypertable + policies
CREATE EXTENSION IF NOT EXISTS timescaledb;

CREATE TABLE measurements (
    tenant_id   BIGINT          NOT NULL,
    device_id   BIGINT          NOT NULL,
    ts          TIMESTAMPTZ     NOT NULL,
    metric_key  TEXT            NOT NULL,
    value       DOUBLE PRECISION NOT NULL,
    received_at TIMESTAMPTZ     NOT NULL DEFAULT now()
);

SELECT create_hypertable('measurements', 'ts', chunk_time_interval => INTERVAL '7 days');

CREATE INDEX idx_measurements_lookup
    ON measurements (tenant_id, device_id, metric_key, ts DESC);

-- Nén sau 7 ngày (chunk đã đóng); segment theo tenant/device cho skip block
ALTER TABLE measurements SET (
    timescaledb.compress,
    timescaledb.compress_segmentby = 'tenant_id, device_id',
    timescaledb.compress_orderby   = 'ts DESC'
);
SELECT add_compression_policy('measurements', INTERVAL '7 days');

-- Retention raw 90 ngày
SELECT add_retention_policy('measurements', INTERVAL '90 days');

-- Continuous aggregate measurements_1h tạo ở migration 0004: TimescaleDB không cho
-- CREATE MATERIALIZED VIEW ... WITH DATA trong transaction block, mà golang-migrate
-- chạy mỗi file trong 1 transaction. xem 0004_cagg.up.sql.