package database

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProductionRequiresDatabase(t *testing.T) {
	t.Setenv("READIUM_DEVELOPMENT", "false")
	for _, svc := range []string{"lcp", "lsd"} {
		env := "READIUM_" + strings.ToUpper(svc) + "_DATABASE_FILE"
		old, ok := os.LookupEnv(env)
		if ok {
			t.Setenv(env, old)
			os.Unsetenv(env)
		}
		for _, uri := range []string{"", "sqlite3://:memory:", "postgres://missing-user", "postgres://user:confidential@/missing-host", "not a URL"} {
			if _, err := Open(svc, uri); err == nil || strings.Contains(err.Error(), "confidential") {
				t.Fatalf("expected sanitized rejection for %s", svc)
			}
		}
		t.Setenv(env, filepath.Join(t.TempDir(), "missing"))
		if _, err := Open(svc, "sqlite3://:memory:"); err == nil {
			t.Fatal("ignored missing secret")
		}
	}
}
func TestDialect(t *testing.T) {
	q := "VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	if (DB{}).bind(q) != q || (DB{Postgres: true}).bind(q) != "VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)" {
		t.Fatal("incorrect positional binding")
	}
}
