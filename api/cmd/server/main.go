package main

import (
	"log"
	"net/http"

	"github.com/haiphamtrung/iot-cms/api/internal/config"
	"github.com/haiphamtrung/iot-cms/api/internal/db"
	"github.com/haiphamtrung/iot-cms/api/internal/httpapi"

	_ "github.com/lib/pq" // driver "postgres"
)

func main() {
	cfg, err := config.FromEnv()
	if err != nil {
		log.Fatal(err)
	}
	appDB, err := db.Open("postgres", cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	// ADR-0003: DATABASE_URL (runtime) PHẢI là role iotcms_app — khác owner để
	// RLS/FORCE có hiệu lực. MIGRATE_DATABASE_URL (owner, nếu đặt) cho các
	// query trước-tenant-context (login tra users theo email toàn cục).
	ownerDB := appDB
	if cfg.MigrateDatabaseURL != "" {
		ownerDB, err = db.Open("postgres", cfg.MigrateDatabaseURL)
		if err != nil {
			log.Fatal(err)
		}
	}
	srv := httpapi.NewServer(appDB, ownerDB, cfg.JWTSecret, cfg.JWTTTL, cfg.IngestSecret)

	log.Printf("iot-cms api listening on %s", cfg.HTTPAddr)
	if err := http.ListenAndServe(cfg.HTTPAddr, srv.Routes()); err != nil {
		log.Fatal(err)
	}
}
