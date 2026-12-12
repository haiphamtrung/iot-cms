# ADR-0001: Broker MQTT chọn EMQX

- Status: accepted (2026-12-12)
- Bối cảnh: cần broker cho ~1.000 device; device token do Go API phát hành/rotate động.
- Quyết định: EMQX 5. Chi tiết xác thực + phân quyền: ADR-0005.
- Lý do: Mosquitto quản lý password tĩnh (file + SIGHUP) dễ lệch với DB khi rotate token;
  EMQX để Go API là nguồn thật, không bao giờ lệch. Hiệu năng không phải tiêu chí ở volume này.
- Hệ quả: EMQX nặng tài nguyên hơn Mosquitto — chấp nhận trên 1 server Docker Compose.

# ADR-0002: Migration tool chọn golang-migrate

- Status: accepted (2026-12-12)
- Bối cảnh: schema có TimescaleDB functions (create_hypertable, policies) — declarative diff engine khó hiểu đúng.
- Quyết định: golang-migrate, file SQL up/down đánh số, viết tay.
- Lý do: migration thưa (vài lần/năm), SQL tay kiểm soát được, đơn giản trong CI/compose. Atlas chỉ đáng khi schema đổi liên tục.
- Hệ quả: cần viết up/down thủ công cho mọi thay đổi; migrations chạy bằng role owner `iotcms` (ADR-0003).

# ADR-0003: Multi-tenant bằng shared schema + RLS với hai role Postgres

Xem `0003-rls-and-mqtt-auth.md`.

# ADR-0004: OpenAPI-first

- Status: accepted (2026-12-12)
- Quyết định: `api/openapi/openapi.yaml` là contract; client web/Android/iOS sinh từ spec.
- Lý do: 3 frontend, một backend — contract duy nhất tránh lệch hành vi giữa các client.
- Hệ quả: đổi API là đổi spec trước; các endpoint `/internal/*` KHÔNG nằm trong spec public
  (chỉ internal network), ghi chú ngay trong file spec.

# ADR-0005: Xác thực và phân quyền MQTT qua HTTP callback

Xem `0003-rls-and-mqtt-auth.md`.