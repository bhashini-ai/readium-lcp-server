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

func TestManagedWriterRestrictions(t *testing.T) {
	t.Setenv("READIUM_WRITER", "writer.example.org")
	path := filepath.Join(t.TempDir(), "database.url")
	t.Setenv("READIUM_LCP_DATABASE_FILE", path)
	valid := "postgresql://lcp_app:synthetic@writer.example.org:5433/readium_lcp?sslrootcert=/run/readium/db-ca.pem"
	for from, to := range map[string]string{"lcp_app": "lsd_app", "writer.example.org": "localhost", "5433": "5432", "readium_lcp": "readium_lsd", "db-ca.pem": "db-ca.pem&sslmode=disable"} {
		if err := os.WriteFile(path, []byte(strings.Replace(valid, from, to, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open("lcp", ""); err == nil || !strings.Contains(err.Error(), "approved writer") || strings.Contains(err.Error(), "synthetic") {
			t.Fatal("expected sanitized rejection before connecting", from)
		}
	}
}
