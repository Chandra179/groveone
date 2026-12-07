package store

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// ValidatePostgresDSN rejects file paths, implicit connection defaults and
// non-TLS remote connections. Plain TCP is allowed for loopback development.
func ValidatePostgresDSN(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || u.Path == "" || u.Path == "/" || u.User == nil || u.User.Username() == "" {
		return errors.New("must be a PostgreSQL URL including host, database and user")
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return errors.New("has invalid PostgreSQL connection options")
	}
	// Don't permit query-string overrides of the validated host.
	for _, key := range []string{"host", "hostaddr", "port", "dbname", "database", "service", "servicefile", "user"} {
		if _, ok := params[key]; ok {
			return errors.New("put database connection identity in the PostgreSQL URL, not its query parameters")
		}
	}
	mode := params.Get("sslmode")
	switch mode {
	case "require", "verify-ca", "verify-full":
	case "disable":
		host := u.Hostname()
		if host != "localhost" && !net.ParseIP(host).IsLoopback() {
			return errors.New("remote PostgreSQL connections require TLS")
		}
	default:
		return errors.New("set sslmode to require or verify-full (disable only for local testing)")
	}
	if len(params["sslmode"]) != 1 {
		return errors.New("specify sslmode exactly once")
	}
	return nil
}

// NewPostgres opens a bounded database/sql pool using pgx. The query mode
// avoids session-local prepared statements when using a transaction pooler.
func NewPostgres(ctx context.Context, dsn string) (*sql.DB, error) {
	if err := ValidatePostgresDSN(dsn); err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// Driver parse errors may include the DSN and password.
		return nil, errors.New("invalid PostgreSQL connection options")
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(2 * time.Minute)
	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		// A pgx authentication/configuration error can include connection details.
		return nil, errors.New("cannot connect to PostgreSQL; check the URL, credentials and network")
	}
	return db, nil
}
