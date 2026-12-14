# ADR-0003: Multi-tenant bằng shared schema + RLS với hai role Postgres

- Status: accepted (2026-12-12, sửa cùng ngày sau review trước khi code)
- Bối cảnh: SaaS nhiều tenant trên shared schema. Cần cô lập đủ mạnh để một bug
  quên filter `tenant_id` không leak dữ liệu giữa tenant.

## Quyết định

1. `tenant_id` trên mọi bảng nghiệp vụ + Postgres RLS. Go API set
   `SET LOCAL app.tenant_id` trong **mọi** transaction có tenant context.
2. Mỗi policy có **cả** `USING` lẫn `WITH CHECK`:
   `tenant_id = current_setting('app.tenant_id', true)::bigint`.
   Chỉ có `USING` thì INSERT không bị chặn (PostgreSQL mặc định `WITH CHECK` = true),
   nên bug INSERT sẽ leak row sang tenant khác.
3. Fail-closed: chưa set `app.tenant_id` ⇒ NULL ⇒ mọi so sánh NULL ⇒ không đọc/ghi được
   gì. Chủ đích: quên set thì fail, không leaks.
4. **Hai role**: `iotcms` = owner, chỉ chạy migrations. `iotcms_app` = role runtime của
   Go API (`DATABASE_URL` lúc chạy), chỉ có quyền DML. `FORCE ROW LEVEL SECURITY` bật
   trên mọi bảng; nếu runtime dùng cùng role owner thì FORCE vô nghĩa và migrations
   tự chặn chính mình.
5. Continuous aggregate `measurements_1h` **không có policy riêng** — Postgres từ chối
   `CREATE POLICY`/`ENABLE ROW LEVEL SECURITY` trên view ("is not a table"). Query view
   đi qua bảng cơ sở `measurements` nên bị lọc theo `tenant_id` bởi policy
   `tenant_isolation_measurements` của bảng đó. Migration 0004 tạm tắt RLS trên
   `measurements` khi CREATE MATERIALIZED VIEW (TimescaleDB từ chối CAggregate trên
   hypertable có RLS) rồi bật lại ngay sau.

## Lý do

Volume nhỏ (~1.000 device, ~120k rows/ngày) nên database-per-tenant hay schema-per-tenant
đều là chi phí vận hành không đáng. Shared schema + RLS cô lập ở tầng DB, một lớp bảo vệ
độc lập với code app.

## Hệ quả

- Cần test riêng case "quên set `app.tenant_id` ⇒ không đọc được gì" (SPEC §10).
- Mọi query mới phải đi qua transaction có tenant context; code path nền (MQTT ingest,
  alert engine) cũng phải set context rõ ràng — không có "default tenant".
- CI và compose phải cấu hình `MIGRATE_DATABASE_URL` (owner) khác `DATABASE_URL` (app role).
- Password của `iotcms_app` do env `APP_DB_PASSWORD` cung cấp, không hardcode trong
  migration khi deploy thật (migration chỉ tạo role nếu chưa tồn tại).

---

# ADR-0005: Xác thực và phân quyền MQTT qua HTTP callback

- Status: accepted (2026-12-12)
- Bối cảnh: device token do Go API phát hành/rotate động; broker không được lưu token.
  Ngoài authN, device đã auth còn có thể subscribe topic tenant khác bằng wildcard.

## Quyết định

- **authN**: `POST /internal/mqtt-auth`, theo protocol EMQX 5 (HTTP 200 + `{"result": "allow"|"deny"}`,
  không dùng 4xx để biểu thị deny). Timeout 5s, fail-closed.
- **Định danh device**: `username = {tenant_id}:{device_id}`, `password` = token plaintext.
  Go API tra `device_tokens.token_hash` (SHA-256, `revoked_at IS NULL`) join `devices`,
  kiểm tra cả `id` và `tenant_id` khớp username. `clientid` không dùng để xác thực.
- **authZ**: `POST /internal/mqtt-acl`. Device chỉ publish
  `tenants/{t}/devices/{d}/telemetry`, chỉ subscribe `.../cmd` và `.../cmd/ack`.
  Go API dùng service account riêng cho topic `+`.

## Lý do

Go API là nguồn thật duy nhất về token ⇒ không bao giờ lệch giữa DB và broker
(lý do của ADR-0001). Tách authN/authZ thành hai callback theo đúng model EMQX 5 thay vì
cố nhét ACL vào auth — một callback mỗi trách nhiệm, test độc lập được.

## Hệ quả

- Hai endpoint nội bộ này phải nằm **sau** network Docker Compose, không expose public.
- ACL deny không tự ngắt kết nối đang mở; revoke token cần disconnect session qua
  EMQX HTTP API (Phase 2).
- ACL phải tra cứu mỗi publish/subscribe ⇒ Go API cần cache rule/topic pattern, không
  query DB mỗi message.