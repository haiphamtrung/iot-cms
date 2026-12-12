# ADR-0001: Broker MQTT chọn EMQX
- Status: accepted (2026-12-12)
- Bối cảnh: cần broker cho ~1.000 device; device token do Go API phát hành/rotate động.
- Quyết định: EMQX 5, xác thực device bằng HTTP auth callback về Go API `/internal/mqtt-auth`.
- Lý do: Mosquitto quản lý password tĩnh (file + SIGHUP) dễ lệch với DB khi rotate token;
  EMQX để Go API là nguồn thật, không bao giờ lệch. Hiệu năng không phải tiêu chí ở volume này.
- Hệ quả: EMQX nặng tài nguyên hơn Mosquitto — chấp nhận trên 1 server Docker Compose.

# ADR-0002: Migration tool chọn golang-migrate
- Status: accepted (2026-12-12)
- Bối cảnh: schema có TimescaleDB functions (create_hypertable, policies) — declarative diff engine khó hiểu đúng.
- Quyết định: golang-migrate, file SQL up/down đánh số, viết tay.
- Lý do: migration thưa (vài lần/năm), SQL tay kiểm soát được, đơn giản trong CI/compose. Atlas chỉ đáng khi schema đổi liên tục.

# ADR-0003: Multi-tenant bằng shared schema + RLS
- Status: accepted (2026-12-12)
- Quyết định: `tenant_id` trên mọi bảng nghiệp vụ + Postgres RLS (`SET LOCAL app.tenant_id`).
- Lý do: volume nhỏ, cô lập đủ mạnh ở tầng DB, tránh chi phí vận hành của database-per-tenant.

# ADR-0004: OpenAPI-first
- Status: accepted (2026-12-12)
- Quyết định: `api/openapi/openapi.yaml` là contract; client web/Android/iOS sinh từ spec.