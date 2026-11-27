package ApiUtils_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/ApiUtils"
	"github.com/chendingplano/shared/go/api/loggerutil"
)

// Exercise the actual initializer: limiting a separate test pool would miss a
// regression where one of the three application pools remains unlimited.
func TestCreatePGDBAppliesPoolLimits(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a local PostgreSQL test database")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
		t.Fatal("TEST_DATABASE_URL must point to a local test database")
	}
	t.Setenv("PG_HOST", u.Hostname())
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	t.Setenv("PG_PORT", port)
	t.Setenv("PG_USER_NAME", u.User.Username())
	password, _ := u.User.Password()
	t.Setenv("PG_PASSWORD", password)
	t.Setenv("PG_DB_NAME", u.Path[1:])
	t.Setenv("PG_DB_NAME_AUTOTESTER", u.Path[1:])
	for _, limit := range []int{2, 0} {
		cfg := ApiTypes.DatabaseConfig{Create: true, MaxConnections: limit}
		if err := ApiUtils.CreatePGDB(loggerutil.CreateDefaultLogger("20261127-467"), &cfg); err != nil {
			t.Fatal(err)
		}
		for name, db := range map[string]*sql.DB{
			"project": cfg.ProjectDBHandle, "shared": cfg.SharedDBHandle, "autotester": cfg.AutotesterDBHandle,
		} {
			t.Run(name+"/"+strconv.Itoa(limit), func(t *testing.T) {
				defer db.Close()
				if got := db.Stats().MaxOpenConnections; got != limit {
					t.Fatalf("pool limit = %d, want %d", got, limit)
				}
				if limit == 0 {
					return
				}
				for i := 0; i < limit; i++ {
					conn, err := db.Conn(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
				}
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				conn, err := db.Conn(ctx)
				if conn != nil {
					conn.Close()
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("pool should wait at capacity, got %v", err)
				}
			})
		}
	}
}
