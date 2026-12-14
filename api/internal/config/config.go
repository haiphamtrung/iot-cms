// Package config đọc env config cho api (SPEC §9).
package config

import (
	"fmt"
	"os"
	"time"
)

type Config struct {
	DatabaseURL        string        // role iotcms_app (runtime)
	MigrateDatabaseURL string        // owner (login tra users); rỗng = dùng cùng DatabaseURL
	HTTPAddr           string        // :8080 (HTTP_ADDR, hoặc PORT)
	JWTSecret          []byte        // HS256
	JWTTTL             time.Duration // JWT_TTL, mặc định 24h
	IngestSecret       string        // shared secret webhook /internal/mqtt-ingest; rỗng = tắt
	MQTTURL            string        // broker MQTT (SPEC §9); Go API v1 nhận telemetry qua webhook EMQX nên không bắt buộc
}

func FromEnv() (Config, error) {
	cfg := Config{
		DatabaseURL:        os.Getenv("DATABASE_URL"),
		MigrateDatabaseURL: os.Getenv("MIGRATE_DATABASE_URL"),
		HTTPAddr:           envOr("HTTP_ADDR", ":"+envOr("PORT", "8080")),
		JWTSecret:          []byte(os.Getenv("JWT_SECRET")),
		JWTTTL:             24 * time.Hour,
		IngestSecret:       os.Getenv("INGEST_SHARED_SECRET"),
		MQTTURL:            os.Getenv("MQTT_URL"),
	}
	if v := os.Getenv("JWT_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("JWT_TTL invalid (Go duration, ví dụ 24h): %q", v)
		}
		cfg.JWTTTL = d
	}
	if cfg.DatabaseURL == "" {
		return cfg, fmt.Errorf("DATABASE_URL required")
	}
	if len(cfg.JWTSecret) < 16 {
		return cfg, fmt.Errorf("JWT_SECRET required (>=16 bytes)")
	}
	return cfg, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
