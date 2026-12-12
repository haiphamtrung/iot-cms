# GLOSSARY

- **Tenant**: khách hàng SaaS; đơn vị cô lập dữ liệu. Mọi bảng nghiệp vụ có `tenant_id`.
- **Device**: thiết bị IoT gửi telemetry qua MQTT và nhận command.
- **Device token**: chuỗi bí mật cho phép device kết nối MQTT; Go API lưu SHA-256 hash; hiển thị đúng 1 lần khi tạo/rotate.
- **Telemetry / measurement**: một giá trị theo thời gian `(device, metric_key, ts, value)`.
- **metric_key**: tên metric, vd `temp`, `hum`. Text tự do, không enum ở v1.
- **Chunk**: partition time của hypertable; iot-cms dùng 7 ngày.
- **Continuous aggregate**: view materialized theo bucket thời gian (`measurements_1h`) cho dữ liệu dài hạn.
- **RLS**: Row-Level Security của Postgres; cô lập tenant bằng `app.tenant_id` session variable.
- **Alert rule**: ngưỡng per-metric (op + threshold) + severity + min_interval_seconds.
- **Alert event**: một lần vi phạm rule; có thể resolve/acknowledge. Offline/online cũng là alert event.
- **Hypertable**: bảng time-partitioned của TimescaleDB.
- **SPEC-first**: SPEC.md là nguồn sự thật hành vi; đổi SPEC trước, đổi code sau.