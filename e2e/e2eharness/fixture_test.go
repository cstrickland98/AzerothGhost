package e2eharness

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/internal/fakesql"
)

// fakeStores points the harness's stores at scripted fake databases for the
// duration of t. Each store gets its own script.
func fakeStores(t *testing.T) (auth, chars, world *fakesql.Script) {
	t.Helper()
	auth, authDSN := fakesql.New()
	chars, charDSN := fakesql.New()
	world, worldDSN := fakesql.New()
	oldDriver, oldA, oldC, oldW := fixtureDriver, AuthDSN, CharDSN, WorldDSN
	fixtureDriver, AuthDSN, CharDSN, WorldDSN = fakesql.Driver, authDSN, charDSN, worldDSN
	t.Cleanup(func() { fixtureDriver, AuthDSN, CharDSN, WorldDSN = oldDriver, oldA, oldC, oldW })
	// Make sure no outer environment switches a store off.
	t.Setenv("E2E_AUTH_DSN", authDSN)
	t.Setenv("E2E_CHAR_DSN", charDSN)
	t.Setenv("E2E_WORLD_DSN", worldDSN)
	return auth, chars, world
}

func TestStoreSelection(t *testing.T) {
	fakeStores(t)
	cfg := FixtureConfig()
	if cfg.AuthDSN != AuthDSN || cfg.CharDSN != CharDSN || cfg.WorldDSN != WorldDSN {
		t.Fatalf("configured: %+v", cfg)
	}
	t.Setenv("E2E_CHAR_DSN", "")
	t.Setenv("E2E_WORLD_DSN", "")
	cfg = FixtureConfig()
	if cfg.AuthDSN == "" || cfg.CharDSN != "" || cfg.WorldDSN != "" {
		t.Fatalf("empty env must switch the store off: %+v", cfg)
	}
	if _, err := OpenCharDB(); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("OpenCharDB: %v", err)
	}
	if _, err := OpenWorldDB(); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("OpenWorldDB: %v", err)
	}
}

func TestStoreSelectionUnsetKeepsDefault(t *testing.T) {
	t.Setenv("E2E_CHAR_DSN", "placeholder") // registers restore of the outer value
	if err := os.Unsetenv("E2E_CHAR_DSN"); err != nil {
		t.Fatal(err)
	}
	if got := storeDSN("E2E_CHAR_DSN", "default-dsn"); got != "default-dsn" {
		t.Fatalf("unset must keep the default, got %q", got)
	}
}

// TestNewFixtureConnectsNothing: building the scenario fixture and taking the
// legacy characters handle opens no connection.
func TestNewFixtureConnectsNothing(t *testing.T) {
	auth, chars, world := fakeStores(t)
	var charDB *sql.DB
	t.Run("scenario", func(t *testing.T) {
		fx, authDB, cdb := openScenarioStores(t)
		if fx == nil || authDB == nil || cdb == nil {
			t.Fatalf("fx=%v auth=%v char=%v", fx, authDB, cdb)
		}
		charDB = cdb
		if auth.Opens() != 1 {
			t.Fatalf("accounts store must connect once, opens=%d", auth.Opens())
		}
		if chars.Opens() != 0 || world.Opens() != 0 {
			t.Fatalf("characters/world must stay lazy: %d/%d", chars.Opens(), world.Opens())
		}
		b := &ScenarioBot{CharDB: cdb, Fx: fx}
		if db, err := b.stateDB(); err != nil || db != cdb {
			t.Fatalf("stateDB: %v %v", db, err)
		}
	})
	if err := charDB.PingContext(context.Background()); err == nil {
		t.Fatal("characters handle must close with the scenario")
	}
}

// TestWorldHandleIsScenarioScoped is the early-Close regression: a subtest
// that first uses the world handle must not close it for later subtests.
func TestWorldHandleIsScenarioScoped(t *testing.T) {
	_, _, world := fakeStores(t)
	var db *sql.DB
	t.Run("scenario", func(t *testing.T) {
		b := &ScenarioBot{Fx: NewFixture(t)}
		t.Run("first-use", func(t *testing.T) {
			db = b.withWorldDB(t)
			if db == nil {
				t.Fatal("no world handle")
			}
		})
		if err := db.PingContext(context.Background()); err != nil {
			t.Fatalf("world handle closed after the subtest: %v", err)
		}
		t.Run("later", func(t *testing.T) {
			if again := b.withWorldDB(t); again != db {
				t.Fatal("handle not reused")
			}
		})
	})
	if err := db.PingContext(context.Background()); err == nil {
		t.Fatal("world handle must close with the scenario")
	}
	if world.Opens() == 0 {
		t.Fatal("world store never connected")
	}
}

func TestExternalWorldDBWins(t *testing.T) {
	_, _, world := fakeStores(t)
	_, mine := fakesql.Open()
	defer mine.Close()
	b := &ScenarioBot{Fx: NewFixture(t), WorldDB: mine}
	if got := b.withWorldDB(t); got != mine {
		t.Fatal("caller-assigned WorldDB must win")
	}
	if world.Opens() != 0 {
		t.Fatal("fixture world store must stay unused")
	}
}

func TestMissingStoresAreNotConfigured(t *testing.T) {
	fakeStores(t)
	t.Setenv("E2E_CHAR_DSN", "")
	t.Setenv("E2E_WORLD_DSN", "")
	fx, _, charDB := openScenarioStores(t)
	if charDB != nil {
		t.Fatal("characters handle must be nil when the store is off")
	}
	b := &ScenarioBot{Fx: fx}
	if _, err := b.stateDB(); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("stateDB: %v", err)
	}
	if _, err := b.worldDB(context.Background()); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("worldDB: %v", err)
	}
	if db := b.withWorldDB(t); db != nil { // degrades: logs, no failure
		t.Fatal("withWorldDB must return nil")
	}
	if _, err := fx.State.LoadCharacter(context.Background(), 1, fixture.FacetMoney); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("LoadCharacter: %v", err)
	}
}

func TestAccountsDBErrors(t *testing.T) {
	auth, _, _ := fakeStores(t)
	auth.PingErr = errors.New("connection refused")
	if _, err := accountsDB(context.Background(), NewFixture(t)); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("unreachable: %v", err)
	}
	t.Setenv("E2E_AUTH_DSN", "")
	if _, err := accountsDB(context.Background(), NewFixture(t)); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("off: %v", err)
	}
	other := fixture.New("control", stubAccounts{}, nil, nil)
	if _, err := accountsDB(context.Background(), other); !errors.Is(err, fixture.ErrUnsupported) {
		t.Fatalf("non-sql: %v", err)
	}
}

type stubAccounts struct{ fixture.Accounts }

func TestHandBuiltBotGetsFallbackFixture(t *testing.T) {
	_, _, world := fakeStores(t)
	_, chars := fakesql.Open()
	defer chars.Close()
	b := &ScenarioBot{CharDB: chars}
	if db, err := b.stateDB(); err != nil || db != chars {
		t.Fatalf("stateDB: %v %v", db, err)
	}
	if b.Fx != nil {
		t.Fatal("stateDB with CharDB set must not build a fixture")
	}
	if db, err := b.worldDB(context.Background()); err != nil || db == nil {
		t.Fatalf("worldDB: %v %v", db, err)
	}
	if b.Fx == nil || !b.Fx.Configured(fixture.StoreState) || b.Fx.Configured(fixture.StoreAccounts) {
		t.Fatalf("fallback fixture: %+v", b.Fx)
	}
	if world.Opens() == 0 {
		t.Fatal("fallback world store not used")
	}
	var nilBot *ScenarioBot
	if _, err := nilBot.stateDB(); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("nil bot: %v", err)
	}
}

// TestUnreachableCharactersFailsFast: with the default DSN but no characters
// database, the read helpers fail on the first use (ErrUnavailable), not
// after their save-and-poll loops.
func TestUnreachableCharactersFailsFast(t *testing.T) {
	_, chars, _ := fakeStores(t)
	chars.PingErr = errors.New("Error 1049: Unknown database 'acore_characters'")
	fx, _, charDB := openScenarioStores(t)
	b := &ScenarioBot{CharDB: charDB, Fx: fx}
	if _, err := b.checkedStateDB(context.Background()); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	chars.PingErr = nil // remembered for the scenario: still unavailable
	if _, err := b.checkedStateDB(context.Background()); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("second: %v", err)
	}

	// Reachable: one connection check, then the same handle.
	_, chars2, _ := fakeStores(t)
	fx2, _, charDB2 := openScenarioStores(t)
	b2 := &ScenarioBot{CharDB: charDB2, Fx: fx2}
	for i := 0; i < 3; i++ {
		if db, err := b2.checkedStateDB(context.Background()); err != nil || db != charDB2 {
			t.Fatalf("reachable: %v %v", db, err)
		}
	}
	if chars2.Opens() != 1 {
		t.Fatalf("opens=%d, want one memoised check", chars2.Opens())
	}

	// A caller-owned handle is not pinged.
	own, ownDB := fakesql.Open()
	defer ownDB.Close()
	own.PingErr = errors.New("would fail")
	b3 := &ScenarioBot{CharDB: ownDB, Fx: fx2}
	if db, err := b3.checkedStateDB(context.Background()); err != nil || db != ownDB {
		t.Fatalf("caller-owned: %v %v", db, err)
	}
}
