ALTER TABLE tenants       NO FORCE ROW LEVEL SECURITY;
ALTER TABLE users         NO FORCE ROW LEVEL SECURITY;
ALTER TABLE devices       NO FORCE ROW LEVEL SECURITY;
ALTER TABLE device_tokens NO FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_rules   NO FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_events  NO FORCE ROW LEVEL SECURITY;
ALTER TABLE measurements  NO FORCE ROW LEVEL SECURITY;
ALTER TABLE measurements_1h NO FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS tenant_isolation_measurements_1h ON measurements_1h;
ALTER TABLE measurements_1h DISABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS tenant_isolation_measurements ON measurements;
DROP POLICY IF EXISTS tenant_isolation_alert_events ON alert_events;
DROP POLICY IF EXISTS tenant_isolation_alert_rules ON alert_rules;
DROP POLICY IF EXISTS tenant_isolation_device_tokens ON device_tokens;
DROP POLICY IF EXISTS tenant_isolation_devices ON devices;
DROP POLICY IF EXISTS tenant_isolation_users ON users;
DROP POLICY IF EXISTS tenant_isolation_tenants ON tenants;

ALTER TABLE tenants       DISABLE ROW LEVEL SECURITY;
ALTER TABLE users         DISABLE ROW LEVEL SECURITY;
ALTER TABLE devices       DISABLE ROW LEVEL SECURITY;
ALTER TABLE device_tokens DISABLE ROW LEVEL SECURITY;
ALTER TABLE alert_rules   DISABLE ROW LEVEL SECURITY;
ALTER TABLE alert_events  DISABLE ROW LEVEL SECURITY;
ALTER TABLE measurements  DISABLE ROW LEVEL SECURITY;

-- App role có thể còn tham chiếu session cũ; giữ role lại nhưng thu quyền.
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM iotcms_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM iotcms_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
    REVOKE ALL ON TABLES FROM iotcms_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
    REVOKE ALL ON SEQUENCES FROM iotcms_app;
REVOKE USAGE ON SCHEMA public FROM iotcms_app;
REVOKE CONNECT ON DATABASE iotcms FROM iotcms_app;
-- DROP ROLE bỏ comment nếu muốn xoá sạch:
-- DROP ROLE IF EXISTS iotcms_app;