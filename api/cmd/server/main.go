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
	// v1: dùng cùng DSN; khi deploy thật có thể tách owner role qua MIGRATE_DATABASE_URL.
	srv := httpapi.NewServer(appDB, appDB, cfg.JWTSecret, cfg.JWTTTL)

	log.Printf("iot-cms api listening on %s", cfg.HTTPAddr)
	if err := http.ListenAndServe(cfg.HTTPAddr, srv.Routes()); err != nil {
		log.Fatal(err)
	}
}