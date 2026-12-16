//go:build integration

// Integration tests cho RLS + EMQX auth/ACL callback (SPEC §10.1).
// Chạy: go test -tags integration ./internal/integration/
// Nguồn DB:
//   - env TEST_DATABASE_URL (DSN owner) đặt sẵn → dùng luôn (CI service container).
//   - không có env → testcontainers dựng TimescaleDB (cần Docker daemon).
package integration

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/haiphamtrung/iot-cms/api/internal/auth"
	"github.com/haiphamtrung/iot-cms/api/internal/db"
	emqxclient "github.com/haiphamtrung/iot-cms/api/internal/emqx"
	"github.com/haiphamtrung/iot-cms/api/internal/httpapi"

	_ "github.com/lib/pq"
)

const (
	ownerUser = "iotcms"
	appUser   = "iotcms_app"
	appPass   = "test-app-pass"
	ownerPass = "test-owner-pass"
	dbName    = "iotcms_test"
)

// startTimescale chuẩn bị DB test (testcontainer hoặc TEST_DATABASE_URL),
// chạy migrations, trả về appDB (role iotcms_app) và ownerDB (role owner).
func startTimescale(t *testing.T) (appDB, ownerDB *sql.DB) {
	t.Helper()
	ctx := context.Background()

	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		// DB test dùng chung cho mọi test trong package (service container):
		// reset schema sạch rồi migrate lại một lần (sync.Once).
		setupShared(t, dsn)
		return openPair(t, dsn)
	}

	c, err := tcpostgres.Run(ctx,
		"timescale/timescaledb:2.25.2-pg16",
		tcpostgres.WithDatabase(dbName),
		tcpostgres.WithUsername(ownerUser),
		tcpostgres.WithPassword(ownerPass),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(90*time.Second)),
	)
	if err != nil {
		t.Fatalf("start timescale: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(ctx) })

	ownerDSN, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}

	// Chạy migrations: dùng psql trong container cho đơn giản (golang-migrate
	// không có sẵn trong test).
	migSQL := readMigrations(t)
	adm, err := sql.Open("postgres", ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer adm.Close()

	// Bật extension + chạy 0001, 0002, 0003 theo thứ tự.
	if _, err := adm.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS timescaledb`); err != nil {
		t.Fatalf("extension: %v", err)
	}
	// 0003 tạo role iotcms_app với password placeholder 'change-me' —
	// test đổi password role ngay sau migration.
	for _, m := range migSQL {
		sqlText := m
		if _, err := adm.ExecContext(ctx, sqlText); err != nil {
			t.Fatalf("migration %s: %v", m[:40], err)
		}
	}

	// Đặt lại password role app cho khớp test.
	if _, err := adm.ExecContext(ctx, fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", appUser, appPass)); err != nil {
		t.Fatal(err)
	}

	return openPair(t, ownerDSN)
}

// setupShared dùng DB có sẵn (CI service container): reset schema + chạy
// migrations + đặt password role app đúng MỘT lần cho cả package (mỗi test
// trước đây tự migrate lại sẽ fail "relation already exists"; 0004 cũng không
// chạy được khi gộp nhiều statement vào 1 implicit transaction vì
// CREATE MATERIALIZED VIEW ... WITH DATA không nằm trong transaction block).
var (
	sharedOnce sync.Once
	sharedErr  error
)

func setupShared(t *testing.T, ownerDSN string) {
	t.Helper()
	sharedOnce.Do(func() {
		sharedErr = migrateShared(ownerDSN)
	})
	if sharedErr != nil {
		t.Fatalf("shared DB setup: %v", sharedErr)
	}
}

func migrateShared(ownerDSN string) error {
	ctx := context.Background()
	adm, err := sql.Open("postgres", ownerDSN)
	if err != nil {
		return err
	}
	defer adm.Close()
	// Không DROP SCHEMA public — TimescaleDB cài object vào schema
	// `timescaledb_internal` bên ngoài public, drop public rồi chạy lại
	// CREATE EXTENSION sẽ fail "extension has already been loaded with
	// another version". 0002 dùng CREATE IF NOT EXISTS nên chạy lại an toàn.
	// 0001-0003 chạy bình thường; 0004 chạy riêng, từng statement ngoài
	// transaction block (golang-migrate thật cũng vậy).
	migs, err := readMigrationsFiles()
	if err != nil {
		return err
	}
	for _, m := range migs[:3] {
		if _, err := adm.ExecContext(ctx, m); err != nil {
			return fmt.Errorf("migration: %w", err)
		}
	}
	if _, err := adm.ExecContext(ctx, migs[4]); err != nil {
		return fmt.Errorf("migration 0005: %w", err)
	}
	for _, stmt := range splitStatements(migs[3]) {
		if _, err := adm.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migration 0004: %w", err)
		}
	}
	if _, err := adm.ExecContext(ctx, fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", appUser, appPass)); err != nil {
		return err
	}
	return nil
}

// splitStatements tách SQL thành từng statement để chạy riêng lẻ (mỗi statement
// một implicit transaction — CREATE MATERIALIZED VIEW ... WITH DATA không được
// phép trong transaction block). Bỏ comment line `-- ...` ở đầu từng chunk vì
// comment tiếng Việt không dấu có thể chứa ký tự Postgres từ chối nếu giữ lại
// lẫn vào statement.
func splitStatements(sqlText string) []string {
	var out []string
	// Normalize CRLF trước: file migration dùng CRLF nên nếu giữ \r thì
	// HasPrefix("--") sau TrimSpace vẫn bị lệch khi so dòng comment.
	sqlText = strings.ReplaceAll(sqlText, "\r\n", "\n")
	for _, chunk := range strings.Split(sqlText, ";") {
		// Strip mọi dòng comment `--` (đầu chunk và xen giữa).
		var kept []string
		for _, line := range strings.Split(chunk, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "--") {
				continue
			}
			kept = append(kept, line)
		}
		trimmed := strings.TrimSpace(strings.Join(kept, "\n"))
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

// openPair mở ownerDB (owner) + appDB (role iotcms_app).
// DSN test (TEST_DATABASE_URL) dùng dạng URL postgres://user:pass@host/db —
// replaceUser/replacePassword dạng key=value ("user=…") là no-op với URL, nên
// appDB trước đây vô tình connect bằng OWNER → owner bypass mọi RLS policy
// (kể cả FORCE) → test isolation fail. Giờ dùng net/url parse + set lại userinfo.
func openPair(t *testing.T, ownerDSN string) (appDB, ownerDB *sql.DB) {
	t.Helper()
	var err error
	ownerDB, err = db.Open("postgres", ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ownerDB.Close() })

	// Owner trong testcontainers là ownerUser/ownerPass; trên CI service
	// container là iotcms/iotcms (TEST_DATABASE_URL). Thử lần lượt, kết hợp
	// với kiểm tra current_user ngay sau khi mở (chống no-op âm thầm).
	// replaceCredentials trả "" khi cặp cred không khớp DSN (user lẫn pass
	// đều phải khớp) — trước đây nó đổi nửa vời (user khớp, pass không
	// khớp) và break sớm, sinh DSN sai password gây lỗi 28P01.
	appDSN := ""
	for _, cred := range [][2]string{{ownerUser, ownerPass}, {"iotcms", "iotcms"}} {
		if d := replaceCredentials(ownerDSN, cred[0], cred[1], appUser, appPass); d != "" {
			appDSN = d
			break
		}
	}
	if appDSN == "" {
		t.Fatalf("replaceCredentials: DSN %q không khớp cặp user/password nào đã thử — kiểm tra TEST_DATABASE_URL", ownerDSN)
	}
	appDB, err = db.Open("postgres", appDSN)
	if err != nil {
		t.Fatalf("app db: %v (role %s + password?)", err, appUser)
	}
	t.Cleanup(func() { appDB.Close() })

	// Chốt chặn regressions: appDB PHẢI connect bằng iotcms_app, không phải
	// owner. Owner bypass RLS nên mọi test isolation sẽ fail âm thầm nếu
	// replaceCredentials lại no-op.
	var currentUser string
	if err := appDB.QueryRowContext(context.Background(), `SELECT current_user`).Scan(&currentUser); err != nil {
		t.Fatal(err)
	}
	if currentUser != appUser {
		t.Fatalf("appDB connected as %q, want %q (DSN credential replace broken?)", currentUser, appUser)
	}
	return appDB, ownerDB
}

// replaceCredentials đổi user/password trong DSN, hỗ trợ cả 2 dạng:
//   - URL:  postgres://user:pass@host/db → thay userinfo.
//   - key=value: "user=… password=…" → thay từng key.
//
// fromUser/fromPass phải khớp DSN gốc ở CẢ HAI key (user lẫn password) thì
// mới thay; trả "" nếu không khớp để caller thử cặp cred kế tiếp. Trước đây
// hàm đổi lửng (user khớp, password không khớp vẫn trả về) khiến caller nhận
// DSN sai password — lỗi auth 28P01 lúc kết nối mới lộ ra.
func replaceCredentials(dsn, fromUser, fromPass, toUser, toPass string) string {
	if u, err := url.Parse(dsn); err == nil && u.Scheme != "" && u.User != nil {
		if u.User.Username() != fromUser {
			return ""
		}
		if p, _ := u.User.Password(); p != fromPass {
			return ""
		}
		u.User = url.UserPassword(toUser, toPass)
		return u.String()
	}
	if !strings.Contains(dsn, "user="+fromUser) || !strings.Contains(dsn, "password="+fromPass) {
		return ""
	}
	out := strings.Replace(dsn, "user="+fromUser, "user="+toUser, 1)
	return strings.Replace(out, "password="+fromPass, "password="+toPass, 1)
}

func readMigrations(t *testing.T) []string {
	t.Helper()
	out, err := readMigrationsFiles()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func readFile(p string) ([]byte, error) {
	return os.ReadFile(p)
}

// readMigrationsFiles đọc 5 file migration.up.sql (bản không cần *testing.T,
// dùng cho migrateShared chạy trong sync.Once).
func readMigrationsFiles() ([]string, error) {
	var out []string
	for _, f := range []string{
		"../../migrations/0001_init.up.sql",
		"../../migrations/0002_timescale.up.sql",
		"../../migrations/0003_rls.up.sql",
		"../../migrations/0004_cagg.up.sql",
		"../../migrations/0005_alert_rule_kind.up.sql",
	} {
		b, err := readFile(f)
		if err != nil {
			return nil, err
		}
		out = append(out, string(b))
	}
	return out, nil
}

// seedTenant tạo tenant + device + user admin, trả về thông tin.
type seed struct {
	TenantID int64
	DeviceID int64
	Token    string
	Email    string
	Pass     string
	UserID   int64
}

func seedTenant(t *testing.T, ownerDB *sql.DB, base string) seed {
	t.Helper()
	// DB dùng chung giữa các test (sync.Once): name gắn UUID để mỗi lần chạy
	// test (kể cả chạy lại trên cùng service container) không đụng unique key.
	name := base + "-" + uuid.NewString()[:8]
	ctx := context.Background()
	var s seed
	if err := ownerDB.QueryRowContext(ctx,
		`INSERT INTO tenants (name) VALUES ($1) RETURNING id`,
		name).Scan(&s.TenantID); err != nil {
		t.Fatal(err)
	}
	if err := ownerDB.QueryRowContext(ctx,
		`INSERT INTO devices (tenant_id, name) VALUES ($1, $2) RETURNING id`,
		s.TenantID, "dev-1").Scan(&s.DeviceID); err != nil {
		t.Fatal(err)
	}
	s.Token = "tok-" + name
	if _, err := ownerDB.ExecContext(ctx,
		`INSERT INTO device_tokens (device_id, tenant_id, token_hash) VALUES ($1, $2, $3)`,
		s.DeviceID, s.TenantID, auth.HashToken(s.Token)); err != nil {
		t.Fatal(err)
	}
	s.Email = name + "@example.com"
	s.Pass = "pw-" + name
	if err := ownerDB.QueryRowContext(ctx,
		`INSERT INTO users (tenant_id, email, password_hash, role) VALUES ($1, $2, $3, 'admin') RETURNING id`,
		s.TenantID, s.Email, auth.HashToken(s.Pass)).Scan(&s.UserID); err != nil {
		t.Fatal(err)
	}
	return s
}

func seedAlertRule(t *testing.T, ownerDB *sql.DB, s seed, metricKey, op string, threshold float64, severity string, minInterval int) int64 {
	t.Helper()
	var id int64
	if err := ownerDB.QueryRowContext(context.Background(),
		`INSERT INTO alert_rules (tenant_id, device_id, metric_key, op, threshold, severity, min_interval_seconds)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		s.TenantID, s.DeviceID, metricKey, op, threshold, severity, minInterval).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertMeasurement(t *testing.T, ownerDB *sql.DB, s seed, key string, v float64) {
	t.Helper()
	if _, err := ownerDB.ExecContext(context.Background(),
		`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1, $2, $3, $4, now())`,
		s.TenantID, s.DeviceID, key, v); err != nil {
		t.Fatal(err)
	}
}

func countMeasurements(t *testing.T, appDB *sql.DB, tenantID int64, metricKey string) int {
	t.Helper()
	var n int
	err := db.InTx(context.Background(), appDB, tenantID, func(tx *sql.Tx) error {
		// Lọc theo metric_key để count của test này không phụ thuộc rows
		// các test khác chèn cùng tenant trên DB dùng chung.
		return tx.QueryRowContext(context.Background(),
			`SELECT count(*) FROM measurements WHERE metric_key = $1`, metricKey).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Case 1: cô lập đọc theo tenant.
func TestRLSReadIsolation(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	a := seedTenant(t, ownerDB, "tenantA")
	b := seedTenant(t, ownerDB, "tenantB")
	// metric_key có UUID riêng: DB dùng chung tích luỹ rows từ lần chạy trước
	// trên cùng tenant name nên không thể dùng key cố định để assert count.
	key := "iso-" + uuid.NewString()
	insertMeasurement(t, ownerDB, a, key, 20)
	insertMeasurement(t, ownerDB, a, key, 21)
	insertMeasurement(t, ownerDB, b, key, 30)

	if got := countMeasurements(t, appDB, a.TenantID, key); got != 2 {
		t.Fatalf("tenant A sees %d measurements, want 2", got)
	}
	if got := countMeasurements(t, appDB, b.TenantID, key); got != 1 {
		t.Fatalf("tenant B sees %d measurements, want 1", got)
	}
}

// Case 2: app role không có quyền UPDATE/DELETE trên measurements, và INSERT
// cross-tenant bị Go API chặn ở tầng tenant_id (SPEC §5) — policy measurements
// chỉ USING vì TimescaleDB columnstore reject WITH CHECK/FORCE trên hypertable.
func TestRLSMeasurementsPrivileges(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	a := seedTenant(t, ownerDB, "tenantA")
	// UUID riêng cho key để count cuối test không lẫn rows các test khác.
	key := "priv-" + uuid.NewString()
	insertMeasurement(t, ownerDB, a, key, 20)

	// UPDATE phải bị reject (không có quyền).
	err := db.InTx(context.Background(), appDB, a.TenantID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(),
			`UPDATE measurements SET value = 99 WHERE metric_key = $1`, key)
		return err
	})
	if err == nil {
		t.Fatal("expected UPDATE on measurements rejected (no privilege)")
	}
	// DELETE cũng phải bị reject.
	err = db.InTx(context.Background(), appDB, a.TenantID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(),
			`DELETE FROM measurements WHERE metric_key = $1`, key)
		return err
	})
	if err == nil {
		t.Fatal("expected DELETE on measurements rejected (no privilege)")
	}
	if got := countMeasurements(t, ownerDB, a.TenantID, key); got != 1 {
		t.Fatalf("tenant A has %d rows, want 1", got)
	}
}

// Case 3: quên set app.tenant_id ⇒ fail-closed (0 rows, không leak).
func TestRLSFailClosedWithoutTenantCtx(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	a := seedTenant(t, ownerDB, "tenantA")
	key := "failclosed-" + uuid.NewString()
	insertMeasurement(t, ownerDB, a, key, 20)

	// Query trực tiếp KHÔNG qua InTx (không SET tenant). Nếu RLS không
	// fail-closed thì policy NULL = tenant_id trả 0 rows nhưng câu query vẫn
	// chạy; dùng filter tenant_id để nếu policy rò thì vẫn thấy rows.
	// Lưu ý: policy tenant_isolation_measurements CHỈ có USING — không có
	// WITH CHECK nên Postgres mặc định WITH CHECK = true; đây là hành vi đã
	// biết (SPEC §3, compensating control ở tầng Go API + REVOKE UPDATE/DELETE).
	var n int
	if err := appDB.QueryRowContext(context.Background(),
		`SELECT count(*) FROM measurements WHERE metric_key = $1`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("fail-closed violated: saw %d rows without tenant ctx", n)
	}
}

// Case 4: measurements_1h chỉ thấy bucket của tenant mình.
func TestRLSContinuousAggregateIsolation(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	a := seedTenant(t, ownerDB, "tenantA")
	b := seedTenant(t, ownerDB, "tenantB")
	now := time.Now().UTC().Truncate(time.Hour)
	key := "agg-" + uuid.NewString()
	for i := 0; i < 3; i++ {
		ts := now.Add(time.Duration(i) * time.Minute)
		for _, s := range []seed{a, b} {
			if _, err := ownerDB.ExecContext(context.Background(),
				`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1,$2,$3,$4,$5)`,
				s.TenantID, s.DeviceID, key, 10, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Refresh manual để có bucket.
	if _, err := ownerDB.ExecContext(context.Background(),
		`CALL refresh_continuous_aggregate('measurements_1h', $1::timestamptz, $2::timestamptz)`,
		now.Add(-2*time.Hour), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Mỗi tenant có 1 device riêng ⇒ 1 bucket/device. Query view qua InTx
	// phải chỉ thấy bucket của chính tenant đó (RLS áp lên query khi view
	// đọc measurements — SPEC §3). Không so nA == nB: DB dùng chung có thể
	// tích luỹ thêm tenant/bucket từ lần chạy trước trên cùng service container.
	countAggFor := func(tenantID int64, deviceID int64) int {
		var n int
		if err := db.InTx(context.Background(), appDB, tenantID, func(tx *sql.Tx) error {
			return tx.QueryRowContext(context.Background(),
				`SELECT count(*) FROM measurements_1h WHERE device_id = $1 AND metric_key = $2`,
				deviceID, key).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// tenant A chỉ được thấy bucket của device A (không phải device B).
	if nA := countAggFor(a.TenantID, a.DeviceID); nA != 1 {
		t.Fatalf("agg isolation tenant A: thấy %d bucket, want 1 (chỉ device A)", nA)
	}
	if nB := countAggFor(b.TenantID, b.DeviceID); nB != 1 {
		t.Fatalf("agg isolation tenant B: thấy %d bucket, want 1 (chỉ device B)", nB)
	}
}

// TestCaggViewNoRLS ghi lại hành vi Postgres: continuous aggregate là view,
// không gắn được RLS trực tiếp ("is not a table") — cách ly theo tenant đạt
// được nhờ policy RLS của bảng cơ sở measurements áp lên query khi view
// truy vấn bảng đó. Test này confirm migration 0004 không (và không thể)
// gắn policy cho view.
func TestCaggViewNoRLS(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	_, err := ownerDB.ExecContext(context.Background(),
		`CREATE POLICY should_fail ON measurements_1h USING (true)`)
	if err == nil {
		t.Fatal("mong đợi CREATE POLICY trên continuous aggregate bị từ chối nhưng lại thành công")
	}
	_ = appDB
}

// ---- Callback auth/ACL với DB thật ----

func newTestServer(t *testing.T, appDB, ownerDB *sql.DB) *httpapi.Server {
	// ingestSecret rỗng trong test HTTP: integration test gọi handler trực tiếp
	// (mô phỏng EMQX webhook) nên không cần giả lập query key. Secret được test
	// riêng ở unit test handleMqttIngest.
	return httpapi.NewServer(appDB, ownerDB, []byte("integration-test-secret!!"), time.Hour, "")
}

func doACL(t *testing.T, srv *httpapi.Server, username, action, topic string) string {
	t.Helper()
	body := fmt.Sprintf(`{"clientid":"c1","username":%q,"topic":%q,"action":%q,"peerhost":"127.0.0.1","proto_name":"MQTT","proto_ver":4}`, username, topic, action)
	req := httptest.NewRequest("POST", "/internal/mqtt-acl", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	var resp struct{ Result string }
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad response %q", w.Body.String())
	}
	if w.Code != 200 {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}
	return resp.Result
}

func TestMqttACLCallback(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	srv := newTestServer(t, appDB, ownerDB)
	s := seedTenant(t, ownerDB, "tenantA")
	user := fmt.Sprintf("%d:%d", s.TenantID, s.DeviceID)

	cases := []struct {
		user, action, topic, want string
	}{
		{user, "publish", fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID), "allow"},
		{user, "subscribe", fmt.Sprintf("tenants/%d/devices/%d/cmd", s.TenantID, s.DeviceID), "allow"},
		{user, "publish", fmt.Sprintf("tenants/%d/devices/%d/cmd", s.TenantID, s.DeviceID), "deny"},
		{fmt.Sprintf("%d:%d", s.TenantID, s.DeviceID+100), "publish", fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID+100), "allow"},
		{fmt.Sprintf("svc:%d", s.TenantID), "publish", fmt.Sprintf("tenants/%d/devices/%d/cmd", s.TenantID, s.DeviceID), "allow"},
		{fmt.Sprintf("svc:%d", s.TenantID), "subscribe", fmt.Sprintf("tenants/%d/devices/%d/cmd/ack", s.TenantID, s.DeviceID), "allow"},
		{fmt.Sprintf("svc:%d+1", s.TenantID), "publish", "tenants/1/devices/2/cmd", "deny"},
	}
	for _, c := range cases {
		if got := doACL(t, srv, c.user, c.action, c.topic); got != c.want {
			t.Errorf("acl(%q,%q,%q)=%q want %q", c.user, c.action, c.topic, got, c.want)
		}
	}
}

func doAuth(t *testing.T, srv *httpapi.Server, username, password string) string {
	t.Helper()
	body := fmt.Sprintf(`{"clientid":"c1","username":%q,"password":%q,"peerhost":"127.0.0.1","proto_name":"MQTT","proto_ver":4,"keepalive":60,"clean_start":true}`, username, password)
	req := httptest.NewRequest("POST", "/internal/mqtt-auth", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	var resp struct{ Result string }
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad response %q", w.Body.String())
	}
	if w.Code != 200 {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}
	return resp.Result
}

func TestMqttAuthCallback(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	srv := newTestServer(t, appDB, ownerDB)
	s := seedTenant(t, ownerDB, "tenantA")
	user := fmt.Sprintf("%d:%d", s.TenantID, s.DeviceID)

	if got := doAuth(t, srv, user, s.Token); got != "allow" {
		t.Fatalf("valid token: got %q want allow", got)
	}
	if got := doAuth(t, srv, user, "wrong-token"); got != "deny" {
		t.Fatalf("bad token: got %q want deny", got)
	}
	// username trỏ device khác tenant
	other := fmt.Sprintf("%d:%d", s.TenantID+999, s.DeviceID)
	if got := doAuth(t, srv, other, s.Token); got != "deny" {
		t.Fatalf("cross-tenant username: got %q want deny", got)
	}
	// revoke token → deny
	if _, err := ownerDB.ExecContext(context.Background(),
		`UPDATE device_tokens SET revoked_at = now() WHERE device_id = $1`, s.DeviceID); err != nil {
		t.Fatal(err)
	}
	if got := doAuth(t, srv, user, s.Token); got != "deny" {
		t.Fatalf("revoked token: got %q want deny", got)
	}
}

// TestMqttIngestEndToEnd mô phỏng webhook EMQX data bridge (SPEC §5):
// device publish telemetry → EMQX rule → POST /internal/mqtt-ingest →
// row phải xuất hiện trong measurements (đọc được qua API của tenant,
// KHÔNG đọc được từ tenant khác).
func TestMqttIngestEndToEnd(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "ingest-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base)
	srv := newTestServer(t, appDB, ownerDB)

	t.Run("valid payload inserts row", func(t *testing.T) {
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		key := base + "-temp"
		body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, fmt.Sprintf(`{"%s":27.5}`, key))
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct{ Ingested int }
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Ingested != 1 {
			t.Fatalf("ingested = %d, want 1", resp.Ingested)
		}
		// Row phải có trong measurements — query qua tenant ctx bằng app role
		// (đúng đường read của tenant, SPEC §3).
		var v float64
		err := db.InTx(rContext(), appDB, s.TenantID, func(tx *sql.Tx) error {
			q := tx
			return q.QueryRowContext(rContext(),
				`SELECT value FROM measurements WHERE tenant_id = $1 AND device_id = $2 AND metric_key = $3`,
				s.TenantID, s.DeviceID, key).Scan(&v)
		})
		if err != nil {
			t.Fatalf("row not in measurements: %v", err)
		}
		if v != 27.5 {
			t.Fatalf("value = %v, want 27.5", v)
		}
	})

	t.Run("object payload inserts rows", func(t *testing.T) {
		// EMQX bridge 5.x gửi payload dạng string; test/curl tay gửi object
		// JSON (SPEC §5). Handler phải chấp nhận cả hai (mqtt_ingest.go:
		// json.Unmarshal string → raw bytes, còn lại marshal lại).
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":{"metric_key":"obj-temp","value":31.25}}`, topic)
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var resp struct{ Ingested int }
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Ingested != 1 {
			t.Fatalf("ingested = %d, want 1", resp.Ingested)
		}
		var v float64
		err := db.InTx(rContext(), appDB, s.TenantID, func(tx *sql.Tx) error {
			q := tx
			return q.QueryRowContext(rContext(),
				`SELECT value FROM measurements WHERE tenant_id = $1 AND device_id = $2 AND metric_key = $3`,
				s.TenantID, s.DeviceID, "obj-temp").Scan(&v)
		})
		if err != nil {
			t.Fatalf("row not in measurements: %v", err)
		}
		if v != 31.25 {
			t.Fatalf("value = %v, want 31.25", v)
		}
	})

	t.Run("payload without numeric metric acks zero", func(t *testing.T) {
		// JSON hợp lệ nhưng không có metric số → 200 {"ingested":0} để EMQX
		// không retry action (mqtt_ingest.go nhánh len(ms)==0).
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":"{\"label\":\"no-metrics\"}"}`, topic)
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var resp struct{ Ingested int }
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Ingested != 0 {
			t.Fatalf("ingested = %d, want 0", resp.Ingested)
		}
	})

	t.Run("forged topic for unknown device is rejected", func(t *testing.T) {
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID+999999)
		body := fmt.Sprintf(`{"topic":%q,"payload":"{\"temp\":1}"}`, topic)
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
	})

	t.Run("cross-tenant device id is rejected", func(t *testing.T) {
		other := seedTenant(t, ownerDB, base+"-other")
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", other.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":"{\"temp\":1}"}`, topic)
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
	})
}

func rContext() context.Context { return context.Background() }

// TestMqttIngestAlertEngine (SPEC §7): ingest telemetry vượt ngưỡng →
// alert_events phải có row đúng rule. Alert engine chạy sau Ingest trong
// handleMqttIngest (cùng server wiring thật).
func TestMqttIngestAlertEngine(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "alert-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base)
	srv := newTestServer(t, appDB, ownerDB)

	ruleID := seedAlertRule(t, ownerDB, s, "temp", ">", 40, "critical", 0)

	t.Run("above threshold fires alert event", func(t *testing.T) {
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, `{"metric_key":"temp","value":95}`)
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
		}
		var ev struct{ ID int64 }
		err := ownerDB.QueryRowContext(context.Background(),
			`SELECT id FROM alert_events WHERE rule_id = $1 AND device_id = $2 AND metric_key = 'temp' AND value = 95 AND severity = 'critical'`,
			ruleID, s.DeviceID).Scan(&ev.ID)
		if err != nil {
			t.Fatalf("alert event missing: %v", err)
		}
	})

	t.Run("min_interval dedupes repeat events", func(t *testing.T) {
		// rule 2: min_interval 900s — lần 2 không được fire thêm.
		rule2 := seedAlertRule(t, ownerDB, s, "hum", ">", 50, "warn", 900)
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, `{"metric_key":"hum","value":99}`)
		for i := 0; i < 2; i++ {
			req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
			}
		}
		var n int
		if err := ownerDB.QueryRowContext(context.Background(),
			`SELECT count(*) FROM alert_events WHERE rule_id = $1`, rule2).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("events = %d, want 1 (min_interval phải dedupe)", n)
		}
	})

	t.Run("below threshold no event", func(t *testing.T) {
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, `{"metric_key":"temp","value":27.5}`)
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var n int
		if err := ownerDB.QueryRowContext(context.Background(),
			`SELECT count(*) FROM alert_events WHERE rule_id = $1 AND value = 27.5`, ruleID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("events = %d, want 0", n)
		}
	})
}

// TestAckAlertEvent (SPEC §7 ack): fire alert qua webhook → PATCH
// /api/v1/alerts/{id} bằng JWT admin → assert acknowledged_by/acknowledged_at
// trong alert_events. Kèm 2 nhánh phủ: event tenant khác → 404 (RLS),
// không token → 401.
func TestAckAlertEvent(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "ack-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base)
	srv := newTestServer(t, appDB, ownerDB)

	ruleID := seedAlertRule(t, ownerDB, s, "temp", ">", 40, "critical", 0)

	// fire event thật qua webhook ingest
	topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
	body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, `{"metric_key":"temp","value":99}`)
	req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var eventID int64
	if err := ownerDB.QueryRowContext(context.Background(),
		`SELECT id FROM alert_events WHERE rule_id = $1 AND device_id = $2 AND value = 99`,
		ruleID, s.DeviceID).Scan(&eventID); err != nil {
		t.Fatalf("alert event missing: %v", err)
	}

	// JWT admin cho user đã seed (seedTenant tạo user role 'admin')
	jwtTok, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
		Sub:      s.UserID,
		TenantID: s.TenantID,
		Role:     "admin",
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// PATCH ack
	patchBody := strings.NewReader(`{}`)
	req = httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/alerts/%d", eventID), patchBody)
	req.Header.Set("Authorization", "Bearer "+jwtTok)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ack status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}

	// assert row trong Postgres: acknowledged_by = user id, acknowledged_at NOT NULL
	var (
		ackedBy int64
		ackedAt sql.NullTime
	)
	if err := ownerDB.QueryRowContext(context.Background(),
		`SELECT acknowledged_by, acknowledged_at FROM alert_events WHERE id = $1`,
		eventID).Scan(&ackedBy, &ackedAt); err != nil {
		t.Fatal(err)
	}
	if ackedBy != s.UserID {
		t.Fatalf("acknowledged_by = %d, want %d", ackedBy, s.UserID)
	}
	if !ackedAt.Valid {
		t.Fatal("acknowledged_at IS NULL, want NOT NULL")
	}

	// FK acknowledged_by REFERENCES users(id): user đã bị xóa mà JWT còn
	// hạn -> UPDATE dính 23503 -> handler phải trả 409, không phải 500.
	var ghostID int64
	if err := ownerDB.QueryRowContext(context.Background(),
		`INSERT INTO users (tenant_id, email, password_hash, role) VALUES ($1, $2, $3, 'viewer') RETURNING id`,
		s.TenantID, base+"-ghost@example.com", auth.HashToken("pw-ghost")).Scan(&ghostID); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerDB.ExecContext(context.Background(), `DELETE FROM users WHERE id = $1`, ghostID); err != nil {
		t.Fatal(err)
	}
	jwtTokGhost, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
		Sub:      ghostID,
		TenantID: s.TenantID,
		Role:     "admin",
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// event đã ack bởi user đầu: ack lại (kể cả bởi user deleted) -> 409.
	req = httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/alerts/%d", eventID), strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+jwtTokGhost)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("re-ack status = %d, want 409 (body %s)", w.Code, w.Body.String())
	}
	var conflict struct {
		Error          string `json:"error"`
		ID             int64  `json:"id"`
		AcknowledgedBy int64  `json:"acknowledged_by"`
		AcknowledgedAt string `json:"acknowledged_at"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("conflict body not JSON: %v (%s)", err, w.Body.String())
	}
	if conflict.AcknowledgedBy != s.UserID || conflict.ID != eventID {
		t.Fatalf("conflict body = %+v, want acknowledged_by=%d id=%d", conflict, s.UserID, eventID)
	}
	if conflict.AcknowledgedAt == "" {
		t.Fatal("conflict body acknowledged_at is empty")
	}
	// DB giữ nguyên ack user đầu — re-ack không ghi đè.
	var (
		ackedBy2 int64
		ackedAt2 sql.NullTime
	)
	if err := ownerDB.QueryRowContext(context.Background(),
		`SELECT acknowledged_by, acknowledged_at FROM alert_events WHERE id = $1`,
		eventID).Scan(&ackedBy2, &ackedAt2); err != nil {
		t.Fatal(err)
	}
	if ackedBy2 != s.UserID || !ackedAt2.Valid || !ackedAt2.Time.Equal(ackedAt.Time) {
		t.Fatalf("re-ack đổi dấu vết: by=%d at=%v (want by=%d at=%v)", ackedBy2, ackedAt2, s.UserID, ackedAt)
	}

	// event không tồn tại -> 404
	req = httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/alerts/%d", eventID+99999), strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+jwtTok)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("ack missing event status = %d, want 404 (body %s)", w.Code, w.Body.String())
	}

	// id rác -> 400 (parse error tường minh)
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/alerts/abc", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+jwtTok)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("ack junk id status = %d, want 400", w.Code)
	}

	// event của tenant khác -> 404 (RLS không thấy)
	other := seedTenant(t, ownerDB, base+"-other")
	otherTok, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
		Sub:      other.UserID,
		TenantID: other.TenantID,
		Role:     "admin",
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/alerts/%d", eventID), strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+otherTok)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant ack status = %d, want 404", w.Code)
	}

	// không token -> 401
	req = httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/alerts/%d", eventID), strings.NewReader(`{}`))
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no-token ack status = %d, want 401", w.Code)
	}
}

// TestAlertStreamSSE (SPEC §8): SSE stream per tenant. Fire alert thật qua
// webhook ingest → subscriber tenant A nhận event alert; subscriber tenant B
// không nhận event của A (isolation theo tenant).
func TestAlertStreamSSE(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "sse-" + strings.ToLower(uuid.NewString()[:8])
	a := seedTenant(t, ownerDB, base+"-a")
	b := seedTenant(t, ownerDB, base+"-b")
	srv := newTestServer(t, appDB, ownerDB)
	seedAlertRule(t, ownerDB, a, "temp", ">", 40, "critical", 0)

	mkTok := func(s seed, role string) string {
		tok, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
			Sub: s.UserID, TenantID: s.TenantID, Role: role,
		}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	ts := httptest.NewServer(srv.Routes())
	defer ts.Close()

	// DisableKeepAlives: Body.Close() đóng hẳn TCP conn → server ctx cancel,
	// handler SSE thoát, ts.Close() không bị block chờ handler.
	sseClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	openStream := func(tok string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/alerts/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := sseClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("stream status = %d, want 200", resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			resp.Body.Close()
			t.Fatalf("Content-Type = %q, want text/event-stream", ct)
		}
		return resp
	}

	respA := openStream(mkTok(a, "admin"))
	defer respA.Body.Close()
	respB := openStream(mkTok(b, "admin"))
	defer respB.Body.Close()

	// fire alert thật cho tenant A qua webhook ingest
	topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", a.TenantID, a.DeviceID)
	body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, `{"metric_key":"temp","value":95}`)
	req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}

	// tenant A phải nhận được event alert qua SSE trong 5s

	// Đọc từng dòng qua MỘT bufio.Reader chung cho mỗi response, chạy trong
	// 1 goroutine duy nhất cả vòng đời test. Trước đây mỗi lần readLine tạo
	// goroutine + bufio.NewReader mới: reader mới chỉ thấy phần body CHƯA đọc
	// — dòng đã đọc trước timeout (vd heartbeat 30s) bị mất trong buffer reader
	// cũ, và reader cũ còn giữ conn → dễ deadlock khi Close.
	newLineReader := func(r *http.Response) (<-chan string, <-chan error) {
		lines := make(chan string, 64)
		errs := make(chan error, 1)
		go func() {
			br := bufio.NewReader(r.Body)
			for {
				line, err := br.ReadString(10)
				if line != "" {
					lines <- line
				}
				if err != nil {
					errs <- err
					return
				}
			}
		}()
		return lines, errs
	}
	readLine := func(lines <-chan string, errs <-chan error, timeout time.Duration) (string, error) {
		select {
		case line := <-lines:
			return line, nil
		case err := <-errs:
			return "", err
		case <-time.After(timeout):
			return "", fmt.Errorf("timeout")
		}
	}

	linesA, errsA := newLineReader(respA)

	var dataLine string
	deadline := time.Now().Add(5 * time.Second)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			t.Fatal("tenant A không nhận SSE data: trong 5s")
		}
		line, err := readLine(linesA, errsA, rem)
		if err != nil {
			t.Fatalf("tenant A không nhận SSE event: %v", err)
		}
		if strings.HasPrefix(line, "data: ") {
			dataLine = line
			break
		}
	}
	// Đọc tenant B với cùng pattern (1 reader chung), kiểm tra isolation:
	// không được có dòng data: nào của tenant A lọt sang.
	linesB, errsB := newLineReader(respB)
	bDeadline := time.Now().Add(500 * time.Millisecond)
	for {
		rem := time.Until(bDeadline)
		if rem <= 0 {
			break // hết cửa sổ mà không thấy data: → isolation OK
		}
		line, err := readLine(linesB, errsB, rem)
		if err != nil {
			break // timeout/err = không nhận được gì → isolation OK
		}
		if strings.HasPrefix(line, "data: ") {
			t.Fatalf("tenant B nhận được event dù không có alert nào — isolation lỗi: %q", line)
		}
	}
	respA.Body.Close()
	respB.Body.Close()
	if dataLine != "" {
		dataStr := strings.TrimPrefix(dataLine, "data: ")
		dataStr = strings.TrimRight(dataStr, "\r\n")
		var ev struct {
			ID        int64   `json:"id"`
			MetricKey string  `json:"metric_key"`
			Value     float64 `json:"value"`
			Severity  string  `json:"severity"`
			DeviceID  int64   `json:"device_id"`
		}
		if err := json.Unmarshal([]byte(dataStr), &ev); err != nil {
			t.Fatalf("JSON decode data: %v (raw %q)", err, dataStr)
		}
		if ev.MetricKey != "temp" || ev.Severity != "critical" || ev.Value != 95 {
			t.Fatalf("event sai: %+v", ev)
		}
		if ev.DeviceID != a.DeviceID {
			t.Fatalf("event device_id = %d, want %d", ev.DeviceID, a.DeviceID)
		}
		t.Logf("SSE event tenant A: %+v", ev)
	} else {
		t.Fatal("không tìm thấy data: trong frame SSE")
	}

}

// TestAggregateEndpoint (SPEC §5): GET /api/v1/devices/{id}/aggregate query
// continuous aggregate measurements_1h qua tenant ctx + enforce cửa sổ
// ≤365 ngày và interval=1h. Tenant A thấy bucket của mình, tenant B không
// thấy; JWT thiếu → 401.
func TestAggregateEndpoint(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "aggapi-" + strings.ToLower(uuid.NewString()[:8])
	a := seedTenant(t, ownerDB, base)
	srv := newTestServer(t, appDB, ownerDB)

	key := "aggapi-" + uuid.NewString()
	now := time.Now().UTC().Truncate(time.Hour)
	ts := now.Add(-30 * time.Minute)
	if _, err := ownerDB.ExecContext(context.Background(),
		`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1,$2,$3,$4,$5)`,
		a.TenantID, a.DeviceID, key, 42, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerDB.ExecContext(context.Background(),
		`CALL refresh_continuous_aggregate('measurements_1h', $1::timestamptz, $2::timestamptz)`,
		now.Add(-2*time.Hour), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	tokA, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
		Sub: a.UserID, TenantID: a.TenantID, Role: "admin",
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("/api/v1/devices/%d/aggregate?metric_key=%s&from=%s&to=%s",
		a.DeviceID, key,
		ts.Add(-time.Hour).Format(time.RFC3339), ts.Add(time.Hour).Format(time.RFC3339))

	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+tokA)
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("aggregate status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var buckets []struct {
		Bucket   time.Time `json:"bucket"`
		AvgValue float64   `json:"avg_value"`
		N        int64     `json:"n"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &buckets); err != nil {
		t.Fatalf("decode: %v (body %s)", err, w.Body.String())
	}
	if len(buckets) != 1 {
		t.Fatalf("tenant A thấy %d bucket, want 1", len(buckets))
	}
	if buckets[0].AvgValue != 42 || buckets[0].N != 1 {
		t.Fatalf("bucket sai: %+v", buckets[0])
	}

	// không token → 401
	req = httptest.NewRequest(http.MethodGet, url, nil)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no-token status = %d, want 401", w.Code)
	}

	// interval != 1h → 400
	req = httptest.NewRequest(http.MethodGet, url+"&interval=1d", nil)
	req.Header.Set("Authorization", "Bearer "+tokA)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("interval=1d status = %d, want 400", w.Code)
	}

	// cửa sổ >365 ngày → 400
	req = httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/api/v1/devices/%d/aggregate?from=%s", a.DeviceID,
			time.Now().Add(-400*24*time.Hour).Format(time.RFC3339)), nil)
	req.Header.Set("Authorization", "Bearer "+tokA)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("window 400d status = %d, want 400", w.Code)
	}
}

// TestMeasurementsWindow90: SPEC §5 — raw measurements chỉ query được
// cửa sổ ≤90 ngày; vượt → 400.
func TestMeasurementsWindow90(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "win90-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base)
	srv := newTestServer(t, appDB, ownerDB)

	tok, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
		Sub: s.UserID, TenantID: s.TenantID, Role: "viewer",
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/api/v1/devices/%d/measurements?from=%s", s.DeviceID,
			time.Now().Add(-91*24*time.Hour).Format(time.RFC3339)), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("window 91d status = %d, want 400", w.Code)
	}

	// cửa sổ trong hạn + sai format → 400
	req = httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/api/v1/devices/%d/measurements?from=abc", s.DeviceID), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("from=abc status = %d, want 400", w.Code)
	}

	// cửa sổ hợp lệ → 200
	req = httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/api/v1/devices/%d/measurements?from=%s", s.DeviceID,
			time.Now().Add(-48*time.Hour).Format(time.RFC3339)), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w = httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid window status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
}

// deviceAPITest helpers: gọi CRUD devices qua JWT admin của tenant (SPEC §5).
func jwtFor(t *testing.T, tenantID int64, role string) string {
	t.Helper()
	tok, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{Sub: 1, TenantID: tenantID, Role: role}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// deviceReq gọi 1 request lên srv với Bearer token, trả recorder.
func deviceReq(t *testing.T, srv *httpapi.Server, method, url, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, url, nil)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	return w
}

// TestDeviceStatusDerivation: status/last_seen derive từ telemetry mới nhất
// (max ts trong measurements) — KHÔNG có cột last_seen. 3 trạng thái:
//
//	unknown (chưa gửi telemetry), online (ts mới trong cửa sổ 5 phút),
//	offline (ts quá cửa sổ). Kèm kiểm tra cô lập tenant: max(ts) của tenant
//	khác không được thấy (RLS measurements policy).
func TestDeviceStatusDerivation(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "devstat-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base) // dev-1, chưa có telemetry
	srv := newTestServer(t, appDB, ownerDB)
	adminTok := jwtFor(t, s.TenantID, "admin")

	type devOut struct {
		ID       int64      `json:"id"`
		Name     string     `json:"name"`
		Status   string     `json:"status"`
		LastSeen *time.Time `json:"last_seen"`
	}
	getDev := func(id int64) devOut {
		t.Helper()
		w := deviceReq(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", id), "", adminTok)
		if w.Code != http.StatusOK {
			t.Fatalf("get %d status = %d (body %s)", id, w.Code, w.Body.String())
		}
		var d devOut
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode get: %v", err)
		}
		return d
	}
	listStatus := func(id int64) devOut {
		t.Helper()
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/devices?limit=200", "", adminTok)
		if w.Code != http.StatusOK {
			t.Fatalf("list status = %d (body %s)", w.Code, w.Body.String())
		}
		var list []devOut
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode list: %v", err)
		}
		for _, d := range list {
			if d.ID == id {
				return d
			}
		}
		t.Fatalf("device %d not in list", id)
		return devOut{}
	}

	// 1. Chưa gửi telemetry → unknown / last_seen null ở CẢ list lẫn detail.
	if d := getDev(s.DeviceID); d.Status != "unknown" || d.LastSeen != nil {
		t.Fatalf("fresh device detail: status=%q last_seen=%v, want unknown/nil", d.Status, d.LastSeen)
	}
	if d := listStatus(s.DeviceID); d.Status != "unknown" || d.LastSeen != nil {
		t.Fatalf("fresh device list: status=%q last_seen=%v, want unknown/nil", d.Status, d.LastSeen)
	}

	// 2. Telemetry mới (now()) → online; last_seen ≈ now.
	if _, err := ownerDB.ExecContext(rContext(),
		`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1, $2, 'temp', 21.5, now())`,
		s.TenantID, s.DeviceID); err != nil {
		t.Fatal(err)
	}
	if d := getDev(s.DeviceID); d.Status != "online" || d.LastSeen == nil {
		t.Fatalf("after fresh telemetry: status=%q last_seen=%v, want online/non-nil", d.Status, d.LastSeen)
	}
	if d := listStatus(s.DeviceID); d.Status != "online" || d.LastSeen == nil {
		t.Fatalf("list after fresh telemetry: status=%q last_seen=%v, want online/non-nil", d.Status, d.LastSeen)
	}

	// 3. Telemetry cũ (ts quá cửa sổ 5 phút) → offline. Ghi thêm row cũ và
	// xoá row mới: max(ts) còn lại là row cũ.
	if _, err := ownerDB.ExecContext(rContext(),
		`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1, $2, 'temp', 19.0, now() - interval '1 hour')`,
		s.TenantID, s.DeviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerDB.ExecContext(rContext(),
		`DELETE FROM measurements WHERE tenant_id = $1 AND device_id = $2 AND ts > now() - interval '5 minutes'`,
		s.TenantID, s.DeviceID); err != nil {
		t.Fatal(err)
	}
	if d := getDev(s.DeviceID); d.Status != "offline" {
		t.Fatalf("after stale telemetry: status=%q, want offline", d.Status)
	}
	if d := listStatus(s.DeviceID); d.Status != "offline" {
		t.Fatalf("list after stale telemetry: status=%q, want offline", d.Status)
	}

	// 4. Tenant khác không nhìn thấy trạng thái/telemetry của tenant này
	// (cross-tenant get đã 404 — RLS measurements cũng không cho leak ts).
	other := seedTenant(t, ownerDB, base+"-other")
	otherTok := jwtFor(t, other.TenantID, "admin")
	w := deviceReq(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", s.DeviceID), "", otherTok)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant get status = %d, want 404", w.Code)
	}
}

// TestDeviceCRUDEndToEnd: SPEC §5 Devices — create/get/list/patch/delete/
// rotate-token full round-trip, cô lập tenant, token chỉ trả 1 lần.
func TestDeviceCRUDEndToEnd(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "devcrude-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base) // có sẵn dev-1 + 1 device token
	srv := newTestServer(t, appDB, ownerDB)
	adminTok := jwtFor(t, s.TenantID, "admin")
	other := seedTenant(t, ownerDB, base+"-other")
	otherTok := jwtFor(t, other.TenantID, "admin")

	// 1. POST /devices → 201 {id, name, token}; token chỉ trả đúng 1 lần.
	w := deviceReq(t, srv, http.MethodPost, "/api/v1/devices", `{"name":"dev-2"}`, adminTok)
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201 (body %s)", w.Code, w.Body.String())
	}
	var created struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if created.Name != "dev-2" || created.Token == "" || created.ID == 0 {
		t.Fatalf("create response %+v", created)
	}
	// token plaintext PHẢI nằm dưới dạng hash trong device_tokens.
	var tokOK bool
	if err := ownerDB.QueryRowContext(rContext(),
		`SELECT EXISTS(SELECT 1 FROM device_tokens WHERE device_id = $1 AND revoked_at IS NULL)`,
		created.ID).Scan(&tokOK); err != nil {
		t.Fatal(err)
	}
	if !tokOK {
		t.Fatal("device token row not saved on create")
	}
	var hash string
	_ = ownerDB.QueryRowContext(rContext(),
		`SELECT token_hash FROM device_tokens WHERE device_id = $1 AND revoked_at IS NULL`,
		created.ID).Scan(&hash)
	if hash == created.Token {
		t.Fatal("token stored in plaintext — phải lưu hash (SPEC §4)")
	}

	// 2. GET /devices/:id — tenant thấy device của mình.
	w = deviceReq(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", created.ID), "", adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("get status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	// Tenant khác → 404 (RLS không thấy).
	if w := deviceReq(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", created.ID), "", otherTok); w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant get status = %d, want 404", w.Code)
	}

	// 3. GET /devices — list chỉ chứa devices tenant hiện tại (dev-1 + dev-2),
	// không leak device của tenant khác.
	w = deviceReq(t, srv, http.MethodGet, "/api/v1/devices?limit=10", "", adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var list []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	names := map[string]bool{}
	for _, d := range list {
		names[d.Name] = true
		if d.ID == other.DeviceID {
			t.Fatalf("list leaked device id %d of other tenant", other.DeviceID)
		}
	}
	if !names["dev-1"] || !names["dev-2"] {
		t.Fatalf("list names %v miss dev-1/dev-2", list)
	}

	// 4. PATCH /devices/:id — đổi tên.
	w = deviceReq(t, srv, http.MethodPatch, fmt.Sprintf("/api/v1/devices/%d", created.ID), `{"name":"dev-2-renamed"}`, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("patch status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	// Tenant khác patch device không thuộc mình → 404.
	if w := deviceReq(t, srv, http.MethodPatch, fmt.Sprintf("/api/v1/devices/%d", created.ID), `{"name":"hack"}`, otherTok); w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant patch status = %d, want 404", w.Code)
	}
	w = deviceReq(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", created.ID), "", adminTok)
	var got struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Name != "dev-2-renamed" {
		t.Fatalf("name after patch = %q", got.Name)
	}

	// 5. POST /devices/:id/rotate-token → 200 {token} mới, hash cũ revoked.
	var oldHash string
	_ = ownerDB.QueryRowContext(rContext(),
		`SELECT token_hash FROM device_tokens WHERE device_id = $1 AND revoked_at IS NULL`,
		created.ID).Scan(&oldHash)
	w = deviceReq(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/devices/%d/rotate-token", created.ID), "", adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("rotate status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var rotated struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rotated); err != nil || rotated.Token == "" {
		t.Fatalf("rotate body %q err %v", w.Body.String(), err)
	}
	if rotated.Token == created.Token {
		t.Fatal("rotate returned same token")
	}
	// hash cũ phải revoked, hash mới active và khác plaintext token.
	// (Lệnh FILTER đặt SAU aggregate trong cùng 1 SELECT — trước đây
	// WHERE đứng trước FROM là syntax lỗi, QueryRow trả err không bắt)
	var revoked, active int
	_ = ownerDB.QueryRowContext(rContext(),
		`SELECT count(*) FILTER (WHERE token_hash = $1 AND revoked_at IS NOT NULL),
		        count(*) FILTER (WHERE revoked_at IS NULL)
		 FROM device_tokens WHERE device_id = $2`, oldHash, created.ID).Scan(&revoked, &active)
	if revoked != 1 {
		t.Fatalf("old hash revoked rows = %d, want 1", revoked)
	}
	if active != 1 {
		t.Fatalf("active hash rows = %d, want 1", active)
	}

	// 6. DELETE /devices/:id → 204, device biến mất, token cascade.
	if w := deviceReq(t, srv, http.MethodDelete, fmt.Sprintf("/api/v1/devices/%d", created.ID), "", adminTok); w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204 (body %s)", w.Code, w.Body.String())
	}
	if w := deviceReq(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/devices/%d", created.ID), "", adminTok); w.Code != http.StatusNotFound {
		t.Fatalf("get after delete status = %d, want 404", w.Code)
	}
	var tokensLeft int
	_ = ownerDB.QueryRowContext(rContext(),
		`SELECT count(*) FROM device_tokens WHERE device_id = $1`, created.ID).Scan(&tokensLeft)
	if tokensLeft != 0 {
		t.Fatalf("device_tokens not cascaded: %d rows left", tokensLeft)
	}
	// delete id không tồn tại → 404.
	if w := deviceReq(t, srv, http.MethodDelete, "/api/v1/devices/99999999", "", adminTok); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing status = %d, want 404", w.Code)
	}
}

// TestRotateTokenKicksEMQXSession: rotate-token phải kick MQTT session đang
// mở của device qua EMQX management API (SPEC §4) — EMQX chỉ check authN lúc
// CONNECT, token revoke một mình không giết session cũ. EMQX giả bằng
// httptest: assert list like_username + kick theo username {t}:{d}. Server
// EMQX chết (error) KHÔNG được fail request — rotate vẫn 200.
func TestRotateTokenKicksEMQXSession(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "kick-rotate-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base) // có sẵn dev-1
	srv := newTestServer(t, appDB, ownerDB)
	adminTok := jwtFor(t, s.TenantID, "admin")

	type kickReq struct {
		method string
		path   string
		query  url.Values
	}
	var (
		mu  sync.Mutex
		got []kickReq
	)
	// EMQX management API giả: 1 session username {tenant}:{device}.
	emqx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, kickReq{r.Method, r.URL.Path, r.URL.Query()})
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v5/clients":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"clientid":"cid-1","username":"` + fmt.Sprintf("%d:%d", s.TenantID, s.DeviceID) + `"}]`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer emqx.Close()
	srv.WithEMQXAPI(emqxclient.New(emqx.URL, "", ""))

	// Rotate → 200 + EMQX nhận list like_username rồi kick đúng clientid.
	w := deviceReq(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/devices/%d/rotate-token", s.DeviceID), "", adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("rotate status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("want 2 request EMQX (list + kick), got %+v", got)
	}
	if got[0].method != http.MethodGet || got[0].query.Get("like_username") != fmt.Sprintf("%d:%d", s.TenantID, s.DeviceID) {
		t.Fatalf("list request %+v", got[0])
	}
	if got[1].method != http.MethodDelete || got[1].path != "/api/v5/clients/cid-1" {
		t.Fatalf("kick request %+v", got[1])
	}

	// EMQX chết → rotate vẫn 200 (kick là best-effort, SPEC §4).
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close() // đóng ngay để mọi request fail connection refused
	srv.WithEMQXAPI(emqxclient.New(dead.URL, "", ""))
	w = deviceReq(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/devices/%d/rotate-token", s.DeviceID), "", adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("rotate với EMQX chết status = %d, want 200 (kick không được fail request)", w.Code)
	}
}

// TestListAlertsHistory: GET /api/v1/alerts — lịch sử alert events của tenant
// hiện tại: list cơ bản, cô lập tenant (RLS), filter resolved, limit/offset,
// filter from/to, và các input rác → 400.
func TestListAlertsHistory(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "list-alerts-" + strings.ToLower(uuid.NewString()[:8])
	a := seedTenant(t, ownerDB, base+"-a")
	b := seedTenant(t, ownerDB, base+"-b")
	srv := newTestServer(t, appDB, ownerDB)

	// 2 rule của tenant A — dedupe (min_interval 0) chỉ cho phép 1 event
	// chưa-resolve mỗi rule, nên phải khác metric_key.
	ruleA := seedAlertRule(t, ownerDB, a, "temp", ">", 40, "critical", 0)
	ruleA2 := seedAlertRule(t, ownerDB, a, "hum", ">", 40, "critical", 0)
	// rule của tenant B — event của B không được leak sang A.
	ruleB := seedAlertRule(t, ownerDB, b, "temp", ">", 40, "critical", 0)

	fire := func(s seed, ruleID int64, key string, value float64) int64 {
		t.Helper()
		topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
		body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic,
			fmt.Sprintf(`{"metric_key":%q,"value":%v}`, key, value))
		req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("ingest status = %d (body %s)", w.Code, w.Body.String())
		}
		var id int64
		if err := ownerDB.QueryRowContext(context.Background(),
			`SELECT id FROM alert_events WHERE rule_id = $1 AND device_id = $2`,
			ruleID, s.DeviceID).Scan(&id); err != nil {
			t.Fatalf("alert event missing: %v", err)
		}
		return id
	}
	idA1 := fire(a, ruleA, "temp", 99)
	idA2 := fire(a, ruleA2, "hum", 98)
	idB := fire(b, ruleB, "temp", 99)

	// mark 1 event của A resolved để test filter resolved.
	if _, err := ownerDB.ExecContext(context.Background(),
		`UPDATE alert_events SET resolved_at = now() WHERE id = $1`, idA1); err != nil {
		t.Fatal(err)
	}

	aTok := jwtFor(t, a.TenantID, "admin")

	t.Run("list chỉ thấy events của tenant, mới nhất trước", func(t *testing.T) {
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/alerts", "", aTok)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d (body %s)", w.Code, w.Body.String())
		}
		var rows []struct {
			ID        int64   `json:"id"`
			MetricKey string  `json:"metric_key"`
			Value     float64 `json:"value"`
			Severity  string  `json:"severity"`
			FiredAt   string  `json:"fired_at"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("len = %d, want 2 (event của tenant B phải bị RLS chặn): %s", len(rows), w.Body.String())
		}
		ids := map[int64]bool{rows[0].ID: true, rows[1].ID: true}
		if !ids[idA1] || !ids[idA2] {
			t.Fatalf("ids = %v, want {%d, %d}", ids, idA1, idA2)
		}
		// ORDER BY fired_at DESC — không assert cứng thứ tự vì 2 event fire
		// cùng giây có thể equal; chỉ cần đủ 2 ids trên.
		for _, r := range rows {
			if (r.MetricKey != "temp" && r.MetricKey != "hum") || r.Severity != "critical" {
				t.Fatalf("row lệch: %+v", r)
			}
		}
		_ = idB // B event đã fire — assert ngầm qua len == 2.
	})

	t.Run("filter resolved=false chỉ thấy event chưa resolved", func(t *testing.T) {
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/alerts?resolved=false", "", aTok)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		var rows []struct {
			ID         int64   `json:"id"`
			ResolvedAt *string `json:"resolved_at"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != idA2 || rows[0].ResolvedAt != nil {
			t.Fatalf("rows = %+v, want chỉ idA2 chưa resolved: %s", rows, w.Body.String())
		}
	})

	t.Run("filter resolved=true", func(t *testing.T) {
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/alerts?resolved=true", "", aTok)
		var rows []struct {
			ID         int64   `json:"id"`
			ResolvedAt *string `json:"resolved_at"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != idA1 || rows[0].ResolvedAt == nil {
			t.Fatalf("rows = %+v, want chỉ idA1 resolved: %s", rows, w.Body.String())
		}
	})

	t.Run("limit/offset phân trang", func(t *testing.T) {
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/alerts?limit=1&offset=1", "", aTok)
		var rows []struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("limit=1&offset=1 len = %d, want 1: %s", len(rows), w.Body.String())
		}
	})

	t.Run("filter from/to", func(t *testing.T) {
		future := time.Now().Add(time.Hour).Format(time.RFC3339)
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/alerts?from="+future, "", aTok)
		var rows []any
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("from = tương lai len = %d, want 0: %s", len(rows), w.Body.String())
		}
		past := time.Now().Add(-time.Hour).Format(time.RFC3339)
		w = deviceReq(t, srv, http.MethodGet, "/api/v1/alerts?from="+past, "", aTok)
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("from = quá khứ len = %d, want 2: %s", len(rows), w.Body.String())
		}
	})

	t.Run("input rác -> 400", func(t *testing.T) {
		for _, q := range []string{
			"/api/v1/alerts?resolved=maybe",
			"/api/v1/alerts?from=not-a-date",
			"/api/v1/alerts?to=not-a-date",
			"/api/v1/alerts?from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z",
		} {
			w := deviceReq(t, srv, http.MethodGet, q, "", aTok)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d, want 400 (body %s)", q, w.Code, w.Body.String())
			}
		}
	})

	t.Run("không token -> 401", func(t *testing.T) {
		w := deviceReq(t, srv, http.MethodGet, "/api/v1/alerts", "", "")
		// deviceReq set header rỗng -> "Bearer " — vẫn phải 401.
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})
}

// seedOfflineRule: rule offline (sentinel metric_key __offline__, op/threshold
// NULL — schema 0005 cho phép).
func seedOfflineRule(t *testing.T, ownerDB *sql.DB, s seed, severity string) int64 {
	t.Helper()
	var id int64
	if err := ownerDB.QueryRowContext(context.Background(),
		`INSERT INTO alert_rules (tenant_id, device_id, metric_key, severity, min_interval_seconds)
		 VALUES ($1, $2, '__offline__', $3, 0) RETURNING id`,
		s.TenantID, s.DeviceID, severity).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// insertMeasurementAt: measurement với ts tuỳ chọn (offline test cần ts quá
// cửa sổ 5 phút).
func insertMeasurementAt(t *testing.T, ownerDB *sql.DB, s seed, key string, v float64, ts time.Time) {
	t.Helper()
	if _, err := ownerDB.ExecContext(context.Background(),
		`INSERT INTO measurements (tenant_id, device_id, metric_key, value, ts) VALUES ($1, $2, $3, $4, $5)`,
		s.TenantID, s.DeviceID, key, v, ts); err != nil {
		t.Fatal(err)
	}
}

func ingestTelemetry(t *testing.T, srv *httpapi.Server, s seed, metric string, v float64) {
	t.Helper()
	topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", s.TenantID, s.DeviceID)
	body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, fmt.Sprintf(`{"metric_key":%q,"value":%v}`, metric, v))
	req := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
}

// TestOfflineAlertLifecycle (SPEC §7): offline → sweeper fire alert mở →
// telemetry trở lại → engine set resolved_at. Lifecycle đầy đủ:
//  1. rule offline + telemetry cũ (quá cửa sổ 5 phút) → sweepTenant fire 1
//     event mở (metric_key __offline__, resolved_at NULL).
//  2. sweep lần 2 dedupe — không fire thêm khi event còn mở.
//  3. ingest telemetry mới → Evaluate resolve event mở (resolved_at NOT NULL)
//     và push SSE.
//  4. device chưa từng gửi telemetry không bị fire.
func TestOfflineAlertLifecycle(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "offline-" + strings.ToLower(uuid.NewString()[:8])
	s := seedTenant(t, ownerDB, base)
	srv := newTestServer(t, appDB, ownerDB)
	ruleID := seedOfflineRule(t, ownerDB, s, "critical")
	ctx := context.Background()

	// 1. telemetry cũ quá cửa sổ → offline.
	insertMeasurementAt(t, ownerDB, s, "temp", 20, time.Now().UTC().Add(-time.Hour))

	sweeper := srv.Sweeper()
	fired, events, err := sweeper.SweepTenant(ctx, s.TenantID)
	if err != nil {
		t.Fatalf("sweepTenant: %v", err)
	}
	if fired != 1 {
		t.Fatalf("fired = %d, want 1", fired)
	}
	if len(events) != 1 || events[0].RuleID != ruleID || events[0].DeviceID != s.DeviceID || events[0].MetricKey != "__offline__" {
		t.Fatalf("event = %+v, want rule %d device %d metric __offline__", events, ruleID, s.DeviceID)
	}
	var openID int64
	if err := ownerDB.QueryRowContext(ctx,
		`SELECT id FROM alert_events WHERE rule_id = $1 AND device_id = $2 AND resolved_at IS NULL`,
		ruleID, s.DeviceID).Scan(&openID); err != nil {
		t.Fatalf("open event missing: %v", err)
	}

	// 2. sweep lại — event còn mở thì dedupe, không fire thêm.
	fired, _, err = sweeper.SweepTenant(ctx, s.TenantID)
	if err != nil {
		t.Fatalf("sweepTenant 2: %v", err)
	}
	if fired != 0 {
		t.Fatalf("fired lần 2 = %d, want 0 (dedupe event mở)", fired)
	}

	// 3. telemetry trở lại → engine resolve event offline đang mở.
	// Engine chạy trong cùng process, cùng server — gọi trực tiếp để assert
	// resolve độc lập với đường webhook.
	ingestTelemetry(t, srv, s, "temp", 21)
	var resolvedAt *time.Time
	if err := ownerDB.QueryRowContext(ctx,
		`SELECT resolved_at FROM alert_events WHERE id = $1`, openID).Scan(&resolvedAt); err != nil {
		t.Fatal(err)
	}
	if resolvedAt == nil {
		t.Fatal("resolved_at IS NULL, want NOT NULL sau telemetry trở lại")
	}

	// 4. device chưa từng gửi telemetry không bị coi offline.
	var dev2 int64
	if err := ownerDB.QueryRowContext(ctx,
		`INSERT INTO devices (tenant_id, name) VALUES ($1, 'dev-never') RETURNING id`,
		s.TenantID).Scan(&dev2); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerDB.ExecContext(ctx,
		`INSERT INTO alert_rules (tenant_id, device_id, metric_key, severity, min_interval_seconds)
		 VALUES ($1, $2, '__offline__', 'warn', 0)`, s.TenantID, dev2); err != nil {
		t.Fatal(err)
	}
	fired, _, err = sweeper.SweepTenant(ctx, s.TenantID)
	if err != nil {
		t.Fatalf("sweepTenant 3: %v", err)
	}
	var n int
	if err := ownerDB.QueryRowContext(ctx,
		`SELECT count(*) FROM alert_events WHERE device_id = $1`, dev2).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 || fired != 0 {
		t.Fatalf("never-seen device: fired = %d, events = %d, want 0/0", fired, n)
	}
}

// TestStreamTicketAuth (SPEC §8): web EventSource không set được header
// Authorization nên xin ticket one-time (TTL 30s) rồi mở stream bằng
// ?ticket=. Flow thật qua HTTP: POST /alerts/tickets (JWT header) →
// GET /alerts/stream?ticket=... → 200 SSE; dùng lại ticket → 401.
func TestStreamTicketAuth(t *testing.T) {
	appDB, ownerDB := startTimescale(t)
	base := "tkt-" + strings.ToLower(uuid.NewString()[:8])
	a := seedTenant(t, ownerDB, base+"-a")
	srv := newTestServer(t, appDB, ownerDB)

	mkTok := func(s seed, role string) string {
		tok, err := auth.SignJWT([]byte("integration-test-secret!!"), auth.Claims{
			Sub: s.UserID, TenantID: s.TenantID, Role: role,
		}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	ts := httptest.NewServer(srv.Routes())
	defer ts.Close()
	sseClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	// 1. POST /alerts/tickets không JWT → 401
	resp, err := http.Post(ts.URL+"/api/v1/alerts/tickets", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-jwt tickets: status = %d, want 401", resp.StatusCode)
	}

	// 2. Xin ticket bằng JWT admin
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/alerts/tickets", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+mkTok(a, "admin"))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("tickets: status = %d (body %s)", resp.StatusCode, body)
	}
	var out struct {
		Ticket    string    `json:"ticket"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(out.Ticket) != 64 || out.ExpiresAt.IsZero() {
		t.Fatalf("ticket/expires_at invalid: len=%d exp=%v", len(out.Ticket), out.ExpiresAt)
	}

	// 3. Mở stream bằng ?ticket= (không header) → 200 SSE, tenant đúng.
	//    Verify tenant bằng cách fire alert cho tenant A và đọc được event.
	streamURL := ts.URL + "/api/v1/alerts/stream?ticket=" + out.Ticket
	streamCtx, stopStream := context.WithCancel(context.Background())
	defer stopStream()
	sreq, err := http.NewRequestWithContext(streamCtx, http.MethodGet, streamURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	sresp, err := sseClient.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	if sresp.StatusCode != http.StatusOK {
		sresp.Body.Close()
		t.Fatalf("stream ticket: status = %d, want 200", sresp.StatusCode)
	}
	if ct := sresp.Header.Get("Content-Type"); ct != "text/event-stream" {
		sresp.Body.Close()
		t.Fatalf("Content-Type = %q", ct)
	}
	// 1 goroutine + 1 bufio.Reader chung cả vòng đời response (gotcha:
	// reader mới mỗi lần đọc sẽ mất dòng đã buffer trong reader cũ).
	lines := make(chan string, 64)
	lerr := make(chan error, 1)
	go func() {
		br := bufio.NewReader(sresp.Body)
		for {
			line, err := br.ReadString(10)
			if line != "" {
				lines <- line
			}
			if err != nil {
				lerr <- err
				return
			}
		}
	}()

	// fire alert tenant A qua ingest để chứng minh stream đúng tenant
	seedAlertRule(t, ownerDB, a, "temp", ">", 40, "critical", 0)
	topic := fmt.Sprintf("tenants/%d/devices/%d/telemetry", a.TenantID, a.DeviceID)
	body := fmt.Sprintf(`{"topic":%q,"payload":%q}`, topic, `{"metric_key":"temp","value":95}`)
	ireq := httptest.NewRequest(http.MethodPost, "/internal/mqtt-ingest", strings.NewReader(body))
	ireq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Routes().ServeHTTP(w, ireq)
	if w.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want 200", w.Code)
	}

	// bỏ qua heartbeat/line rác, chờ đúng event alert trong 5s
	deadline := time.After(5 * time.Second)
	gotAlert := false
	for !gotAlert {
		select {
		case line := <-lines:
			if strings.HasPrefix(line, "event: alert") {
				gotAlert = true
			}
		case err := <-lerr:
			t.Fatalf("stream read: %v", err)
		case <-deadline:
			t.Fatal("no alert event on ticket stream within 5s")
		}
	}
	// 4. Dùng lại ticket đã tiêu → 401. Stream cũ vẫn mở (conn còn sống),
	// request mới đi trên conn khác (DisableKeepAlives). Xong mới dừng
	// stream để handler cũ thoát trước khi ts.Close().
	// (Không đặt Client.Timeout cho request SSE: stream là response vô hạn —
	// Timeout áp dụng cả vòng đọc body, sẽ cắt ngang cả bước 3.)
	// Close body trước khi gọi: server chỉ cancel handler khi conn đóng;
	// nếu chưa đóng, conn cũ còn treo và request sau có thể chờ conn đó
	// (đã treo 600s một lần khi thứ tự này sai).
	sresp.Body.Close()
	rreuse, _ := http.NewRequest(http.MethodGet, streamURL, nil)
	sresp2, err := sseClient.Do(rreuse)
	if err != nil {
		t.Fatal(err)
	}
	sresp2.Body.Close()
	if sresp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket reuse: status = %d, want 401", sresp2.StatusCode)
	}
	stopStream()
}
