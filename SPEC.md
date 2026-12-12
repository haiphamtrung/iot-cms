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
- RLS: mọi request có tenant context set `SET LOCAL app.tenant_id` trong transaction; policy
  `USING (tenant_id = current_setting('app.tenant_id')::bigint)`.
- API style: REST + OpenAPI-first (`api/openapi/openapi.yaml` là contract; client 3 frontend sinh từ đó).

## 4. AuthN/AuthZ

- User: JWT (HS256, secret từ env `JWT_SECRET`). Claims: `sub` (user id), `tenant_id`, `role` (`admin` | `viewer`).
  - `admin`: toàn quyền trong tenant. `viewer`: chỉ đọc.
- Tenant tạo bằng tay (CLI/DB); không có self-signup ở v1. Cột `device_limit` trên tenants (chưa enforce ở v1, chuẩn bị cho billing).
- Device: token riêng, phát hành khi tạo device (hiển thị đúng 1 lần) hoặc rotate.
  - Lưu SHA-256 hash, không lưu plaintext.
  - MQTT auth: EMQX gọi `POST /internal/mqtt-auth` (nội bộ) → Go API verify token → cho phép/deny.

## 5. API (Phase 1)

Base `/api/v1`. Auth bằng `Authorization: Bearer <JWT>` trừ ghi chú khác.

### Auth
- `POST /auth/login` {email, password} → {token, expires_at}. Không giới hạn attempt ở v1 (rate limit sau).

### Tenants (admin)
- `POST /tenants` {name, device_limit} → tenant (chỉ super-admin CLI tạo tenant thực tế; endpoint này admin của tenant cha không tồn tại ở v1 — để dành).
  Thực tế v1: tenant tạo bằng CLI `api/cmd/mkt` (migration seed), endpoint CRUD tenant KHÔNG expose. Ghi rõ: SPEC §4.

### Devices
- `GET /devices?limit=&offset=` — list, chỉ devices của tenant hiện tại.
- `POST /devices` {name} → {id, name, token} — token chỉ trả 1 lần (admin).
- `GET /devices/:id` — detail + trạng thái online/offline (Phase 2 có; v1 trả cơ bản).
- `PATCH /devices/:id` {name} (admin).
- `DELETE /devices/:id` (admin).
- `POST /devices/:id/rotate-token` → {token} (admin, token mới trả 1 lần).

### Telemetry (device)
- Device KHÔNG gọi REST để gửi telemetry. Device publish MQTT:
  - Topic: `tenants/{tenant_id}/devices/{device_id}/telemetry`
  - Payload: `{"metric_key":"temp","value":27.5,"ts":"<RFC3339, optional>"}` (mảng nhiều metrics: `{"metrics":[...]}`).
  - Auth: username = device token (hoặc clientid), EMQX gọi auth callback về API.
- Query qua REST:
  - `GET /devices/:id/measurements?metric_key=&from=&to=&limit=` — raw (≤90 ngày).
  - `GET /devices/:id/aggregate?metric_key=&from=&to=&interval=1h` — continuous aggregate (≤365 ngày).

### Internal (không expose ra ngoài compose network)
- `POST /internal/mqtt-auth` — EMQX HTTP auth. Body: {clientid, username, password}. Response: {result: allow|deny}.

## 6. Schema (migrations, golang-migrate)

- `0001_init`: `tenants`, `users`, `devices`, `device_tokens` (hash), `alert_rules`, `alert_events`.
- `0002_timescale`: extension timescaledb, hypertable `measurements`
  - cột: `tenant_id, device_id, ts, metric_key, value, received_at`
  - chunk interval 7 ngày; index `(tenant_id, device_id, metric_key, ts DESC)`
  - compression sau 7 ngày, segmentby `tenant_id, device_id`, orderby `ts DESC`
  - retention 90 ngày (raw)
  - continuous aggregate `measurements_1h` (avg/min/max/count), refresh policy, retention 365 ngày
- `0003_rls`: enable RLS + policy `tenant_id` cho mọi bảng có tenant_id.
- Mỗi migration có cặp up/down.

## 7. Alerting (Phase 2, schema có sẵn từ Phase 1)

- `alert_rules`: threshold per-metric (op >/>=/</<=), severity info/warn/critical, `min_interval_seconds` mặc định 900 chống spam, `device_id` NULL = áp mọi device.
- `alert_events`: fire/resolve/ack; alert offline/online dùng cùng bảng (rule kind `offline`).
- Alert engine: consume MQTT telemetry → evaluate rules in-memory (reload khi rules đổi) → insert event + push + SSE.

## 8. Realtime & push (Phase 2–4)

- SSE: `GET /sse/alerts` — stream alert per tenant cho web.
- Mobile push: FCM + APNs từ Go (Phase 4).

## 9. Vận hành

- Deploy: Docker Compose (prod + staging cùng hình). Services: timescale, migrate (one-shot), api, emqx, web.
  - Thứ tự: timescale healthy → migrate up → api → emqx → web.
- CI: GitHub Actions, service container `timescale/timescaledb`, chạy migrate + test + build.
- Env config: `DATABASE_URL`, `JWT_SECRET`, `MQTT_URL`, `HTTP_ADDR`, `PORT`. Secret không commit; `.env.example` có sẵn.
- Verify: `make verify` chạy integration test với DB thật (testcontainers/CI service) + smoke test end-to-end.

## 10. Nghĩa vụ kiểm chứng (verify)

Mọi thay đổi hành vi API/schema phải:
1. Update SPEC.md + GLOSSARY.md nếu chạm thuật ngữ.
2. Test tự động (unit/integration) cover case mới.
3. Chạy `make test` + `make verify` xanh.
4. CHANGELOG.md mục [Unreleased] trước khi commit; commit → tag khi release.

Quy ước commit/tag: `git -c user.email=... -c user.name=...`, tag semver `vX.Y.Z`.