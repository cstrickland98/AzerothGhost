// Package sqlstore is the SQL backend of package fixture: it wraps the
// statements the e2e harness has always run against the AzerothCore auth,
// characters and world databases.
//
// Two layers:
//   - Store types (Accounts, State, Spawns) implement the fixture interfaces
//     and translate errors to the fixture sentinels.
//   - Statement functions (EnsureAccount, SetGM, CharacterMoney, ...) take a
//     Querier and return the raw database/sql errors. The deprecated
//     *sql.DB helpers of package e2eharness delegate to them, so their
//     statements and return values do not change.
//
// Every store reads characters by the low 32 bits of the player GUID.
package sqlstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/go-sql-driver/mysql"
)

// Querier is the subset of *sql.DB and *sql.Tx the statements use.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Kind is the fixture Kind of a Fixture built by this package.
const Kind = "sql"

// Config holds one DSN per store. An empty DSN leaves the store not
// configured. Driver defaults to DefaultDriver.
type Config struct {
	Driver   string
	AuthDSN  string
	CharDSN  string
	WorldDSN string
}

// Open returns a Fixture whose stores open their databases lazily: no I/O
// happens here. Stores with an empty DSN are ErrNotConfigured stubs. Close the
// Fixture to close the handles it opened.
func Open(cfg Config) *fixture.Fixture {
	return assemble(
		NewConn(cfg.Driver, cfg.AuthDSN),
		NewConn(cfg.Driver, cfg.CharDSN),
		NewConn(cfg.Driver, cfg.WorldDSN),
	)
}

// FromDBs returns a Fixture over caller-owned handles; nil handles leave the
// store not configured. Closing the Fixture does not close the handles.
func FromDBs(auth, chars, world *sql.DB) *fixture.Fixture {
	return assemble(Borrow(auth), Borrow(chars), Borrow(world))
}

// Assemble returns a Fixture over the given Conns (nil or not-configured
// Conns become ErrNotConfigured stubs). Closing the Fixture closes the Conns.
func Assemble(auth, chars, world *Conn) *fixture.Fixture {
	return assemble(auth, chars, world)
}

func assemble(auth, chars, world *Conn) *fixture.Fixture {
	var (
		a  fixture.Accounts
		s  fixture.State
		sp fixture.Spawns
	)
	if auth.Configured() {
		a = NewAccounts(auth)
	}
	if chars.Configured() {
		s = NewState(chars)
	}
	if world.Configured() {
		sp = NewSpawns(world)
	}
	return fixture.New(Kind, a, s, sp)
}

// StoreConn returns the Conn behind a store built by this package, or nil
// for any other store (including not-configured stubs).
func StoreConn(store any) *Conn {
	switch s := store.(type) {
	case *Accounts:
		return s.c
	case *State:
		return s.c
	case *Spawns:
		return s.c
	}
	return nil
}

// open returns the pinged handle of c, with ErrNotConfigured naming store.
func open(ctx context.Context, c *Conn, store string) (*sql.DB, error) {
	db, err := c.DB(ctx)
	if err != nil {
		if errors.Is(err, fixture.ErrNotConfigured) {
			return nil, fixture.NotConfiguredError(store)
		}
		return nil, err
	}
	return db, nil
}

// isDuplicate reports a MySQL duplicate-key error (ER_DUP_ENTRY).
func isDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
