package goose

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/loggerutil"
	_ "github.com/lib/pq"
)

func TestConcurrentMigrationStartup(t *testing.T) {
	dsn := os.Getenv("GOOSE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("GOOSE_TEST_POSTGRES_DSN is not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	schema := fmt.Sprintf("goose_concurrency_%d", time.Now().UnixNano())
	if _, err = db.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer db.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
	fsys := fstest.MapFS{"00001_test.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT pg_sleep(0.4);\nCREATE TABLE " + schema + ".created_once (id integer);\n-- +goose Down\nDROP TABLE " + schema + ".created_once;\n")}}
	cfg := ApiTypes.MigrationConfig{TableName: schema + ".versions", MigrationsFS: fsys}
	const workers = 4
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			m, e := NewWithDB(db, ApiTypes.PgName, cfg, loggerutil.CreateDefaultLogger("20261202-381"))
			if e == nil {
				e = m.Up(ctx)
			}
			errs <- e
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent startup failed: %v", err)
		}
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+schema+".versions WHERE version_id = 1 AND is_applied").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("migration recorded %d times, want 1", count)
	}
}
