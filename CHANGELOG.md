# Changelog

## [Unreleased]

### Added
- Repo skeleton: SPEC.md, GLOSSARY.md, cấu trúc monorepo (api, web, android, ios, deploy).
- Migrations golang-migrate: 0001 init schema, 0002 TimescaleDB hypertable + policies, 0003 RLS.
- Docker Compose: timescale, migrate (one-shot), api, emqx, web.
- CI GitHub Actions: migrate + test + build với service container TimescaleDB.