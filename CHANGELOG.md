# Changelog

## [Unreleased]

### Changed
- RLS (0003_rls): policy thêm `WITH CHECK` alongside `USING` (chặn INSERT leak cross-tenant);
  thêm policy riêng cho `measurements_1h` (matview không kế thừa RLS);
  tạo role runtime `iotcms_app` tách owner `iotcms` (FORCE RLS giờ có hiệu lực thật);
  down migration thu quyền `iotcms_app`.
- SPEC §3/§4: mô tả hai role, fail-closed, `WITH CHECK`.
- SPEC §5: contract `/internal/mqtt-auth` đúng protocol EMQX 5 (full request body,
  HTTP 200 + result, fail-closed, username = `tenant_id:device_id`, password = token);
  thêm `/internal/mqtt-acl` với rule topic per-device + service account.
- ADR: 0003 (RLS hai role) + 0005 (MQTT auth/ACL) tách sang `0003-rls-and-mqtt-auth.md`,
  file ADR tổng còn lại 0001/0002/0004 và pointer.
- ADR-0003 + ADR-0005 chi tiết: `docs/adr/0003-rls-and-mqtt-auth.md`.

### Added
- SPEC §10.1 test plan: 3 layer (unit / integration testcontainers / E2E smoke compose),
  build tag `integration`; acceptance bắt buộc cho RLS + auth/ACL callback.
- Repo skeleton: SPEC.md, GLOSSARY.md, cấu trúc monorepo (api, web, android, ios, deploy).
- Migrations golang-migrate: 0001 init schema, 0002 TimescaleDB hypertable + policies, 0003 RLS.
- Docker Compose: timescale, migrate (one-shot), api, emqx, web.
- CI GitHub Actions: migrate + test + build với service container TimescaleDB.