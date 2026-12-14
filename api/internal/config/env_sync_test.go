package config

// TestEnvExampleMatchesConfigFromEnv — chốt contract env để .env.example
// không lệch với code về sau (bài học: JWT_TTL/MQTT_URL từng thiếu trong
// .env.example dù config.FromEnv đã đọc).
//
// Contract (.env.example chia 2 nhóm — xem file):
//   - Nhóm B (Go đọc trực tiếp qua config.FromEnv): mọi key os.Getenv/LookupEnv
//     trong package config PHẢI có mặt trong .env.example.
//   - Nhóm A (compose tự dựng DSN): DATABASE_URL/MIGRATE_DATABASE_URL Go đọc
//     trực tiếp nhưng compose ghép từ POSTGRES_USER/POSTGRES_PASSWORD/
//     APP_DB_PASSWORD — .env.example chỉ khai báo nhóm A.
//   - HTTP_ADDR/PORT có default trong code → exempt.
//   - INGEST_SHARED_SECRET còn được deploy/render-emqx-conf.sh đọc → phải có
//     mặt trong .env.example (check chéo).
//
// Test chạy không cần DB nên nằm trong unit suite (make test / CI `go test ./...`).
import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// getenvRe bắt mọi tên biến trong os.Getenv("X") / os.LookupEnv("X").
var getenvRe = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\("([A-Z0-9_]+)"\)`)

// envKeyRe bắt dòng KEY=... trong file env (bỏ comment/rỗng).
var envKeyRe = regexp.MustCompile(`^([A-Z0-9_]+)=`)

// envVars của package config được code đọc trực tiếp (quét source *.go, không gồm test).
func envVarsFromConfigSource(t *testing.T) map[string]bool {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(".", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]bool{}
	for _, m := range matches {
		if strings.HasSuffix(m, "_test.go") {
			continue
		}
		src, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range getenvRe.FindAllSubmatch(src, -1) {
			vars[string(g[1])] = true
		}
	}
	if len(vars) == 0 {
		t.Fatal("không tìm thấy os.Getenv nào trong config/*.go — regex hoặc cấu trúc package đã đổi, cập nhật test này")
	}
	return vars
}

// envVarsFromFile đọc danh sách key KEY=... từ một file env template.
func envVarsFromFile(t *testing.T, path string) map[string]bool {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("đọc %s: %v", path, err)
	}
	vars := map[string]bool{}
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		if g := envKeyRe.FindStringSubmatch(line); g != nil {
			vars[g[1]] = true
		}
	}
	return vars
}

// repoRoot từ api/internal/config → ../../..
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller thất bại")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
}

// composeBuiltByCompose: nhóm A — Go đọc trực tiếp nhưng compose tự dựng
// từ POSTGRES_USER/POSTGRES_PASSWORD/APP_DB_PASSWORD; .env.example chỉ khai
// báo nhóm A nên các DSN này không cần có mặt trong template.
var composeBuiltByCompose = map[string]string{
	"POSTGRES_USER":     "compose ghép vào DSN",
	"POSTGRES_PASSWORD": "compose ghép vào DSN",
	"APP_DB_PASSWORD":   "compose ghép thành DATABASE_URL (role iotcms_app)",
}

// exempt: biến có default trong code, không cần khai báo trong template.
var exemptFromEnvExample = map[string]string{
	"HTTP_ADDR":            "default :8080 trong code (envOr)",
	"PORT":                 "fallback của HTTP_ADDR trong code (envOr)",
	"DATABASE_URL":         "compose tự dựng từ POSTGRES_USER/PASSWORD + APP_DB_PASSWORD",
	"MIGRATE_DATABASE_URL": "compose tự dựng từ POSTGRES_USER/PASSWORD",
}

func TestEnvExampleMatchesConfigFromEnv(t *testing.T) {
	code := envVarsFromConfigSource(t)
	tpl := envVarsFromFile(t, filepath.Join(repoRoot(t), ".env.example"))

	// 1. Mọi biến Go đọc trực tiếp phải có trong .env.example, trừ exempt.
	var missing []string
	for v := range code {
		if tpl[v] {
			continue
		}
		if _, ok := exemptFromEnvExample[v]; ok {
			continue
		}
		missing = append(missing, v)
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("config.FromEnv đọc nhưng .env.example không khai báo: %v — "+
			"thêm vào .env.example (nhóm B) hoặc thêm vào exemptFromEnvExample nếu có default", missing)
	}

	// 2. Không key mồ côi trong .env.example: phải thuộc nhóm A (compose dựng DSN)
	//    hoặc được code/config đọc.
	compose := envVarsFromFile(t, filepath.Join(repoRoot(t), "deploy", "docker-compose.yml"))
	var orphan []string
	for v := range tpl {
		if _, ok := composeBuiltByCompose[v]; ok {
			continue
		}
		if code[v] || compose[v] {
			continue
		}
		orphan = append(orphan, v)
	}
	sort.Strings(orphan)
	if len(orphan) > 0 {
		t.Errorf("key trong .env.example nhưng không ai dùng (Go config, compose hay compose-built): %v — "+
			"xóa khỏi .env.example hoặc cập nhật check", orphan)
	}

	// 3. Check chéo script deploy: INGEST_SHARED_SECRET được render-emqx-conf.sh
	//    đọc trực tiếp từ shell → phải có trong template (default của script chỉ là fallback).
	src, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "render-emqx-conf.sh"))
	if err != nil {
		t.Fatalf("đọc render-emqx-conf.sh: %v", err)
	}
	if regexp.MustCompile(`INGEST_SHARED_SECRET`).Match(src) && !tpl["INGEST_SHARED_SECRET"] {
		t.Error("render-emqx-conf.sh đọc INGEST_SHARED_SECRET nhưng .env.example thiếu key này")
	}
}

// TestEnvExampleNoDuplicateKeys — file env trùng key: giá trị sau ghi đè trước,
// dễ gây hiểu nhầm khi điền secrets.
func TestEnvExampleNoDuplicateKeys(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(repoRoot(t), ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		g := envKeyRe.FindStringSubmatch(line)
		if g == nil {
			continue
		}
		if seen[g[1]] {
			t.Errorf("key trùng trong .env.example: %s", g[1])
		}
		seen[g[1]] = true
	}
}
