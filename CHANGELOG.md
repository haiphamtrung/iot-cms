# Changelog

## [Unreleased]

### Added

- **Kick MQTT session khi revoke token (SPEC §4)**: `POST /devices/:id/rotate-token`
  giờ disconnect session đang mở của device qua EMQX 5 management API
  (`DELETE /api/v5/clients/{clientid}?kick_by_clientid=true`) — EMQX chỉ check
  authN lúc CONNECT nên revoke token một mình không giết session cũ.
  Package mới `api/internal/emqx`: list clients `like_username={tenant_id}:{device_id}`
  (lọc exact match — prefix match của EMQX không kick nhầm `{t}:{d}` sang `{t}:{d}2`)
  rồi kick từng clientid. Best-effort: EMQX lỗi/chết chỉ log, response rotate
  không đổi. Env mới `EMQX_API_URL` + `EMQX_API_KEY`/`EMQX_API_SECRET` (Basic
  auth; URL rỗng = tắt kick) — compose + .env.example khai báo key/secret
  dùng chung emqx ↔ api. Test: unit httptest EMQX giả (5 case) + integration
  TestRotateTokenKicksEMQXSession (assert đúng 2 request EMQX; EMQX chết vẫn 200).

- **Ticket auth SSE (SPEC §8)**: `POST /api/v1/alerts/tickets` (JWT) phát hành
  ticket one-time random 256-bit hex, TTL 30s; `GET /alerts/stream` nhận
  `?ticket=` thay header Bearer (web EventSource không set được header) —
  consume ngay, dùng lại/hết hạn → 401. JWT header vẫn là kênh chính cho
  native. Test: unit `TestTicketStoreIssueConsume`, `TestTicketStoreExpired`,
  `TestIssueStreamTicketRouteAuth`, `TestStreamRouteTicketAuth`; integration
  `TestStreamTicketAuth` (xin ticket → stream → nhận alert → reuse 401).
- **Alert offline/online (SPEC §7)**: rule offline qua sentinel
  `metric_key='__offline__'` (migration `0005_alert_rule_kind`: op/threshold
  nullable). Sweeper nền quét mỗi phút: device có telemetry quá cửa sổ 5 phút
  chưa có alert mở → fire; device chưa từng gửi không fire. Engine set
  `resolved_at` khi telemetry trở lại (resolve trong cùng tx RLS với evaluate,
  push SSE). Test: unit `TestOfflineCandidatesSQL`,
  `TestSweeperDefaults`; integration `TestOfflineAlertLifecycle`.
- **Trạng thái device (list + detail)**: `GET /devices` và `GET /devices/:id` trả thêm
  `status` (online|offline|unknown) + `last_seen`. Không thêm cột — derive từ telemetry
  mới nhất (`max(ts)` trong measurements): online nếu trong cửa sổ 5 phút, offline nếu quá,
  unknown nếu chưa gửi. List chạy 2 bước (page ids → LEFT JOIN theo ids) giữ nguyên phân
  trang cũ. Unit `TestDeriveStatus` + integration `TestDeviceStatusDerivation`.

### Fixed
- OpenAPI khớp code (G2 rà soát phase 1): `POST /devices/{id}/rotate-token`
  đổi khai 201 → 200 (code trả `http.StatusOK`); limit `GET /devices` thêm
  `maximum: 200` và limit `GET /devices/{id}/measurements` default 1000 → 100
  (khớp clamp trong code, max 1000 giữ qua maximum).
- SPEC bỏ tham chiếu tới CLI `api/cmd/mkt` KHÔNG tồn tại (G3): thực tế tenant
  v1 tạo trực tiếp bằng SQL/psql; ghi rõ ở §5 (Tenants) và §4.
- Bỏ service `web` khỏi `deploy/docker-compose.yml` (G3): `web/` chỉ có README
  (Phase 3), build context `../web` không có Dockerfile nên `compose up`
  đầy đủ sẽ fail. SPEC §9 ghi chú thêm lại cùng Dockerfile ở Phase 3.

### Added
- api: handler devices dùng chung `parsePathID` — path `{id}` rác (không phải
  số, <= 0, overflow) → 400 thay vì để `id=0` lọt xuống query trả 404 sai ngữ
  nghĩa (phát hiện khi rà soát Phase 1). Test: `TestBadDeviceIDReturns400`.
- Chốt thiết kế auth cho SSE `/api/v1/alerts/stream` (SPEC §8, đã implement — xem mục Added phía trên):
  header `Authorization: Bearer` giữ làm kênh chính cho native (Android
  okhttp-sse, iOS URLSession bytes); thêm ticket ngắn hạn cho web EventSource
  — `POST /api/v1/alerts/stream-ticket` (authed) trả `{ticket, expires_at}`
  (random 256-bit, TTL ~30s, single-use), web dùng `GET
  /alerts/stream?ticket=...`; JWT thật không bao giờ đưa vào query param.
- api: `GET /api/v1/alerts` — lịch sử alert events của tenant (SPEC §7/§8):
  `limit` (mặc định 50, max 200) / `offset`, filter `resolved=true|false`,
  `from`/`to` RFC3339 trên `fired_at`; RLS cô lập tenant qua `withTenant`.
  Test: unit `TestAlertListRouteRegistered`, integration
  `TestListAlertsHistory` (2 tenant, dedupe per-rule, filter resolved,
  phân trang, từ/ngày, input rác → 400, không token → 401).
- api: `openapi.yaml` khai báo 3 paths alerts: `/alerts` (list),
  `/alerts/{id}` (patch ack — 200/404/409), `/alerts/stream` (SSE; ghi chú
  EventSource không set được header nên query-param token chưa hỗ trợ).
- api: unit test `internal/httpapi/devices_test.go` — middleware CRUD devices (SPEC §5): 6 route không token/token hỏng → 401; 4 write route role viewer → 403 (chặn trước khi chạm DB).
- api: integration `TestDeviceCRUDEndToEnd` — full round-trip SPEC §5 Devices: create 201 (token chỉ trả 1 lần, DB lưu hash), get/list cô lập tenant (không leak device tenant khác), patch đổi tên, rotate-token (hash cũ revoked, hash mới active), delete 204 + device_tokens cascade, cross-tenant get/patch → 404.

### Fixed
- E2E smoke test local: `scripts/e2e-smoke.sh` nối vào `make verify`
  (SPEC §9/§10.1) — compose timescale+api+emqx thật, migrations qua helper Go,
  render emqx.conf, seed tenant/device/token, probe webhook secret đúng 200 /
  sai 401, MQTT token đúng allow + token sai refuse, publish 2 metrics qua
  bridge → assert 2 rows measurements; cleanup `compose down -v` ở cuối.
  Logic bám theo `.github/workflows/e2e.yml` (một nguồn, khác môi trường chạy).
- api: ack alert (PATCH `/api/v1/alerts/{id}`) giờ BẤT BIẾN — UPDATE chỉ chạy
  khi `acknowledged_at IS NULL`; ack lại event đã ack → 409 kèm
  `acknowledged_by`/`acknowledged_at` hiện tại thay vì ghi đè dấu vết người
  ack đầu (WHERE cũ `acknowledged_at < now()` luôn đúng nên ack lần 2 ghi đè
  `acknowledged_by`/`acknowledged_at`, comment "idempotent no-op" sai).
- api: `handleAckAlert` kiểm tra lỗi `strconv.ParseInt` tường minh (trước đây
  bỏ qua error rồi mới check `id <= 0`); user đã bị xóa mà JWT còn hạn khi ack
  → FK 23503 map sang 409 thay vì 500.
- api: `Hub.Dropped++` dưới RLock là data race khi nhiều goroutine publish —
  đổi sang `atomic.Int64` + `DroppedCount()`; test race
  `TestHubPublishRace` (100 goroutine publish vào buffer đầy).
- api: `listDevices` query `devices` trực tiếp bằng appDB không SET tenant ctx
  → RLS fail-closed (0 rows) hoặc leak rows tenant khác nếu ctx sót từ pooled
  connection. Giờ đi qua `withTenant` (SPEC §3), cùng pattern `listMeasurements`.
- api: `createDevice` insert `device_tokens` chạy riêng ngoài transaction →
  policy WITH CHECK fail-closed (500 token save failed) và nguy cơ device
  orphan. Gộp device + token insert vào cùng 1 `withTenant` transaction.
- Rà soát verify Phase 1: bịt 3 khoảng lệch SPEC↔code:
  - Route `GET /api/v1/devices/{id}/aggregate` (SPEC §5 + openapi.yaml đã khai
    báo nhưng thiếu): query continuous aggregate `measurements_1h` qua tenant
    ctx (RLS lọc qua bảng cơ sở `measurements`, SPEC §3), enforce cửa sổ
    ≤365 ngày + RFC3339 + `interval` chỉ nhận `1h` (bucket duy nhất của
    CAggregate, v1). Tests: unit `TestParseTimeRange`/`TestAggregateRouteRegistered`,
    integration `TestAggregateEndpoint` (bucket đúng tenant, 401/400/400).
  - `listMeasurements` enforce cửa sổ ≤90 ngày (SPEC §5): `parseTimeRange`
    dùng chung — from/to RFC3339 bắt buộc đúng format, to<from → 400,
    vượt 90 ngày → 400; from rỗng mặc định now-90d. Test
    `TestMeasurementsWindow90` (integration) + `TestParseTimeRange` (unit).
  - `config.FromEnv` đọc đủ env SPEC §9: `JWT_TTL` (Go duration, mặc định
    24h, sai format/âm → lỗi), `PORT` (fallback của HTTP_ADDR, HTTP_ADDR ưu
    tiên), `MQTT_URL` (khai báo; v1 API nhận telemetry qua webhook EMQX nên
    không bắt buộc). Test `internal/config` (defaults/overrides/invalid).
    `.env.example` + `deploy/docker-compose.yml` (service api) bổ sung
    `JWT_TTL` (mặc định 24h) và `MQTT_URL` (mặc định `tcp://emqx:1883`).
    Test `TestEnvExampleMatchesConfigFromEnv` + `TestEnvExampleNoDuplicateKeys`
    chốt contract: mọi env `config.FromEnv` đọc phải có trong `.env.example`
    (trừ exempt có default), không key mồ côi, không trùng key.
- Bịt gap test webhook `/internal/mqtt-ingest` (endpoint + auth secret +
  ghi Postgres đã có từ Phase 1, đối chiếu SPEC §5/§7 đủ): integration
  `TestMqttIngestEndToEnd` thêm 2 subtest — payload dạng object JSON (EMQX
  bridge gửi string; test/curl gửi object) và payload không có metric số →
  200 `{"ingested":0}`; unit `TestParsePayload` thêm case `metric_key` thiếu
  `value` (không hợp lệ format 1, không rơi xuống flat map); e2e.yml thêm
  probe wrong-key assert 401 (chứng minh secret enforce trên api container
  thật, không chỉ probe key đúng 200).
- `TestParsePayload` thêm 2 case: object payload có `metric_key` nhưng thiếu
  `value` (đường object mà handler marshal lại từ RawMessage — khác case
  string path, cùng nil → ACK ingested:0) và non-map JSON body (`[...]`,
  string, số) → nil, không panic.

### Fixed
- **EMQX bridge không gửi query string** (root cause 401, debug run
  49268358645 `got len=0`): webhook bridge 5.x chỉ dùng host/path của `url`,
  `?key=` trong url bridge bị bỏ → secret phải nằm trong **body** JSON field
  `"key"` (nơi EMQX template interpolate được). `emqx.conf.tpl` chuyển secret
  vào body; `handleMqttIngest` decode body trước, nhận key từ query `?key=`
  (probe/curl tay) hoặc body `key`. E2E compose xanh: `rows=2`,
  `E2E PASS: 2 measurements qua EMQX bridge` (run 49269343131).
- **mqtt-auth RLS**: query `device_tokens` trong `/internal/mqtt-auth` bọc
  `withTenant` — fix reject connect đúng token (run ee1d2a0).
- **Alias `iotcms-api`** chuyển từ service `emqx` sang service `api` (EMQX
  resolve alias sai → econnrefused).
- **EMQX bridge secret không interpolate** (E2E run 49265358887): EMQX giữ
  literal `${INGEST_SHARED_SECRET}` trong URL bridge của file `emqx.conf`
  import (secret "thật" dài 125 ký tự = cả chuỗi chứa `${topic}`/`${payload}`)
  → webhook 401 → rows=0 dù probe đúng secret trả 200. FIX: tách
  `deploy/emqx/emqx.conf.tpl` (marker `@@INGEST_SHARED_SECRET@@`), compose
  mount `emqx.conf.rendered`, thêm `deploy/render-emqx-conf.sh` (sed render,
  placeholder MQTT `${topic}`/`${payload}` giữ nguyên). e2e.yml render trước
  `compose up`; `.gitignore` loại file rendered (chứa secret).

### Added
- SSE `GET /api/v1/alerts/stream` — push alert realtime per tenant (Hub in-process, publish sau commit; heartbeat 30s); integration test `TestAlertStreamSSE` (tenant A nhận event, tenant B isolation).

- ACK API cho alert event (SPEC §7): `PATCH /api/v1/alerts/{id}` (admin JWT) set
  `acknowledged_by`/`acknowledged_at` qua tenant ctx RLS — event tenant khác 404,
  ack lại idempotent 200. Integration test fire alert thật qua webhook rồi assert
  row acked trong Postgres.

- Alert engine Phase 2 (SPEC §7): evaluate `alert_rules` sau mỗi batch
  telemetry ingest (vượt ngưỡng op/threshold per-metric, severity,
  dedupe theo `min_interval_seconds`), insert `alert_events`. Eval lỗi
  không fail ingest. E2E chứng minh end-to-end: publish temp=95 qua MQTT
  → EMQX rule engine → webhook → api → row trong `alert_events`.
- Wiring telemetry ingest end-to-end (SPEC §5): `POST /internal/mqtt-ingest`
  — EMQX webhook nhận `{topic, payload}`, parse topic `tenants/{t}/devices/{d}/telemetry`
  (`mqtt.TopicParse`), verify device tồn tại + thuộc tenant qua ownerDB (chống
  topic forge cho device đã xoá), ghi qua `mqtt.Ingest` (transaction tenant ctx).
  Secret shared qua query `?key=` + `INGEST_SHARED_SECRET` (constant-time compare;
  rỗng = tắt) — EMQX 5 HTTP action không gửi được custom header.
- **Payload telemetry đồng bộ SPEC §5**: `mqtt.ParsePayload` giờ nhận cả
  `{"metric_key","value","ts"}` (ts RFC3339 optional) và
  `{"metrics":[{...},{...}]}`, ưu tiên trước flat map `{"k": v}` (v1, giữ
  tương thích ngược). Trả `[]Measurement` thay vì `map[string]float64`;
  item thiếu `metric_key`/`value` hoặc ts sai format bị bỏ qua không fail
  cả batch. `Measurement.TS` + `mqtt.Ingest`: ghi `ts` device gửi nếu có,
  không thì `now()`. Tests: `TestParsePayload` 8 subtest.
- `deploy/emqx/emqx.conf`: rule engine data bridge match
  `tenants/+/devices/+/telemetry` → HTTP POST về API. Compose + `.env.example`
  thêm `INGEST_SHARED_SECRET`.
- `mqtt.Ingest` INSERT thiếu cột `ts` (hypertable không có DEFAULT → CI fail
  lần 1 wiring: "NULL value in column ts violates not-null constraint").
  Giờ ghi `ts = now()` (giờ server — webhook không mang timestamp tin cậy).
- Tests: unit `TestHandleMqttIngestSecret` (secret bắt buộc/sai/tắt) +
  integration `TestMqttIngestEndToEnd` (webhook → assert row trong measurements
  qua tenant ctx; forged device id → 404; cross-tenant device id → 404).

CI tích hợp xanh lần đầu: `make test-integration` pass trên service container
TimescaleDB 2.25.2-pg16 (RLS isolation, fail-closed, privileges, CAggregate
isolation, MQTT auth/ACL callbacks).


### Fixed
- Rà soát toàn bộ Phase 1 — server thật chạy `NewServer(appDB, appDB, ...)`:
  ownerDB == appDB nên login (tra `users` — bảng FORCE RLS, query trước-tenant-ctx)
  fail-closed → 401 mọi request khi chạy bằng role app. Nay `main.go` đọc
  `MIGRATE_DATABASE_URL` (owner, env mới trong config) làm ownerDB; rỗng thì giữ
  hành vi cũ. `docker-compose.yml` service api được thêm env này.
- Rà soát Phase 1: `listMeasurements` query `measurements` trực tiếp bằng appDB
  không qua transaction tenant ctx (sai SPEC §3 — measurements không FORCE nên
  query không ctx trả 0 rows, pooled connection còn có thể leak ctx). Bọc trong
  `withTenant` như các handler khác.
- `deploy/emqx/emqx.conf` thiếu cấu hình authentication/authorization → EMQX mặc
  định cho MỌI client connect + publish topic bất kỳ (bypass device token). Thêm
  HTTP callback `password_based` + ACL sources về `/internal/mqtt-auth` và
  `/internal/mqtt-acl` (SPEC §4/ADR-0005).
- gofmt toàn bộ api (file từng bị thiếu newline cuối; một số import lệch thứ tự).
- ROOT CAUSE CI fail 13/14 (RLS "không hoạt động"): `openPair` đổi credential
  DSN bằng `strings.Replace("user="+…)` — no-op với DSN dạng URL
  (`postgres://user:pass@host/db` trong ci.yml) nên appDB thực chất connect
  bằng OWNER → owner bypass mọi policy kể cả FORCE. Thay bằng
  `replaceCredentials` (parse `net/url`, set `url.UserPassword`; fallback
  key=value; panic nếu không khớp) + assert `SELECT current_user` = `iotcms_app`
  ngay sau khi mở để không bao giờ regress lại âm thầm.
- Test isolation với DB dùng chung: metric_key UUID riêng cho mọi test
  (`iso-…`, `priv-…`, `failclosed-…`, `agg-…`); agg count theo
  `(device_id, metric_key)`.
- Integration test vẫn fail lần 14 trên DB dùng chung: `seedTenant` giờ gắn UUID
  vào name (mọi lần chạy test không đụng unique key tenants/devices/users/tokens,
  bỏ hết ON CONFLICT vì không còn cần); metric_key các test dùng UUID riêng
  (`iso-…`, `priv-…`, `failclosed-…`); fail-closed test lọc
  `metric_key LIKE 'failclosed-%'`; TestRLSContinuousAggregateIsolation dùng
  closure `countAggFor(tenantID, devices...)` — mỗi tenant phải thấy đúng 1
  bucket của device mình khi query view qua InTx.
- Integration test không độc lập với dữ liệu tích luỹ trên DB dùng chung (CI fail
  lần 13): `countMeasurements` giờ lọc theo `metric_key` (TestRLSReadIsolation dùng
  key riêng `iso`); TestRLSFailClosedWithoutTenantCtx query có filter
  `WHERE tenant_id = $1` (fail-closed vẫn trả 0 khi chưa set ctx);
  TestRLSContinuousAggregateIsolation đếm bucket theo từng device thay vì so
  `nA == nB`, và `CALL refresh_continuous_aggregate` cast `$1::timestamptz`
  (Postgres không suy ra type parameter của procedure — lỗi 42P18).
- Integration test seed: `insertMeasurement` thiếu cột `ts` (not-null, CI fail lần
  12); `seedTenant` INSERT thẳng gây `duplicate key "tenants_name_key"` khi các
  test dùng chung một DB (setup `sync.Once`) — chuyển sang `ON CONFLICT ... DO
  UPDATE/NOTHING RETURNING id` cho tenants/devices/device_tokens/users
  (unique của users là `email` toàn cục).
- Migration 0004: Postgres không cho `CREATE POLICY`/`ENABLE ROW LEVEL SECURITY` trên
  continuous aggregate (view — lỗi `"measurements_1h" is not a table`, CI fail lần
  11). Bỏ policy riêng cho view; cách ly theo tenant của view đạt được nhờ policy
  RLS của bảng cơ sở `measurements` (query view đi qua bảng đó). Thêm test
  `TestCaggViewNoRLS` ghi lại hành vi này.
- Test helper `splitStatements`: normalize CRLF rồi bỏ mọi dòng comment `--`
  trước khi exec từng statement — file migration dùng CRLF nên `\r` khiến
  kiểm tra comment fail, comment tiếng Việt lẫn vào chunk làm Postgres báo
  `syntax error at or near "bật"` (CI fail lần 9, 10). Gộp comment trùng lặp
  trong 0004 thành một đoạn.
- Migration 0004: TimescaleDB từ chối `CREATE MATERIALIZED VIEW` trên hypertable
  đã enable RLS ("cannot create continuous aggregate on hypertable with row
  security") — 0002 đã gắn RLS cho measurements nên 0004 giờ tạm
  `DISABLE ROW LEVEL SECURITY` trước khi tạo CAggregate rồi `ENABLE` lại ngay
  sau (CI fail lần 8).
- Integration test với `TEST_DATABASE_URL` (CI service container): setup chung
  một lần cho cả package (`sync.Once`) — trước đây mỗi test tự migrate lại trên
  cùng DB nên fail `relation "tenants" already exists`; 0004 chạy từng statement
  qua `splitStatements` ngoài implicit transaction vì TimescaleDB reject
  `CREATE MATERIALIZED VIEW ... WITH DATA` trong transaction block; không
  `DROP SCHEMA public` trước migrate (TimescaleDB giữ object trong
  `timescaledb_internal`, drop public xong CREATE EXTENSION fail "extension has
  already been loaded with another version").

### Changed
- Migrations (0002/0003) + SPEC §3/§6/§10.1: RLS `measurements` gắn ngay ở 0002
  (chỉ `USING`, không `WITH CHECK`/`FORCE`) — TimescaleDB bản mới bật columnstore
  mặc định và reject `WITH CHECK`/`FORCE` trên hypertable, RLS và columnstore loại
  trừ nhau hai chiều nên **bỏ compression ở v1**. Compensating control:
  `REVOKE UPDATE, DELETE` trên `measurements` cho `iotcms_app`; INSERT cross-tenant
  do Go API chặn ở tầng tenant_id (SPEC §5). Test đổi từ
  `TestRLSWriteCheckRejectsForeignTenant` sang `TestRLSMeasurementsPrivileges`.
- Image TimescaleDB pin `timescale/timescaledb:2.25.2-pg16` (compose + CI +
  testcontainers) thay `latest-pg16`/`2-pg16`.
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
- Migrations: `0002_timescale` tắt columnstore trước khi tạo hypertable
  `measurements` (`SET LOCAL timescaledb.enable_columnstore = off` trong DO block
  có điều kiện kiểm tra GUC tồn tại — arg `columnstore =>` của create_hypertable
  không có ở bản OSS, CI fail lần 5). TimescaleDB 2.19 mặc định bật columnstore
  và columnstore không hỗ trợ RLS (ENABLE/policy WITH CHECK/FORCE đều bị reject;
  CI fail lần 2–4). Workload dòng-nhỏ không cần columnar; RLS measurements giữ
  nguyên USING + WITH CHECK + FORCE đầy đủ. SPEC §3 + 0002 ghi chú.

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