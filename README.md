# iot-cms

IoT CMS SaaS — quản lý thiết bị, telemetry qua MQTT (EMQX), lưu TimescaleDB, alerting, web + mobile.

## Quy trình

**SPEC-first**: `SPEC.md` là nguồn sự thật về hành vi. Đổi SPEC trước, đổi code sau, cập nhật CHANGELOG trước khi commit. Chi tiết: SPEC §10.

## Cấu trúc

- `api/` — Go backend (HTTP API + MQTT client), migrations golang-migrate, OpenAPI contract.
- `web/` — React web (Phase 3).
- `android/`, `ios/` — mobile app (Phase 4).
- `deploy/` — Docker Compose: timescale, migrate, api, emqx, web.
- `docs/adr/` — quyết định kiến trúc.

## Development

```sh
# .env.example nằm ở repo root; compose chạy từ deploy/ nên copy vào deploy/.env:
cp .env.example deploy/.env           # điền secrets (JWT_SECRET, APP_DB_PASSWORD, ...)
sh deploy/render-emqx-conf.sh        # render emqx.conf từ template (secret webhook)
make compose-up        # chạy stack (timescale → migrate → api → emqx → web)
make test lint verify  # test local (cần DATABASE_URL)
```

## Roadmap

Phase 1: API skeleton + schema/RLS + tenant/device CRUD + MQTT ingest. Phase 2: alert engine. Phase 3: React web. Phase 4: mobile + push.