#!/usr/bin/env bash
# E2E smoke test (SPEC §10.1 "E2E smoke"): compose đầy đủ (timescale + api +
# emqx) + MQTT thật — connect token đúng/sai, publish đúng topic → row,
# webhook secret đúng/sai. Logic bám theo .github/workflows/e2e.yml
# (một nguồn, khác môi trường chạy: local/staging vs CI).
#
# Chạy qua: `make verify` (SPEC §9) hoặc trực tiếp: scripts/e2e-smoke.sh
# Yêu cầu: docker (compose v2), curl, python3, mosquitto_pub.
# Lưu ý sandbox đã gặp: dockerd cần chạy root; trong sandbox không có quyền
# iptables/mount namespace thì chỉ chạy được CI (e2e.yml), không chạy local.
#
# Env (đều có default để chạy ngay không cần .env):
#   SMOKE_PORT_PG    port publish của timescale (default 127.0.0.1:5432 qua compose)
#   INGEST_SHARED_SECRET (default changeme-ingest — khớp default compose/emqx)
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DEPLOY="$REPO_ROOT/deploy"
# docker compose project tách biệt để không đụng .env/volumes của stack dev
# đang chạy (deploy/.env, volumes iot-cms_*). Compose v2 đặt tên project từ
# thư mục cha của -f file ("deploy"), không phải cwd.
export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-iotcms-smoke}"
cd "$DEPLOY"

: "${POSTGRES_USER:=iotcms}"
: "${POSTGRES_PASSWORD:=iotcms}"
: "${APP_DB_PASSWORD:=appsecret}"
: "${JWT_SECRET:=smoke-jwt-secret-must-be-16-bytes}"
: "${INGEST_SHARED_SECRET:=changeme-ingest}"
export POSTGRES_USER POSTGRES_PASSWORD APP_DB_PASSWORD JWT_SECRET INGEST_SHARED_SECRET

PG="docker compose -f docker-compose.yml exec -T timescale psql -U $POSTGRES_USER -d iotcms -v ON_ERROR_STOP=1"
API="http://localhost:8080"
MQTT_HOST=localhost
MQTT_PORT=1883
# token seed — sha256 hex phải khớp auth.HashToken của Go API
SMOKE_TOKEN='e2e-token-123'
SMOKE_HASH='82df77f2e0fbe3106be005faceaa05f08e5ef40c835979a3b49810c838d7530d'

fail() {
    echo "E2E SMOKE FAIL: $1"
    echo "--- api logs ---"
    docker compose -f docker-compose.yml logs api | tail -30 || true
    echo "--- emqx logs ---"
    docker compose -f docker-compose.yml logs emqx | tail -30 || true
    exit 1
}

cleanup() {
    echo "--- cleanup: compose down -v ---"
    docker compose -f docker-compose.yml down -v >/dev/null 2>&1 || true
}
trap cleanup EXIT

# ---- 0. deps ---------------------------------------------------------------
for bin in docker curl python3 mosquitto_pub; do
    command -v "$bin" >/dev/null || { echo "E2E SMOKE: thiếu binary '$bin'"; exit 1; }
done
docker info >/dev/null 2>&1 || fail "docker daemon không chạy"

# ---- 1. timescale up -------------------------------------------------------
# Không up service `migrate`: golang-migrate chạy mỗi file trong 1 transaction
# block → 0004 fail (CREATE MATERIALIZED VIEW ... WITH DATA). Migrations chạy
# bằng helper Go statement-by-statement bên dưới (giống CI e2e.yml).
printf '%s\n' \
    "POSTGRES_USER=${POSTGRES_USER}" \
    "POSTGRES_PASSWORD=${POSTGRES_PASSWORD}" \
    "APP_DB_PASSWORD=${APP_DB_PASSWORD}" \
    "JWT_SECRET=${JWT_SECRET}" \
    "INGEST_SHARED_SECRET=${INGEST_SHARED_SECRET}" > .env

docker compose -f docker-compose.yml up -d --wait --wait-timeout 240 timescale \
    || { docker compose -f docker-compose.yml logs timescale | tail -40; fail "timescale up"; }

# ---- 2. migrations (Go helper, tạm, không commit) --------------------------
cd "$REPO_ROOT/api"
TOOLS=cmd/tools/e2esmoke
mkdir -p "$TOOLS"
cat > "$TOOLS/main.go" <<'GOEOF'
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"

	_ "github.com/lib/pq"
)

func main() {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "TEST_DATABASE_URL required")
		os.Exit(1)
	}
	adm, err := sql.Open("postgres", dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer adm.Close()
	ctx := context.Background()
	files := []string{
		"migrations/0001_init.up.sql",
		"migrations/0002_timescale.up.sql",
		"migrations/0003_rls.up.sql",
		"migrations/0004_cagg.up.sql",
	}
	for _, f := range files[:len(files)-1] {
		b, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if _, err := adm.ExecContext(ctx, string(b)); err != nil {
			fmt.Fprintf(os.Stderr, "migration %s: %v\n", f, err)
			os.Exit(1)
		}
	}
	b, err := os.ReadFile(files[len(files)-1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	txt := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, chunk := range strings.Split(txt, ";") {
		var kept []string
		for _, line := range strings.Split(chunk, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "--") {
				continue
			}
			kept = append(kept, line)
		}
		stmt := strings.TrimSpace(strings.Join(kept, "\n"))
		if stmt == "" {
			continue
		}
		if _, err := adm.ExecContext(ctx, stmt); err != nil {
			fmt.Fprintf(os.Stderr, "migration 0004 stmt: %v\n", err)
			os.Exit(1)
		}
	}
	if _, err := adm.ExecContext(ctx, "ALTER ROLE iotcms_app LOGIN PASSWORD '" + os.Getenv("APP_DB_PASSWORD") + "'"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("migrations ok")
}
GOEOF
export PATH="$HOME/go/bin:$PATH"
export GOTOOLCHAIN=auto
TEST_DATABASE_URL="postgres://${POSTGRES_USER}:${POSTGRES_PASSWORD}@localhost:5432/iotcms?sslmode=disable" \
    go run ./$TOOLS || fail "migrations"
rm -rf "$TOOLS"

# ---- 3. compose up api + emqx (render emqx.conf trước) ---------------------
cd "$DEPLOY"
INGEST_SHARED_SECRET="$INGEST_SHARED_SECRET" sh render-emqx-conf.sh
docker compose -f docker-compose.yml up -d --wait-timeout 240 api emqx \
    || fail "compose up api+emqx"

# ---- 4. emqx ready ---------------------------------------------------------
for _ in $(seq 1 30); do
    curl -sf http://localhost:18083/status >/dev/null 2>&1 && break
    sleep 5
done
curl -sf http://localhost:18083/status >/dev/null 2>&1 || fail "emqx không ready sau 150s"
# api ready
for _ in $(seq 1 20); do
    curl -sf "$API/healthz" >/dev/null 2>&1 && break
    sleep 2
done
curl -sf "$API/healthz" >/dev/null 2>&1 || fail "api không ready sau 40s"

# ---- 5. seed tenant + device + token ---------------------------------------
$PG <<SQL
INSERT INTO tenants (name) VALUES ('smoke');
INSERT INTO devices (tenant_id, name) VALUES
    ((SELECT id FROM tenants WHERE name='smoke'), 'smoke-dev');
INSERT INTO device_tokens (device_id, tenant_id, token_hash)
VALUES (
    (SELECT id FROM devices WHERE name='smoke-dev'),
    (SELECT id FROM tenants WHERE name='smoke'),
    '${SMOKE_HASH}'
);
SQL

TENANT=$($PG -tAc "SELECT id FROM tenants WHERE name='smoke'")
DEV=$($PG -tAc "SELECT id FROM devices WHERE name='smoke-dev'")
echo "tenant=$TENANT device=$DEV"

# ---- 6. webhook probe: secret đúng 200, sai 401 ----------------------------
# Payload không metric → 200 ingested=0 (endpoint sống), topic device có thật.
PROBE_BODY=$(python3 -c "import json,sys; print(json.dumps({'topic':'tenants/%s/devices/%s/telemetry'%(sys.argv[1],sys.argv[2]),'payload':json.dumps({'metric_key':'smoke-probe','value':1}),'key':sys.argv[3]}))" "$TENANT" "$DEV" "$INGEST_SHARED_SECRET")
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/internal/mqtt-ingest" \
    -H 'Content-Type: application/json' -d "$PROBE_BODY")
[ "$CODE" = "200" ] || fail "webhook probe secret đúng: status=$CODE, muốn 200"

WRONG_CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/internal/mqtt-ingest" \
    -H 'Content-Type: application/json' \
    -d "{\"topic\":\"tenants/$TENANT/devices/$DEV/telemetry\",\"payload\":\"{}\",\"key\":\"wrong-key-smoke\"}")
[ "$WRONG_CODE" = "401" ] || fail "webhook wrong-key: status=$WRONG_CODE, muốn 401"
echo "webhook: đúng secret 200, sai secret 401"

# ---- 7. MQTT: token đúng connect + publish đúng topic ----------------------
mosquitto_pub -h "$MQTT_HOST" -p "$MQTT_PORT" \
    -u "${TENANT}:${DEV}" -P "$SMOKE_TOKEN" \
    -t "tenants/${TENANT}/devices/${DEV}/telemetry" \
    -m '{"metrics":[{"metric_key":"temp","value":27.5},{"metric_key":"hum","value":60}]}' \
    -q 1 || fail "mosquitto_pub token đúng (MQTT authN phải allow)"

# Token sai phải bị broker refuse (authN deny).
if mosquitto_pub -h "$MQTT_HOST" -p "$MQTT_PORT" \
    -u "${TENANT}:${DEV}" -P 'wrong-token' \
    -t "tenants/${TENANT}/devices/${DEV}/telemetry" \
    -m '{"metric_key":"temp","value":1}' -q 1 >/dev/null 2>&1; then
    fail "token sai mà connect/publish được — MQTT authN phải deny"
fi
echo "MQTT authN: token đúng allow, token sai refuse"

# chờ rule engine + bridge + webhook chạy xong
sleep 8
ROWS=$($PG -tAc "SELECT count(*) FROM measurements WHERE tenant_id=${TENANT} AND device_id=${DEV} AND metric_key IN ('temp','hum')")
[ "$ROWS" = "2" ] || fail "want 2 measurements qua EMQX bridge, got ${ROWS:-0}"
echo "E2E SMOKE PASS: webhook secret enforce + MQTT authN + bridge → $ROWS rows"