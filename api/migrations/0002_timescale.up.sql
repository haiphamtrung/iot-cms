-- 0002_timescale: hypertable telemetry.
--
-- LƯU Ý 1 (thứ tự): RLS + policy cho measurements gắn NGAY ở đây (không đợi
-- 0003) vì TimescaleDB từ chối create_hypertable trên bảng đã ENABLE RLS.
-- LƯU Ý 2 (phạm vi policy): policy measurements chỉ USING, không WITH CHECK,
-- không FORCE — image TimescaleDB bản mới bật columnstore mặc định và reject
-- 2 lệnh này trên hypertable (xem chi tiết + hệ quả ở 0003_rls.up.sql).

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

-- ---- RLS measurements (bắt buộc ở đây, ngay sau khi hypertable tạo) ----
ALTER TABLE measurements ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation_measurements ON measurements
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint);

-- Retention raw 90 ngày
SELECT add_retention_policy('measurements', INTERVAL '90 days');

-- Nén sau 7 ngày (SET timescaledb.compress): KHÔNG thực hiện ở v1.
-- TimescaleDB bản mới coi compression == columnstore, và RLS + columnstore
-- loại trừ nhau hai chiều: bật compression rồi thì ENABLE/policy/FORCE RLS bị
-- reject "operation not supported on hypertables that have columnstore
-- enabled"; bật RLS rồi thì SET compress bị reject "columnstore cannot be used
-- on table with row security". Với ~5.000 measurements/giờ, giữ RLS đầy đủ
-- quan trọng hơn nén tự động (SPEC §3). Nếu cần nén: bỏ RLS ở tầng DB + kiểm
-- tenant trong app, hoặc migration riêng sau.

-- Continuous aggregate measurements_1h: tạo ở 0004 (không cho
-- CREATE MATERIALIZED VIEW ... WITH DATA trong transaction block).
