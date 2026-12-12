// Package config đọc env config cho api (SPEC §9).
package config

import (
	"fmt"
	"os"
	"time"
)

type Config struct {
	DatabaseURL string        // role iotcms_app (runtime)
	HTTPAddr    string        // :8080
	JWTSecret   []byte        // HS256
	JWTTTL      time.Duration // mặc định 24h
}

func FromEnv() (Config, error) {
	cfg := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		HTTPAddr:    envOr("HTTP_ADDR", ":8080"),
		JWTSecret:   []byte(os.Getenv("JWT_SECRET")),
		JWTTTL:      24 * time.Hour,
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