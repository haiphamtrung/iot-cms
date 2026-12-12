-- 0003_rls: tenant isolation bằng Row-Level Security.
--
-- Mô hình:
--   * `iotcms`    = owner, CHẠY MIGRATIONS (không bị policy chặn).
--   * `iotcms_app`= role runtime của Go API + mọi query ứng dụng.
--     FORCE ROW LEVEL SECURITY áp cho cả owner, nên role runtime phải là role
--     khác owner để policy có hiệu lực thật và migration không tự chặn mình.
--
-- Fail-closed: `current_setting('app.tenant_id', true)` trả NULL khi chưa set
-- → mọi so sánh ra NULL → không row nào đọc/ghi được. Go API PHẢI set
-- `SET LOCAL app.tenant_id` trong MỌI transaction có tenant context
-- (SPEC §3). Đây là chủ đích: quên set thì không leaks dữ liệu, thay vào đó fail.
--
-- Mỗi policy có cả USING (SELECT/UPDATE/DELETE) lẫn WITH CHECK (INSERT/UPDATE):
--Chỉ dùng USING thì INSERT không bị chặn (PostgreSQL mặc định WITH CHECK = true).

-- ---- 1. App role runtime (tách khỏi owner) ----
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'iotcms_app') THEN
        CREATE ROLE iotcms_app LOGIN PASSWORD 'change-me';
    END IF;
END
$$;

GRANT CONNECT ON DATABASE iotcms TO iotcms_app;
GRANT USAGE ON SCHEMA public TO iotcms_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO iotcms_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO iotcms_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO iotcms_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
    GRANT USAGE, SELECT ON SEQUENCES TO iotcms_app;

-- ---- 2. Enable RLS ----
ALTER TABLE tenants       ENABLE ROW LEVEL SECURITY;
ALTER TABLE users         ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices       ENABLE ROW LEVEL SECURITY;
ALTER TABLE device_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_rules   ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_events  ENABLE ROW LEVEL SECURITY;
ALTER TABLE measurements  ENABLE ROW LEVEL SECURITY;

-- ---- 3. Policies: USING + WITH CHECK trên mọi bảng có tenant_id ----
CREATE POLICY tenant_isolation_tenants ON tenants
    USING (id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (id = current_setting('app.tenant_id', true)::bigint);

CREATE POLICY tenant_isolation_users ON users
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);

CREATE POLICY tenant_isolation_devices ON devices
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);

CREATE POLICY tenant_isolation_device_tokens ON device_tokens
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);

CREATE POLICY tenant_isolation_alert_rules ON alert_rules
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);

CREATE POLICY tenant_isolation_alert_events ON alert_events
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);

CREATE POLICY tenant_isolation_measurements ON measurements
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);

-- ---- 4. Continuous aggregate KHÔNG kế thừa RLS từ bảng cơ sở.
-- measurements_1h là matview nên phải policy riêng, nếu không query view
-- sẽ đọc được bucket của mọi tenant.
CREATE POLICY tenant_isolation_measurements_1h ON measurements_1h
    USING (tenant_id = current_setting('app.tenant_id', true)::bigint)
    WITH CHECK (tenant_id = current_setting('app.tenant_id', true)::bigint);
ALTER TABLE measurements_1h ENABLE ROW LEVEL SECURITY;
ALTER TABLE measurements_1h FORCE ROW LEVEL SECURITY;

-- ---- 5. FORCE: áp cả với owner (bảo vệ chiều sâu nếu ai connect bằng iotcms) ----
ALTER TABLE tenants       FORCE ROW LEVEL SECURITY;
ALTER TABLE users         FORCE ROW LEVEL SECURITY;
ALTER TABLE devices       FORCE ROW LEVEL SECURITY;
ALTER TABLE device_tokens FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_rules   FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_events  FORCE ROW LEVEL SECURITY;
ALTER TABLE measurements  FORCE ROW LEVEL SECURITY;