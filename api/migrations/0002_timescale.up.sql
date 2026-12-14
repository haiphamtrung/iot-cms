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

-- columnstore => off: mặc định TimescaleDB 2.19 bật columnstore trên hypertable
-- mới; columnstore không hỗ trợ RLS (ENABLE ROW LEVEL SECURITY, CREATE POLICY,
-- FORCE) → 0003_rls fail. Columnar không cần thiết cho workload dòng-nhỏ
-- (point query + agg theo bucket); dùng lại nếu sau này cần phân tích kiểu cột.
SELECT create_hypertable('measurements', 'ts',
    chunk_time_interval => INTERVAL '7 days',
    columnstore => false);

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