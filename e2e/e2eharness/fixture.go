package e2eharness

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/sqlstore"
)

// Store selection.
//
// Each store is backed by SQL on its DSN variable (AuthDSN, CharDSN,
// WorldDSN, defaulted from E2E_AUTH_DSN, E2E_CHAR_DSN, E2E_WORLD_DSN). Because
// the variables have defaults, "unset" cannot mean "off": a store is off (not
// configured) only when its environment variable is set to the empty string.
// Stock AzerothCore runs therefore behave as before.
//
// Stores open lazily. NewScenario and OpenTestDBs connect only to the auth
// database; the characters and world handles connect on first use, so a
// server without those databases still runs every test that does not read
// them.

// fixtureDriver is the database/sql driver of harness-opened stores. Tests
// swap it for a scripted driver.
var fixtureDriver = sqlstore.DefaultDriver

// storeDSN returns value, or "" when the environment variable key is set to
// the empty string (store explicitly off).
func storeDSN(key, value string) string {
	if v, ok := os.LookupEnv(key); ok && v == "" {
		return ""
	}
	return value
}

// FixtureConfig returns the SQL backend configuration the harness uses, after
// store selection. An empty DSN means the store is not configured.
func FixtureConfig() sqlstore.Config {
	return sqlstore.Config{
		Driver:   fixtureDriver,
		AuthDSN:  storeDSN("E2E_AUTH_DSN", AuthDSN),
		CharDSN:  storeDSN("E2E_CHAR_DSN", CharDSN),
		WorldDSN: storeDSN("E2E_WORLD_DSN", WorldDSN),
	}
}

// NewFixture returns a Fixture for FixtureConfig whose handles are closed when
// t (and its subtests) finish. No connection is made here.
func NewFixture(t testing.TB) *fixture.Fixture {
	t.Helper()
	fx := sqlstore.Open(FixtureConfig())
	t.Cleanup(func() { _ = fx.Close() })
	return fx
}

// storeHint is the HarnessFailf advice for a store that is not configured.
func storeHint(store string) string {
	switch store {
	case fixture.StoreAccounts:
		return "set E2E_AUTH_DSN"
	case fixture.StoreState:
		return "set E2E_CHAR_DSN, or skip this test with the sql tag"
	case fixture.StoreSpawns:
		return "set E2E_WORLD_DSN, or skip this test with the sql tag"
	}
	return "configure it"
}

// failStore fails the test for a store error per the fixture error contract:
// ErrUnsupported is a precondition (oracle-only); everything else that
// reaches here (ErrNotConfigured, ErrUnavailable, driver errors) is a
// harness failure. store names the store for the configuration hint.
func failStore(t *testing.T, store, what string, err error) {
	t.Helper()
	switch {
	case errors.Is(err, fixture.ErrNotConfigured):
		HarnessFailf(t, "%s: needs the %s store (%v); %s", what, store, err, storeHint(store))
	case errors.Is(err, fixture.ErrUnsupported):
		Preconditionf(t, "oracle-only: %s: %v", what, err)
	default:
		HarnessFailf(t, "%s: %v", what, err)
	}
}

// accountsDB returns the pinged auth handle of fx.
func accountsDB(ctx context.Context, fx *fixture.Fixture) (*sql.DB, error) {
	c := sqlstore.StoreConn(fx.Accounts)
	if c == nil {
		if fx.Configured(fixture.StoreAccounts) {
			return nil, fmt.Errorf("%w: accounts store is %s, not sql", fixture.ErrUnsupported, fx.Kind)
		}
		return nil, fixture.NotConfiguredError(fixture.StoreAccounts)
	}
	db, err := c.DB(ctx)
	if errors.Is(err, fixture.ErrNotConfigured) {
		return nil, fixture.NotConfiguredError(fixture.StoreAccounts)
	}
	return db, err
}

// lazyHandle returns the not-yet-connected *sql.DB of an SQL store, or nil
// when the store is not configured or not SQL.
func lazyHandle(store any) *sql.DB {
	return sqlstore.StoreConn(store).Handle()
}

// openScenarioStores builds the scenario fixture on t, connects the accounts
// store, and returns the legacy handles: authDB (connected) and charDB
// (lazy; nil if the state store is not configured).
func openScenarioStores(t *testing.T) (fx *fixture.Fixture, authDB, charDB *sql.DB) {
	t.Helper()
	fx = NewFixture(t)
	authDB, err := accountsDB(context.Background(), fx)
	if err != nil {
		failStore(t, fixture.StoreAccounts, "auth db", err)
	}
	return fx, authDB, lazyHandle(fx.State)
}

// fallbackFxMu guards the lazily built Fx of bots constructed without one.
var fallbackFxMu sync.Mutex

// fixtureOf returns b.Fx. A bot built by hand (no Fx) gets one on first use:
// it borrows b.AuthDB and b.CharDB and owns a lazily opened world handle.
// Nothing closes that world handle; its idle connections time out.
func (b *ScenarioBot) fixtureOf() *fixture.Fixture {
	if b == nil {
		return nil
	}
	fallbackFxMu.Lock()
	defer fallbackFxMu.Unlock()
	if b.Fx == nil {
		cfg := FixtureConfig()
		b.Fx = sqlstore.Assemble(sqlstore.Borrow(b.AuthDB), sqlstore.Borrow(b.CharDB), sqlstore.NewConn(cfg.Driver, cfg.WorldDSN))
	}
	return b.Fx
}

// stateDB returns the characters handle for the legacy read helpers:
// b.CharDB, else the State store's handle. Errors wrap ErrNotConfigured.
func (b *ScenarioBot) stateDB() (*sql.DB, error) {
	if b == nil {
		return nil, fixture.NotConfiguredError(fixture.StoreState)
	}
	if b.CharDB != nil {
		return b.CharDB, nil
	}
	if db := lazyHandle(b.fixtureOf().State); db != nil {
		return db, nil
	}
	return nil, fixture.NotConfiguredError(fixture.StoreState)
}

// charDB is checkedStateDB that fails the test (HarnessFailf) instead of a
// nil dereference or a slow poll against a missing database.
func (b *ScenarioBot) charDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := b.checkedStateDB(context.Background())
	if err != nil {
		failStore(t, fixture.StoreState, "characters db", err)
	}
	return db
}

// checkedStateDB is stateDB plus one connection check when the handle is the
// fixture's own lazy handle (memoised by the store, so one ping per
// scenario). Caller-owned handles are not checked, as before. Errors wrap
// ErrNotConfigured or ErrUnavailable.
func (b *ScenarioBot) checkedStateDB(ctx context.Context) (*sql.DB, error) {
	db, err := b.stateDB()
	if err != nil {
		return nil, err
	}
	if b.Fx != nil {
		if c := sqlstore.StoreConn(b.Fx.State); c != nil && c.Handle() == db {
			if _, err := c.DB(ctx); err != nil {
				return nil, err
			}
		}
	}
	return db, nil
}

// worldDB returns the world handle for spawn-id capture and cleanup:
// b.WorldDB if set (by the caller or a previous call), else the Spawns
// store's handle, connected once and owned by the fixture. The handle lives
// as long as the fixture (the scenario's test), never just the calling
// subtest. Errors wrap ErrNotConfigured or ErrUnavailable.
func (b *ScenarioBot) worldDB(ctx context.Context) (*sql.DB, error) {
	if b == nil {
		return nil, fixture.NotConfiguredError(fixture.StoreSpawns)
	}
	if b.WorldDB != nil {
		return b.WorldDB, nil
	}
	c := sqlstore.StoreConn(b.fixtureOf().Spawns)
	if c == nil {
		return nil, fixture.NotConfiguredError(fixture.StoreSpawns)
	}
	db, err := c.DB(ctx)
	if err != nil {
		if errors.Is(err, fixture.ErrNotConfigured) {
			return nil, fixture.NotConfiguredError(fixture.StoreSpawns)
		}
		return nil, err
	}
	b.WorldDB = db
	return db, nil
}
