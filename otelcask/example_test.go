package otelcask_test

import (
	"database/sql"
	"log"

	"github.com/luminyra/cask"
	"github.com/luminyra/obs/otelcask"
	"github.com/luminyra/obs/telemetry"
)

// ExampleHook traces and measures every statement of a cask database.
func ExampleHook() {
	ins := telemetry.New()
	var pool *sql.DB // opened with your database/sql driver
	db, err := cask.New(pool, cask.Config{Hook: otelcask.Hook(ins)})
	if err != nil {
		log.Fatal(err)
	}
	_ = db
}
