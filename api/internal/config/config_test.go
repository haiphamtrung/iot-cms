package config

import (
	"os"
	"testing"
	"time"
)

func TestFromEnvDefaults(t *testing.T) {
	os.Clearenv()
	os.Setenv("DATABASE_URL", "postgres://iotcms_app:x@localhost:5432/iotcms?sslmode=disable")
	os.Setenv("JWT_SECRET", "0123456789abcdef")
	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr mặc định = %q, muốn :8080", cfg.HTTPAddr)
	}
	if cfg.JWTTTL != 24*time.Hour {
		t.Errorf("JWTTTL mặc định = %v, muốn 24h", cfg.JWTTTL)
	}
	if cfg.MQTTURL != "" {
		t.Errorf("MQTTURL rỗng khi không đặt env")
	}
}

func TestFromEnvOverrides(t *testing.T) {
	os.Clearenv()
	os.Setenv("DATABASE_URL", "postgres://iotcms_app:x@localhost:5432/iotcms?sslmode=disable")
	os.Setenv("JWT_SECRET", "0123456789abcdef")
	os.Setenv("PORT", "9090")
	os.Setenv("JWT_TTL", "1h")
	os.Setenv("MQTT_URL", "tcp://emqx:1883")
	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":9090" {
		t.Errorf("PORT phải override HTTPAddr, nhận %q", cfg.HTTPAddr)
	}
	if cfg.JWTTTL != time.Hour {
		t.Errorf("JWT_TTL=1h nhận %v", cfg.JWTTTL)
	}
	if cfg.MQTTURL != "tcp://emqx:1883" {
		t.Errorf("MQTT_URL nhận %q", cfg.MQTTURL)
	}
	// HTTP_ADDR ưu tiên PORT
	os.Setenv("HTTP_ADDR", ":7070")
	cfg, err = FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":7070" {
		t.Errorf("HTTP_ADDR phải ưu tiên PORT, nhận %q", cfg.HTTPAddr)
	}
}

func TestFromEnvInvalid(t *testing.T) {
	os.Clearenv()
	os.Setenv("DATABASE_URL", "postgres://iotcms_app:x@localhost:5432/iotcms?sslmode=disable")
	os.Setenv("JWT_SECRET", "0123456789abcdef")
	os.Setenv("JWT_TTL", "not-a-duration")
	if _, err := FromEnv(); err == nil {
		t.Fatal("JWT_TTL sai format phải trả lỗi")
	}
	os.Setenv("JWT_TTL", "-5m")
	if _, err := FromEnv(); err == nil {
		t.Fatal("JWT_TTL âm phải trả lỗi")
	}
	os.Setenv("JWT_TTL", "")
	os.Clearenv()
	os.Setenv("JWT_SECRET", "short")
	if _, err := FromEnv(); err == nil {
		t.Fatal("JWT_SECRET <16 bytes phải trả lỗi")
	}
	os.Clearenv() // không DATABASE_URL
	if _, err := FromEnv(); err == nil {
		t.Fatal("thiếu DATABASE_URL phải trả lỗi")
	}
}
