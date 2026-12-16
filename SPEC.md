# iot-cms SPEC

IoT CMS SaaS: quản lý thiết bị, thu thập telemetry qua MQTT, lưu TimescaleDB,
dashboard web + mobile (Android/iOS), alerting.

Trạng thái: SPEC là nguồn sự thật về hành vi. Code phải khớp SPEC; SPEC đổi trước khi code đổi.

## 1. Phạm vi & giả định

- Scale mục tiêu: ~1.000 device, ~5.000 measurements/giờ (~120k rows/ngày, ~44M/năm).
- Multi-tenant SaaS: shared schema, cô lập bằng `tenant_id` + Postgres RLS.
- Frontend: React web (admin surface đầy đủ), Android + iOS (xem devices/alerts, ack, gửi command cơ bản).
- Broker: EMQX 5. Xác thực device: HTTP auth callback về Go API (không lưu token trong broker).

## 2. Roadmap

- **Phase 1 (repo này, tag v0.1.0)**: Go API skeleton + schema/RLS + tenant/device CRUD + device token + MQTT telemetry ingest → TimescaleDB.
- Phase 2: alert engine (threshold + offline/online), alert history API.
- Phase 3: React web + OpenAPI codegen.
- Phase 4: Android + iOS + FCM/APNs push.

## 3. Kiến trúc

- Single Postgres instance, extension TimescaleDB. `measurements` là hypertable (chunk 7 ngày);
  các bảng quan hệ khác là bảng thường.
- Go API một tiến trình: HTTP server (Gin/chi) + MQTT client + (Phase 2) alert engine.
- RLS: mọi request có tenant context set `SET LOCAL app.tenant_id` trong transaction.
  Policy `tenant_id = current_setting('app.tenant_id', true)::bigint`; các bảng thường
  có cả `USING` và `WITH CHECK` — thiếu `WITH CHECK` thì INSERT không bị chặn.
  Fail-closed: chưa set → NULL → không row nào đọc/ghi được.
  **Ngoại lệ `measurements` (hypertable)**: policy chỉ `USING`, không `WITH CHECK`,
  không `FORCE` — image TimescaleDB bản mới bật columnstore mặc định và TimescaleDB
  reject `WITH CHECK`/`FORCE` trên hypertable columnstore ("operation not supported
  on hypertables that have columnstore enabled"); ngược lại bật RLS rồi thì không
  nén được (`SET compress` → "columnstore cannot be used on table with row
  security"). Hệ quả: (1) INSERT cross-tenant không bị DB chặn bằng `WITH CHECK` →
  Go API bắt buộc lấy `tenant_id` từ device registry (verify token
  `{tenant_id}:{device_id}`) rồi mới INSERT (SPEC §5), không tin payload MQTT;
  (2) app role bị `REVOKE UPDATE, DELETE` trên `measurements` (chỉ SELECT/INSERT);
  (3) không bật compression ở v1 — với ~5.000 measurements/giờ RLS-full quan trọng
  hơn nén tự động.
- Hai role Postgres: `iotcms` = owner, chỉ chạy migrations; `iotcms_app` = role runtime của
  Go API (`DATABASE_URL` lúc chạy). `FORCE ROW LEVEL SECURITY` bật trên các bảng
  thường (không áp cho `measurements` — xem ngoại lệ trên) nên role runtime phải
  khác owner. Continuous aggregate `measurements_1h` KHÔNG có policy riêng
  (Postgres không cho `CREATE POLICY`/`ENABLE ROW LEVEL SECURITY` trên view —
  "is not a table"); query view đi qua bảng cơ sở `measurements` nên bị lọc
  theo `tenant_id` bởi policy `tenant_isolation_measurements` của bảng đó.
- API style: REST + OpenAPI-first (`api/openapi/openapi.yaml` là contract; client 3 frontend sinh từ đó).

## 4. AuthN/AuthZ

- User: JWT (HS256, secret từ env `JWT_SECRET`). Claims: `sub` (user id), `tenant_id`, `role` (`admin` | `viewer`).
  - `admin`: toàn quyền trong tenant. `viewer`: chỉ đọc.
- Tenant tạo bằng tay (SQL/psql, migration seed); không có self-signup ở v1. Cột `device_limit` trên tenants (chưa enforce ở v1, chuẩn bị cho billing).
- Device: token riêng, phát hành khi tạo device (hiển thị đúng 1 lần) hoặc rotate.
  - Lưu SHA-256 hash, không lưu plaintext.
  - MQTT authN: EMQX gọi `POST /internal/mqtt-auth` (nội bộ) → Go API verify token → allow/deny.
  - MQTT authZ (ACL): EMQX gọi `POST /internal/mqtt-acl` (nội bộ) → Go API chặn device
    publish/subscribe ngoài topic của chính nó. Chi tiết contract: SPEC §5.
  - Revoke/rotate token: kick luôn MQTT session đang mở qua EMQX 5 management API
    (`DELETE /api/v5/clients/{clientid}?kick_by_clientid=true`) — EMQX chỉ check authN
    lúc CONNECT, session cũ sống tới reconnect. Kick theo username convention
    `{tenant_id}:{device_id}` (clientid device có thể tùy ý): list clients
    `like_username` rồi kick từng kết quả exact match. Best-effort: EMQX lỗi/chết
    chỉ log, không fail request (token đã rotate; device sai credentials ở CONNECT
    kế tiếp). Bật qua env `EMQX_API_URL` + `EMQX_API_KEY`/`EMQX_API_SECRET`
    (Basic auth; rỗng URL = tắt kick).

## 5. API (Phase 1)

Base `/api/v1`. Auth bằng `Authorization: Bearer <JWT>` trừ ghi chú khác.

### Auth
- `POST /auth/login` {email, password} → {token, expires_at}. Không giới hạn attempt ở v1 (rate limit sau).

### Tenants (admin)
- `POST /tenants` {name, device_limit} → tenant (chỉ super-admin CLI tạo tenant thực tế; endpoint này admin của tenant cha không tồn tại ở v1 — để dành).
  Thực tế v1: tenant tạo trực tiếp bằng SQL (psql/migration seed), endpoint CRUD tenant KHÔNG expose. Ghi rõ: SPEC §4.

### Devices
- `GET /devices?limit=&offset=` — list, chỉ devices của tenant hiện tại. Mỗi phần tử kèm `status` + `last_seen`.
- `POST /devices` {name} → {id, name, token} — token chỉ trả 1 lần (admin).
- `GET /devices/:id` — detail + trạng thái device. `status` ∈ online|offline|unknown derive từ telemetry
  mới nhất (`max(ts)` trong measurements) — không lưu cột riêng: online nếu `last_seen` trong cửa sổ 5 phút,
  offline nếu quá, unknown nếu chưa từng gửi telemetry. Phase 2 rule offline sẽ có cửa sổ per-rule riêng.
- `PATCH /devices/:id` {name} (admin).
- `DELETE /devices/:id` (admin).
- `POST /devices/:id/rotate-token` → {token} (admin, token mới trả 1 lần). Hash cũ
  set `revoked_at`; session MQTT đang mở của device bị kick qua EMQX API (SPEC §4,
  best-effort — lỗi kick không ảnh hưởng response).

### Telemetry (device)
- Device KHÔNG gọi REST để gửi telemetry. Device publish MQTT:
  - Topic: `tenants/{tenant_id}/devices/{device_id}/telemetry`
  - Payload: `{"metric_key":"temp","value":27.5,"ts":"<RFC3339, optional>"}` (mảng nhiều metrics: `{"metrics":[...]}`).
  - Auth: username = device token (hoặc clientid), EMQX gọi auth callback về API.
- Query qua REST:
  - `GET /devices/:id/measurements?metric_key=&from=&to=&limit=` — raw (≤90 ngày).
  - `GET /devices/:id/aggregate?metric_key=&from=&to=&interval=1h` — continuous aggregate (≤365 ngày;
    v1 chỉ nhận `interval=1h` — bucket duy nhất của `measurements_1h`; from/to RFC3339,
    vượt cửa sổ → 400). Raw measurements cũng enforce: from/to vượt 90 ngày → 400.

### Internal (không expose ra ngoài compose network)

Endpoint cho EMQX 5 HTTP authentication/authorization. Chỉ nằm trong network Docker Compose;
không publish port, không qua reverse proxy public.

`POST /internal/mqtt-auth` — xác thực device.

Request do EMQX 5 gửi (`Content-Type: application/json`, header `Accept: application/json`):

```json
{
  "clientid": "dev-123",
  "username": "7:42",
  "password": "<device token plaintext>",
  "peerhost": "203.0.113.10",
  "proto_name": "mqtt",
  "proto_ver": 4,
  "keepalive": 60,
  "clean_start": true
}
```

Quy ước định danh device:
- `username` = `{tenant_id}:{device_id}`.
- `password` = device token plaintext.
- Go API: parse `username`, tra `device_tokens.token_hash = SHA-256(password)` với
  `revoked_at IS NULL`, join `devices` kiểm tra `devices.id` và `devices.tenant_id` khớp
  username. Rotate token → set `revoked_at` cho hash cũ, device phải reconnect bằng token mới.
- `clientid` không dùng để xác thực (chỉ log), vì device có thể đặt clientid tùy ý.

Response: HTTP 200 + `{"result": "allow"}` hoặc `{"result": "deny"}`. Không dùng 4xx để
biểu thị deny. Timeout mặc định của EMQX 5 là 5s, **fail-closed** (API không trả / lỗi
⇒ deny). Go API phải trả lời nhanh, cache tra cứu token nếu cần.

`POST /internal/mqtt-acl` — phân quyền topic. Cùng format request của EMQX authorization
(`clientid`, `username`, `topic`, `action`, `payload` khi publish) và response
`{"result": "allow"|"deny"|"stop"}`.

Rule phân quyền:
- Device (`username = {t}:{d}`): chỉ `publish` vào `tenants/{t}/devices/{d}/telemetry`;
  chỉ `subscribe` `tenants/{t}/devices/{d}/cmd` và `tenants/{t}/devices/{d}/cmd/ack`.
  Không cho subscribe/publish ra ngoài các topic đó (chống device đọc topic tenant khác
  bằng wildcard).
- Service account Go API (username khác, ví dụ `svc:{tenant_id}`): publish `tenants/{t}/devices/+/cmd`,
  subscribe `tenants/{t}/devices/+/cmd/ack`.
- ACL deny không tự động invalidate kết nối đang mở; revoke/rotate token thì server
  disconnect session qua EMQX 5 management API (đã implement — chi tiết SPEC §4,
  best-effort: EMQX lỗi chỉ log).

Topic telemetry: `tenants/{tenant_id}/devices/{device_id}/telemetry`.
Topic command: `tenants/{tenant_id}/devices/{device_id}/cmd` (API → device),
ack: `tenants/{tenant_id}/devices/{device_id}/cmd/ack` (device → API).

## 6. Schema (migrations, golang-migrate)

- `0001_init`: `tenants`, `users`, `devices`, `device_tokens` (hash), `alert_rules`, `alert_events`.
- `0002_timescale`: extension timescaledb, hypertable `measurements`
  - cột: `tenant_id, device_id, ts, metric_key, value, received_at`
  - chunk interval 7 ngày; index `(tenant_id, device_id, metric_key, ts DESC)`
  - retention 90 ngày (raw)
  - RLS + policy `tenant_isolation_measurements` (chỉ `USING`) gắn NGAY sau
    `create_hypertable` (TimescaleDB từ chối create_hypertable trên bảng đã
    ENABLE RLS nên không thể đợi 0003)
  - KHÔNG bật compression/columnstore ở v1 — RLS và columnstore loại trừ nhau
    hai chiều trên TimescaleDB bản mới (chi tiết ở §3)
  - continuous aggregate `measurements_1h` (avg/min/max/count), refresh policy,
    retention 365 ngày — tạo ở `0004_cagg` (không cho `CREATE MATERIALIZED VIEW
    ... WITH DATA` trong transaction block)
- `0003_rls`: tạo role `iotcms_app`, grant quyền DML cho role này,
  `REVOKE UPDATE, DELETE` trên `measurements` (chỉ SELECT/INSERT; INSERT
  cross-tenant do Go API chặn ở tầng tenant_id — §3, §5), enable RLS + policy
  `tenant_id` (USING + WITH CHECK) cho các bảng thường có tenant_id, bật FORCE
  ROW LEVEL SECURITY trên các bảng thường. `measurements` không FORCE, không
  WITH CHECK (xem §3).
- `0004_cagg`: continuous aggregate `measurements_1h` + policies. Tách khỏi 0002
  vì golang-migrate chạy mỗi file trong 1 transaction mà TimescaleDB không cho
  `CREATE MATERIALIZED VIEW ... WITH DATA` trong transaction block. View không
  thể gắn RLS trực tiếp ("is not a table") nên dựa vào policy RLS của bảng cơ
  sở `measurements`; migration tạm `DISABLE` rồi `ENABLE` lại RLS trên
  `measurements` quanh câu CREATE MATERIALIZED VIEW (TimescaleDB từ chối tạo
  CAggregate trên hypertable đã enable RLS).
- `0005_alert_rule_kind`: cho phép rule offline — `alert_rules.op` và
  `threshold` đổi `NOT NULL` → nullable (rule offline không có phép so sánh
  giá trị), kèm COMMENT. Down: xoá rule `__offline__` rồi SET NOT NULL lại.
- Image TimescaleDB cố định: `timescale/timescaledb:2.25.2-pg16` (pinned, không
  `latest`) — hành vi mặc định columnstore của image đổi theo version, phải chốt tag.
- Mỗi migration có cặp up/down.

## 7. Alerting (Phase 2, schema có sẵn từ Phase 1)

- `alert_rules`: threshold per-metric (op >/>=/</<=), severity info/warn/critical, `min_interval_seconds` mặc định 900 chống spam, `device_id` NULL = áp mọi device.
- `alert_events`: fire/resolve/ack; alert offline dùng cùng bảng.
- Alert engine: consume MQTT telemetry → evaluate rules in-memory (reload khi rules đổi) → insert event + push + SSE.
- **Rule offline (đã implement)**: không dùng cột `kind` — rule offline là row
  `alert_rules` với sentinel `metric_key = '__offline__'` (op/threshold NULL,
  migration 0005). Event offline ghi `metric_key='__offline__', value=0,
  threshold=0`.
  - **Sweeper** (`internal/alert/sweeper.go`, goroutine nền trong main): mỗi
    phút quét các tenant có rule offline enabled; device có `max(ts)` telemetry
    quá cửa sổ 5 phút (`OfflineWindow` — cùng cửa sổ derive status) và chưa có
    event mở thì fire. Device chưa từng gửi telemetry không bị coi offline
    (`max(ts)` NULL). Dedupe qua event `resolved_at IS NULL` (cùng cơ chế với
    engine threshold).
  - **Resolve**: mỗi lần telemetry đến (`Engine.Evaluate` trong cùng tx RLS),
    các event offline đang mở của device đó được set `resolved_at = now()`
    (= online trở lại) và push SSE như event fire mới.
  - Test: unit `TestOfflineCandidatesSQL`/`TestSweeperDefaults` (assert bất biến
    SQL + cấu hình), integration `TestOfflineAlertLifecycle` (offline → fire →
    dedupe → telemetry trở lại → resolved; device chưa từng gửi không fire).

## 8. Realtime & push (Phase 2–4)

- SSE: `GET /api/v1/alerts/stream` — stream alert per tenant cho web (JWT auth; implementation dùng route này thay `/sse/alerts` như thiết kế ban đầu).
  - Auth SSE (đã implement): header `Authorization: Bearer` vẫn
    là kênh chính (Android okhttp-sse, iOS URLSession bytes — set header OK).
    Ticket ngắn hạn cho web EventSource (không set được header):
    `POST /api/v1/alerts/tickets` (JWT) trả `{ticket, expires_at}` —
    random 256-bit, TTL 30s, single-use; web dùng `GET /alerts/stream?ticket=...`
    để EventSource native chạy. Server consume ticket map sang claims rồi subscribe Hub.
    Query-param JWT thật KHÔNG được hỗ trợ (lọt access log/Referer); ticket lọt
    log cũng vô hại vì hết hạn + dùng 1 lần. Mỗi lần reconnect web xin ticket mới.
- Mobile push: FCM + APNs từ Go (Phase 4).

## 9. Vận hành

- Deploy: Docker Compose (prod + staging cùng hình). Services: timescale, migrate (one-shot), api, emqx (web chỉ có khi Phase 3 scaffold `web/` — xem ghi chú bên dưới).
  - Thứ tự: timescale healthy → migrate up → api → emqx → web (nếu có).
  - Ghi chú: service `web` đã bị loại khỏi `deploy/docker-compose.yml` vì `web/` chỉ có README (Phase 3 mới có code); Phase 3 thêm lại cùng Dockerfile.
- CI: GitHub Actions, service container `timescale/timescaledb`, chạy migrate + test + build.
- Env config: `DATABASE_URL` (dùng role `iotcms_app`), `MIGRATE_DATABASE_URL` (role `iotcms`
  owner, cho service migrate), `JWT_SECRET`, `APP_DB_PASSWORD`, `MQTT_URL`, `HTTP_ADDR`, `PORT`,
  `JWT_TTL` (Go duration, mặc định 24h), `INGEST_SHARED_SECRET`, `EMQX_API_URL` +
  `EMQX_API_KEY`/`EMQX_API_SECRET` (kick session khi revoke token, SPEC §4/§9).
  `HTTP_ADDR` ưu tiên `PORT` (mặc định `:8080`). `MQTT_URL` là khai báo — v1 Go API
  không connect MQTT trực tiếp (nhận telemetry qua webhook EMQX `/internal/mqtt-ingest`).
  Secret không commit. Template env là `.env.example` ở repo root — docker compose chạy
  từ `deploy/` nên phải copy trước khi up: `cp .env.example deploy/.env` rồi điền secrets
  (bỏ sót bước này, compose up với `${VAR}` rỗng → api fail boot hoặc chạy sai cấu hình).
- Verify: `make verify` chạy integration test với DB thật (testcontainers/CI service) + smoke test end-to-end.

## 10. Nghĩa vụ kiểm chứng (verify)

Mọi thay đổi hành vi API/schema phải:
1. Update SPEC.md + GLOSSARY.md nếu chạm thuật ngữ.
2. Test tự động cover case mới (bảng layer bên dưới).
3. Chạy `make test` + `make verify` xanh.
4. CHANGELOG.md mục [Unreleased] trước khi commit; commit → tag khi release.

Quy ước commit/tag: `git -c user.email=... -c user.name=...`, tag semver `vX.Y.Z`.

### 10.1 Test plan

| Layer | Nội dung | Cách chạy | Khi nào |
|---|---|---|---|
| Unit | Logic không cần DB: parse username `{t}:{d}`, match topic pattern, JWT sign/verify | `go test ./...` (mặc định, không cần tag) | CI mọi push, `make test` |
| Integration | RLS + `/internal/mqtt-auth` + `/internal/mqtt-acl` + repo queries | `go test -tags integration ./...` với **testcontainers** TimescaleDB (hoặc CI service container) | CI + `make verify` |
| E2E smoke | Compose đầy đủ (EMQX wiring thật): connect token đúng/sai, publish đúng/sai topic, webhook secret đúng/sai | `scripts/e2e-smoke.sh` qua `make verify` | local/staging + `make verify` (CI chạy bản tương đương trong e2e.yml) |

- Test RLS **phải** dùng Postgres thật + role `iotcms_app`; không mock DB vì RLS là hành vi
  của Postgres. Case bắt buộc: cô lập đọc theo tenant (`measurements` và các bảng
  thường), app role không có quyền UPDATE/DELETE trên `measurements` (compensating
  control cho thiếu `WITH CHECK` — §3), **quên set `app.tenant_id` ⇒ fail-closed**,
  `measurements_1h` chỉ thấy bucket tenant mình, callback `/internal/mqtt-auth` +
  `/internal/mqtt-acl`.
- Test callback dùng `httptest`: gửi đúng body EMQX 5 theo SPEC §5, assert 200 +
  `{"result": "allow"|"deny"}`; DB phía sau vẫn là Postgres testcontainers (không mock).
- Build tag `integration` cho test cần container, để `make test` (unit thuần) chạy nhanh
  không cần Docker.
- Nguồn DB của integration test: env `TEST_DATABASE_URL` (DSN owner, ví dụ service container
  CI) đặt sẵn → dùng thẳng, không cần Docker; không có env → testcontainers TimescaleDB.
  Test tự chạy migrations + đặt password role `iotcms_app` trong cả hai nhánh.