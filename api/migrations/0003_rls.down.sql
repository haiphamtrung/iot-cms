ALTER TABLE tenants      NO FORCE ROW LEVEL SECURITY;
ALTER TABLE measurements NO FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_events NO FORCE ROW LEVEL SECURITY;
ALTER TABLE alert_rules  NO FORCE ROW LEVEL SECURITY;
ALTER TABLE device_tokens NO FORCE ROW LEVEL SECURITY;
ALTER TABLE devices      NO FORCE ROW LEVEL SECURITY;
ALTER TABLE users        NO FORCE ROW LEVEL SECURITY;

DROP POLICY tenant_isolation_tenants ON tenants;
DROP POLICY tenant_isolation_measurements ON measurements;
DROP POLICY tenant_isolation_alert_events ON alert_events;
DROP POLICY tenant_isolation_alert_rules ON alert_rules;
DROP POLICY tenant_isolation_device_tokens ON device_tokens;
DROP POLICY tenant_isolation_devices ON devices;
DROP POLICY tenant_isolation_users ON users;

ALTER TABLE tenants      DISABLE ROW LEVEL SECURITY;
ALTER TABLE measurements DISABLE ROW LEVEL SECURITY;
ALTER TABLE alert_events DISABLE ROW LEVEL SECURITY;
ALTER TABLE alert_rules  DISABLE ROW LEVEL SECURITY;
ALTER TABLE device_tokens DISABLE ROW LEVEL SECURITY;
ALTER TABLE devices      DISABLE ROW LEVEL SECURITY;
ALTER TABLE users        DISABLE ROW LEVEL SECURITY;