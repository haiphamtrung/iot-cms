.PHONY: test build lint verify compose-up compose-down

test:
	cd api && go test ./...

build:
	cd api && go build ./...

lint:
	cd api && go vet ./...

verify: lint test
	cd api && go build -o /tmp/iot-cms-server ./cmd/server

compose-up:
	cd deploy && docker compose up -d --build

compose-down:
	cd deploy && docker compose down