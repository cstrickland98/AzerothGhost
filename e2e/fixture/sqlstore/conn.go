package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// DefaultDriver is the database/sql driver name used for DSNs.
const DefaultDriver = "mysql"

// idleTimeout bounds how long an idle connection of a harness-owned handle
// stays open. It keeps a handle that nobody closes (a hand-built bot's) from
// holding server connections for the rest of the run.
const idleTimeout = 30 * time.Second

// Conn is a lazily opened database handle for one store.
//
//   - A Conn from NewConn owns its handle: it is created on first use and
//     closed by Close. An empty DSN means the store is not configured.
//   - A Conn from Borrow wraps a caller-owned *sql.DB; Close does not close
//     it. A nil *sql.DB means the store is not configured.
//
// Handle creates the *sql.DB without any I/O (sql.Open never connects). DB
// additionally pings once; the outcome, failure included, is remembered, so a
// missing database costs one failed connection per Conn, not one per call.
// A Conn is safe for concurrent use.
type Conn struct {
	driver string
	dsn    string
	owned  bool

	mu      sync.Mutex
	db      *sql.DB
	openErr error
	pinged  bool
	pingErr error
	closed  bool
}

// NewConn returns an owned, unopened Conn for dsn on the given driver
// (DefaultDriver if empty). dsn == "" yields a not-configured Conn.
func NewConn(driver, dsn string) *Conn {
	if driver == "" {
		driver = DefaultDriver
	}
	return &Conn{driver: driver, dsn: dsn, owned: true}
}

// Borrow wraps a caller-owned handle. The handle is assumed to be reachable
// (callers today Ping before handing it over), so DB does not ping it again.
func Borrow(db *sql.DB) *Conn {
	return &Conn{db: db, pinged: db != nil}
}

// Configured reports whether the Conn has a DSN or a borrowed handle.
func (c *Conn) Configured() bool {
	if c == nil {
		return false
	}
	return c.dsn != "" || (!c.owned && c.db != nil)
}

// Handle returns the *sql.DB, creating it on first use without connecting.
// It returns nil when the Conn is not configured, was closed, or the driver
// rejected the DSN.
func (c *Conn) Handle() *sql.DB {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db, _ := c.handleLocked()
	return db
}

func (c *Conn) handleLocked() (*sql.DB, error) {
	if c.closed {
		return nil, fmt.Errorf("%w: handle closed", fixture.ErrUnavailable)
	}
	if c.db != nil {
		return c.db, nil
	}
	if !c.owned || c.dsn == "" {
		return nil, errNotConfigured
	}
	if c.openErr != nil {
		return nil, c.openErr
	}
	db, err := sql.Open(c.driver, c.dsn)
	if err != nil {
		c.openErr = Unavailable(err)
		return nil, c.openErr
	}
	db.SetConnMaxIdleTime(idleTimeout)
	c.db = db
	return db, nil
}

// errNotConfigured is translated to the store's name by the store.
var errNotConfigured = fixture.ErrNotConfigured

// DB returns the handle after a successful ping. Errors wrap
// fixture.ErrNotConfigured or fixture.ErrUnavailable.
func (c *Conn) DB(ctx context.Context) (*sql.DB, error) {
	if c == nil {
		return nil, errNotConfigured
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db, err := c.handleLocked()
	if err != nil {
		return nil, err
	}
	if !c.pinged {
		if err := db.PingContext(ctx); err != nil {
			// A cancelled or expired ctx says nothing about the backend: do
			// not remember it.
			if ctx.Err() != nil {
				return nil, Unavailable(err)
			}
			c.pingErr = Unavailable(err)
		}
		c.pinged = true
	}
	if c.pingErr != nil {
		return nil, c.pingErr
	}
	return db, nil
}

// Close closes an owned handle; a borrowed one is left open. Later calls to
// Handle return nil and DB returns ErrUnavailable.
func (c *Conn) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	db := c.db
	c.db = nil
	if c.owned && db != nil {
		return db.Close()
	}
	return nil
}

// Unavailable wraps a driver or transport error with fixture.ErrUnavailable.
// nil stays nil; errors that already carry a fixture sentinel are returned
// unchanged.
func Unavailable(err error) error {
	if err == nil {
		return nil
	}
	for _, s := range []error{
		fixture.ErrUnavailable, fixture.ErrNotConfigured, fixture.ErrUnsupported, fixture.ErrNotFound,
		fixture.ErrExists, fixture.ErrMismatch, fixture.ErrOnline, fixture.ErrHasCharacters,
	} {
		if errors.Is(err, s) {
			return err
		}
	}
	return fmt.Errorf("%w: %w", fixture.ErrUnavailable, err)
}
