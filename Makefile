.PHONY: test test-integration build lint verify compose-up compose-down

test:
	cd api && go test ./...

# Integration (SPEC §10.1): TEST_DATABASE_URL (owner DSN) đặt sẵn → dùng luôn (CI);
# không có env → testcontainers TimescaleDB, cần Docker daemon.
test-integration:
	cd api && go test -tags integration ./internal/integration/

build:
	cd api && go build ./...

lint:
	cd api && go vet ./...

verify: lint test test-integration e2e-smoke
	cd api && go build -o /tmp/iot-cms-server ./cmd/server

# E2E smoke (SPEC §9/§10.1): compose đầy đủ + MQTT thật. Cần docker daemon.
# CI chạy bản tương đương trong .github/workflows/e2e.yml.
e2e-smoke:
	sh scripts/e2e-smoke.sh

compose-up:
	cd deploy && docker compose up -d --build

compose-down:
	cd deploy && docker compose down