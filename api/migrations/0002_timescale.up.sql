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

-- Continuous aggregate 1h: bucket dài hạn
CREATE MATERIALIZED VIEW measurements_1h
WITH (timescaledb.continuous) AS
SELECT
    tenant_id,
    device_id,
    metric_key,
    time_bucket('1 hour', ts) AS bucket,
    avg(value)  AS avg_value,
    min(value)  AS min_value,
    max(value)  AS max_value,
    count(*)    AS n
FROM measurements
GROUP BY tenant_id, device_id, metric_key, bucket;

SELECT add_continuous_aggregate_policy('measurements_1h',
    start_offset      => INTERVAL '3 days',
    end_offset        => INTERVAL '1 day',
    schedule_interval => INTERVAL '1 hour');

-- Aggregate giữ 1 năm
SELECT add_retention_policy('measurements_1h', INTERVAL '365 days');