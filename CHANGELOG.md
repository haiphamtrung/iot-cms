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
- Integration test (SPEC §10.1): hỗ trợ env `TEST_DATABASE_URL` — DSN owner có sẵn
  (CI service container) thì dùng thẳng không cần Docker; không có env thì falls back
  testcontainers. Tách `setupFromExistingDSN` + `openPair` dùng chung.
- CI `ci.yml`: `go-version-file: api/go.mod` (trước đây lệch 1.22 vs go.mod 1.26);
  thêm env `TEST_DATABASE_URL` để integration test chạy thẳng trên service container
  TimescaleDB.
- Migrations: tách continuous aggregate `measurements_1h` + policy + RLS view sang
  `0004_cagg` (0002 trước đây fail trên CI: TimescaleDB không cho
  `CREATE MATERIALIZED VIEW ... WITH DATA` trong transaction block của golang-migrate).
  SPEC §6 ghi nhận.
- Migrations: `measurements` (hypertable, columnstore mặc định TimescaleDB 2.19)
  không hỗ trợ `WITH CHECK` trong policy lẫn `FORCE ROW LEVEL SECURITY` — CI fail
  lần 2 & 3 vì lý do này. Policy measurements giờ chỉ USING (đường ghi đi qua
  MQTT ingest, topic đã ràng buộc tenant/device ở lớp ACL). Runtime dùng role
  `iotcms_app` không phải owner nên RLS vẫn áp đầy đủ. SPEC §3 cập nhật.

### Added
- Phase 1 API (`api/`):
  - `internal/config`: đọc `DATABASE_URL`, `JWT_SECRET` (>=16 bytes), `HTTP_ADDR`, `JWT_TTL`.
  - `internal/db`: `Open` + `InTx` set `app.tenant_id` trong transaction (RLS tenant context).
  - `internal/auth`: JWT HS256 stdlib-only (`SignJWT`/`VerifyJWT`), hash device token SHA-256,
    parse username `tenant_id:device_id`.
  - `internal/httpapi`: `POST /auth/login` (JWT admin/viewer); device CRUD + rotate-token
    (admin only); `GET /devices/{id}/measurements` filter metric_key/from/to/limit;
    middleware authN/authZ; callback `POST /internal/mqtt-auth` + `POST /internal/mqtt-acl`
    (HTTP 200 + result, fail-closed) đúng EMQX 5 contract.
  - `internal/mqtt`: `Ingest` helper parse topic `tenants/{t}/devices/{d}/telemetry`
    + payload JSON, ghi measurements qua tenant ctx.
  - `cmd/server/main.go`: wire config → db → httpapi routes.
- Tests: unit `auth/jwt_test.go`, `httpapi/mqtt_test.go` (17 case ACL), `mqtt/ingest_test.go`;
  integration `internal/integration/rls_integration_test.go` (build tag `integration`,
  testcontainers TimescaleDB): cô lập đọc/ghi cross-tenant, fail-closed không set tenant ctx,
  isolation `measurements_1h`, httptest cho cả `/internal/mqtt-auth` và `/internal/mqtt-acl`
  với DB thật. Cần Docker daemon — máy dev hiện không có, CI chạy.
- Makefile: target `test-integration`; `verify` giờ gồm cả integration.
- SPEC §10.1 test plan: 3 layer (unit / integration testcontainers / E2E smoke compose),
  build tag `integration`; acceptance bắt buộc cho RLS + auth/ACL callback.
- Repo skeleton: SPEC.md, GLOSSARY.md, cấu trúc monorepo (api, web, android, ios, deploy).
- Migrations golang-migrate: 0001 init schema, 0002 TimescaleDB hypertable + policies, 0003 RLS.
- Docker Compose: timescale, migrate (one-shot), api, emqx, web.
- CI GitHub Actions: migrate + test + build với service container TimescaleDB.