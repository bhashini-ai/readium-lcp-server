// Package database owns the two Readium services' connection and SQL dialect policy.
package database

import (
	"context"
	"database/sql"
	"errors"
	"io/ioutil"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/readium/readium-lcp-server/config"
)

var ErrConflict = errors.New("conflicting or stale operation")
var ErrUnavailable = errors.New("database operation failed")

// DB adapts the stores' fixed SQL literals, never user-supplied SQL or values.
// These queries contain no quoted question marks or PostgreSQL JSON operators.
type DB struct {
	*sql.DB
	Postgres bool
}

func Wrap(db *sql.DB) DB {
	_, pg := db.Driver().(*pq.Driver)
	return DB{db, pg}
}
func (db DB) Driver(uri string) string {
	if db.Postgres {
		return "postgres"
	}
	driver, _ := config.GetDatabase(uri)
	return driver
}

func (db DB) bind(query string) string {
	if !db.Postgres {
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func (db DB) Prepare(q string) (*sql.Stmt, error) { return db.DB.Prepare(db.bind(q)) }
func (db DB) Exec(q string, args ...interface{}) (sql.Result, error) {
	return db.DB.Exec(db.bind(q), args...)
}

// Open never creates a database. A missing secret or wrong service schema is fatal.
func Open(service, configured string) (*sql.DB, error) {
	if service != "lcp" && service != "lsd" {
		return nil, errors.New("unknown service")
	}
	if path, ok := os.LookupEnv("READIUM_" + strings.ToUpper(service) + "_DATABASE_FILE"); ok {
		data, err := ioutil.ReadFile(path)
		if err != nil {
			return nil, errors.New("cannot read database secret")
		}
		configured = strings.TrimSpace(string(data))
	} else if os.Getenv("READIUM_DEVELOPMENT") == "true" && !strings.HasPrefix(configured, "postgres") {
		parts := strings.SplitN(configured, "://", 2)
		if len(parts) != 2 || parts[1] == "" {
			return nil, errors.New("explicit development database required")
		}
		db, err := sql.Open(parts[0], parts[1])
		if err != nil {
			return nil, ErrUnavailable
		}
		if parts[0] == "sqlite3" {
			if !strings.Contains(parts[1], "_journal") {
				_, err = db.Exec("PRAGMA journal_mode = WAL")
			}
			if err != nil {
				db.Close()
				return nil, ErrUnavailable
			}
		}
		return db, nil
	}
	u, err := url.Parse(configured)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || len(u.Path) < 2 || u.User.Username() == "" {
		return nil, errors.New("explicit PostgreSQL URL with user and database required")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("invalid PostgreSQL configuration")
	}
	if writer := os.Getenv("READIUM_WRITER"); writer != "" {
		if u.Hostname() != writer || u.Port() != "5433" || u.User.Username() != service+"_app" ||
			u.Path != "/readium_"+service || len(q) != 1 || len(q["sslrootcert"]) != 1 ||
			q.Get("sslrootcert") != "/run/readium/db-ca.pem" {
			return nil, errors.New("expected the approved writer, service role, database and CA")
		}
	}
	if u.Hostname() == "" && !strings.HasPrefix(q.Get("host"), "/") {
		return nil, errors.New("explicit PostgreSQL host required")
	}
	if u.Hostname() != "" {
		if _, present := q["host"]; present {
			return nil, errors.New("ambiguous PostgreSQL host")
		}
		q.Set("sslmode", "verify-full")
	}
	q.Set("connect_timeout", "5")
	q.Set("statement_timeout", "15000")
	q.Set("lock_timeout", "3000")
	q.Set("idle_in_transaction_session_timeout", "15000")
	q.Set("application_name", "readium_"+service)
	u.RawQuery = q.Encode()
	connector, err := pq.NewConnector(u.String())
	if err != nil {
		return nil, ErrUnavailable
	}
	connector.Dialer(deadlineDialer{})
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := CheckWriter(ctx, db, service); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func CheckWriter(ctx context.Context, db *sql.DB, service string) error {
	var ok bool
	err := db.QueryRowContext(ctx, "SELECT NOT pg_is_in_recovery() AND NOT current_setting('transaction_read_only')::boolean FROM readium_schema WHERE service=$1 AND version=1", service).Scan(&ok)
	if err != nil || !ok {
		return errors.New("writable PostgreSQL primary and matching Readium schema v1 required")
	}
	return nil
}

// Bound network stalls even if the former primary stops responding mid-query.
type deadlineDialer struct{}
type conn struct{ net.Conn }

func (deadlineDialer) Dial(network, address string) (net.Conn, error) {
	return deadlineDialer{}.DialTimeout(network, address, 5*time.Second)
}
func (deadlineDialer) DialTimeout(network, address string, d time.Duration) (net.Conn, error) {
	c, err := net.DialTimeout(network, address, d)
	if err != nil {
		return nil, err
	}
	return conn{c}, nil
}
func (c conn) Read(b []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}
func (c conn) Write(b []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}
