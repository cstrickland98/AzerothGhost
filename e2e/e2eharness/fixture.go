package e2eharness

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control"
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
//
// Test-control port (package fixture/control). When E2E_CONTROL_ADDR is set,
// the State and Spawns stores use the control backend there (token
// E2E_CONTROL_TOKEN) instead of E2E_CHAR_DSN and E2E_WORLD_DSN. Accounts stay
// SQL on E2E_AUTH_DSN unless that variable is set to the empty string; then
// they use the control backend too. Fixture.Kind is "sql", "control" or
// "mixed".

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

// ControlConfig returns the test-control port configuration
// (E2E_CONTROL_ADDR, E2E_CONTROL_TOKEN). An empty Addr means no control port.
func ControlConfig() control.Config {
	return control.Config{Addr: os.Getenv("E2E_CONTROL_ADDR"), Token: os.Getenv("E2E_CONTROL_TOKEN")}
}

// openFixture builds the Fixture of FixtureConfig and ControlConfig without
// any I/O.
func openFixture() *fixture.Fixture {
	cfg := FixtureConfig()
	ccfg := ControlConfig()
	if ccfg.Addr == "" {
		return sqlstore.Open(cfg)
	}
	cl := control.New(ccfg)
	if auth := sqlstore.NewConn(cfg.Driver, cfg.AuthDSN); auth.Configured() {
		return fixture.New("mixed", sqlstore.NewAccounts(auth), cl, cl)
	}
	return fixture.New(control.Kind, cl, cl, cl)
}

// NewFixture returns a Fixture for FixtureConfig and ControlConfig whose
// handles and connections are closed when t (and its subtests) finish. No
// connection is made here.
func NewFixture(t testing.TB) *fixture.Fixture {
	t.Helper()
	fx := openFixture()
	t.Cleanup(func() { _ = fx.Close() })
	return fx
}

// storeHint is the HarnessFailf advice for a store that is not configured.
func storeHint(store string) string {
	switch store {
	case fixture.StoreAccounts:
		return "set E2E_AUTH_DSN, or set E2E_CONTROL_ADDR with E2E_AUTH_DSN empty"
	case fixture.StoreState:
		return "set E2E_CHAR_DSN or E2E_CONTROL_ADDR, or skip this test with the sql tag"
	case fixture.StoreSpawns:
		return "set E2E_WORLD_DSN or E2E_CONTROL_ADDR, or skip this test with the sql tag"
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

// TagSQL is the suite meta tag of oracle-only tests: tests that read the
// characters database directly (bot.CharDB) because no fixture facet covers
// what they check. A run against a backend without SQL state filters them out
// with E2E_SKIP_TAGS=sql. Such a test also calls RequireSQL.
const TagSQL = "sql"

// RequireSQL guards an oracle-only test: it passes when the bot's characters
// database is reachable as SQL (bot.CharDB is set, which NewScenario does
// when the state store is SQL). Otherwise, as in section 4.2 of the fixture
// design: a state store that is switched off fails with HarnessFailf; a
// state store of another kind (the control port) fails with Preconditionf
// ("oracle-only"). It only checks the configuration; a database that is down
// fails later with HarnessFailf.
func RequireSQL(t *testing.T, b *ScenarioBot) {
	t.Helper()
	if b == nil {
		HarnessFailf(t, "RequireSQL: nil bot")
	}
	if b.CharDB != nil {
		return
	}
	fx := b.fixtureOf()
	if !fx.Configured(fixture.StoreState) {
		failStore(t, fixture.StoreState, "oracle-only test (tag "+TagSQL+")", fixture.NotConfiguredError(fixture.StoreState))
	}
	Preconditionf(t, "oracle-only: this test reads the characters database (tag %q), but the state store is %s; filter it with E2E_SKIP_TAGS=%s",
		TagSQL, fx.Kind, TagSQL)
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

// openScenarioStores builds the scenario fixture on t and returns it with the
// legacy handles: authDB and charDB. An SQL accounts store is connected here
// (a missing auth database fails the test at once); authDB is nil when the
// accounts store is the control backend, which dials on first use. charDB is
// lazy, and nil unless the state store is SQL.
func openScenarioStores(t *testing.T) (fx *fixture.Fixture, authDB, charDB *sql.DB) {
	t.Helper()
	fx = NewFixture(t)
	if fx.Configured(fixture.StoreAccounts) && sqlstore.StoreConn(fx.Accounts) == nil {
		return fx, nil, lazyHandle(fx.State)
	}
	authDB, err := accountsDB(context.Background(), fx)
	if err != nil {
		failStore(t, fixture.StoreAccounts, "auth db", err)
	}
	return fx, authDB, lazyHandle(fx.State)
}

// ensureAccounts creates or reuses each identity's account and grants GM
// level 3, through Fx.Accounts.
func ensureAccounts(t *testing.T, fx *fixture.Fixture, idents []BotIdent) {
	t.Helper()
	acc := fx.AccountsStore()
	for _, id := range idents {
		ctx, cancel := opCtx()
		_, err := acc.EnsureAccount(ctx, id.Account, DefaultPassword)
		if err == nil {
			err = acc.SetGMLevel(ctx, id.Account, 3)
		}
		cancel()
		if err != nil {
			failStore(t, fixture.StoreAccounts, "ensure account "+id.Account, err)
		}
	}
}

// fallbackFxMu guards the lazily built Fx of bots constructed without one.
var fallbackFxMu sync.Mutex

// fixtureOf returns b.Fx. A bot built by hand (no Fx) gets one on first use:
//   - Accounts: b.AuthDB, borrowed; else the control backend when accounts
//     are configured on it; else not configured.
//   - State: b.CharDB, borrowed; else the control backend if configured;
//     else not configured.
//   - Spawns: the control backend if configured, else a lazily opened world
//     handle.
//
// Nothing closes what it opens; idle SQL connections time out.
func (b *ScenarioBot) fixtureOf() *fixture.Fixture {
	if b == nil {
		return nil
	}
	fallbackFxMu.Lock()
	defer fallbackFxMu.Unlock()
	if b.Fx != nil {
		return b.Fx
	}
	cfg, ccfg := FixtureConfig(), ControlConfig()
	if ccfg.Addr == "" {
		b.Fx = sqlstore.Assemble(sqlstore.Borrow(b.AuthDB), sqlstore.Borrow(b.CharDB), sqlstore.NewConn(cfg.Driver, cfg.WorldDSN))
		return b.Fx
	}
	cl := control.New(ccfg)
	var (
		acc fixture.Accounts
		st  fixture.State = cl
	)
	kind := control.Kind
	switch {
	case b.AuthDB != nil:
		acc, kind = sqlstore.NewAccounts(sqlstore.Borrow(b.AuthDB)), "mixed"
	case cfg.AuthDSN == "":
		acc = cl
	}
	if b.CharDB != nil {
		st, kind = sqlstore.NewState(sqlstore.Borrow(b.CharDB)), "mixed"
	}
	b.Fx = fixture.New(kind, acc, st, cl)
	return b.Fx
}

// opTimeout bounds one fixture operation issued by a harness helper.
var opTimeout = 15 * time.Second

// opCtx returns a context for one fixture operation.
func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), opTimeout)
}

// stateStore returns the State store the bot's helpers use. A characters
// handle the caller assigned to b.CharDB (one that is not the fixture's own)
// wins and is wrapped as a borrowed SQL store; otherwise it is the fixture's
// State store. The fixture's SQL store checks its connection once per
// scenario, so a missing database fails the first read, not a poll.
func (b *ScenarioBot) stateStore() fixture.State {
	if b == nil {
		return fixture.NotConfigured(fixture.StoreState)
	}
	fx := b.fixtureOf()
	if b.CharDB != nil && b.CharDB != lazyHandle(fx.State) {
		return sqlstore.NewState(sqlstore.Borrow(b.CharDB))
	}
	return fx.StateStore()
}

// spawnsStore returns the Spawns store the bot's spawn helpers use: a world
// handle the caller assigned to b.WorldDB wins (borrowed SQL store), else the
// fixture's Spawns store, which lives as long as the scenario's test, never
// just the subtest that first used it.
func (b *ScenarioBot) spawnsStore() fixture.Spawns {
	if b == nil {
		return fixture.NotConfigured(fixture.StoreSpawns)
	}
	fx := b.fixtureOf()
	if b.WorldDB != nil && b.WorldDB != lazyHandle(fx.Spawns) {
		return sqlstore.NewSpawns(sqlstore.Borrow(b.WorldDB))
	}
	return fx.SpawnsStore()
}

// loadCharacter reads the durable facets f of the bot's character. Store
// errors fail the test per the fixture error contract (failStore); the only
// error returned wraps fixture.ErrNotFound, which the caller owns.
func (b *ScenarioBot) loadCharacter(t *testing.T, f fixture.Facet) (*fixture.Character, error) {
	t.Helper()
	ctx, cancel := opCtx()
	defer cancel()
	ch, err := b.stateStore().LoadCharacter(ctx, fixture.GUID(b.GUID), f)
	if err != nil && !errors.Is(err, fixture.ErrNotFound) {
		failStore(t, fixture.StoreState, "load character", err)
	}
	return ch, err
}

// mustLoadCharacter is loadCharacter that also fails (HarnessFailf) when the
// character is not found: a logged-in bot's character always exists.
func (b *ScenarioBot) mustLoadCharacter(t *testing.T, f fixture.Facet) *fixture.Character {
	t.Helper()
	ch, err := b.loadCharacter(t, f)
	if err != nil {
		HarnessFailf(t, "load character guid=%d: %v", b.GUID, err)
	}
	return ch
}
