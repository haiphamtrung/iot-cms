-- 0004_cagg: continuous aggregate measurements_1h + policies.
--
-- Tách riêng khỏi 0002 vì golang-migrate chạy mỗi file trong 1 transaction,
-- còn TimescaleDB không cho CREATE MATERIALIZED VIEW ... WITH DATA trong
-- transaction block (SPEC §6).
--
-- View KHÔNG kế thừa RLS từ bảng cơ sở (SPEC §3) → phải policy riêng ngay tại đây.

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

-- RLS cho continuous aggregate: không có đoạn này thì query view đọc được
-- bucket của mọi tenant.
CREATE POLICY tenant_isolation_measurements_1h ON measurements_1h
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);
ALTER TABLE measurements_1h ENABLE ROW LEVEL SECURITY;
ALTER TABLE measurements_1h FORCE ROW LEVEL SECURITY;
