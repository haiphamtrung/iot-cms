.PHONY: test test-integration build lint verify compose-up compose-down

test:
	cd api && go test ./...

# Integration: cần Docker daemon (testcontainers TimescaleDB). SPEC §10.1.
test-integration:
	cd api && go test -tags integration ./internal/integration/

build:
	cd api && go build ./...

lint:
	cd api && go vet ./...

verify: lint test test-integration
	cd api && go build -o /tmp/iot-cms-server ./cmd/server

compose-up:
	cd deploy && docker compose up -d --build

compose-down:
	cd deploy && docker compose down