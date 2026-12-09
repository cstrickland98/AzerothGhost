package e2eharness

import (
	"context"
	"database/sql"
	"database/sql/driver"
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
	// Make sure no outer environment switches a store off or to a control port.
	t.Setenv("E2E_CONTROL_ADDR", "")
	t.Setenv("E2E_AUTH_DSN", authDSN)
	t.Setenv("E2E_CHAR_DSN", charDSN)
	t.Setenv("E2E_WORLD_DSN", worldDSN)
	return auth, chars, world
}

// spawnQueryStep is one scripted QuerySpawns statement with no rows.
var spawnQueryStep = fakesql.Step{Match: "FROM creature WHERE id=? AND map=?"}

var anyCreature = fixture.SpawnQuery{Kind: fixture.Creature, Entry: 1}

// characterStep is the base LoadCharacter statement for a character that
// exists (account 1, offline, 5 copper).
var characterStep = fakesql.Step{Match: "SELECT account, online, money FROM characters WHERE guid = ?",
	Rows: [][]driver.Value{fakesql.Row(int64(1), int64(0), int64(5))}}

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

// TestNewFixtureConnectsNothing: building the scenario fixture and choosing
// the bot's State store opens no connection.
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
		b := &ScenarioBot{CharDB: cdb, Fx: fx}
		if b.stateStore() != fx.State {
			t.Fatal("the scenario's own characters handle must select the fixture's State store")
		}
		if b.spawnsStore() != fx.Spawns {
			t.Fatal("no WorldDB must select the fixture's Spawns store")
		}
		if chars.Opens() != 0 || world.Opens() != 0 {
			t.Fatalf("characters/world must stay lazy: %d/%d", chars.Opens(), world.Opens())
		}
	})
	if err := charDB.PingContext(context.Background()); err == nil {
		t.Fatal("characters handle must close with the scenario")
	}
}

// TestWorldHandleIsScenarioScoped is the early-Close regression: a subtest
// that first uses the Spawns store must not close it for later subtests.
func TestWorldHandleIsScenarioScoped(t *testing.T) {
	_, _, world := fakeStores(t)
	world.Expect(spawnQueryStep, spawnQueryStep)
	var b *ScenarioBot
	t.Run("scenario", func(t *testing.T) {
		b = &ScenarioBot{Fx: NewFixture(t)}
		for _, name := range []string{"first-use", "later"} {
			t.Run(name, func(t *testing.T) {
				if _, err := b.spawnsStore().QuerySpawns(context.Background(), anyCreature); err != nil {
					t.Fatalf("query: %v", err)
				}
			})
		}
		if world.Opens() != 1 {
			t.Fatalf("one connection for the scenario, opens=%d", world.Opens())
		}
	})
	if _, err := b.spawnsStore().QuerySpawns(context.Background(), anyCreature); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("Spawns store must close with the scenario: %v", err)
	}
	if n := world.Remaining(); n != 0 {
		t.Fatalf("%d statements not run", n)
	}
}

// TestExternalWorldDBWins: a world handle the caller assigned to b.WorldDB is
// used (as a borrowed store) instead of the fixture's.
func TestExternalWorldDBWins(t *testing.T) {
	_, _, world := fakeStores(t)
	mineScript, mine := fakesql.Open()
	defer mine.Close()
	mineScript.Expect(spawnQueryStep)
	b := &ScenarioBot{Fx: NewFixture(t), WorldDB: mine}
	if _, err := b.spawnsStore().QuerySpawns(context.Background(), anyCreature); err != nil {
		t.Fatal(err)
	}
	if mineScript.Remaining() != 0 {
		t.Fatal("caller-assigned WorldDB must win")
	}
	if world.Opens() != 0 {
		t.Fatal("fixture world store must stay unused")
	}
}

// TestExternalCharDBWins: the same for b.CharDB and the State store.
func TestExternalCharDBWins(t *testing.T) {
	_, chars, _ := fakeStores(t)
	mineScript, mine := fakesql.Open()
	defer mine.Close()
	mineScript.Expect(characterStep)
	b := &ScenarioBot{Fx: NewFixture(t), CharDB: mine}
	if _, err := b.stateStore().LoadCharacter(context.Background(), 1, 0); err != nil {
		t.Fatal(err)
	}
	if mineScript.Remaining() != 0 || chars.Opens() != 0 {
		t.Fatal("caller-assigned CharDB must win")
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
	if _, err := b.stateStore().LoadCharacter(context.Background(), 1, fixture.FacetMoney); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("LoadCharacter: %v", err)
	}
	if _, err := b.spawnsStore().QuerySpawns(context.Background(), anyCreature); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("QuerySpawns: %v", err)
	}
	if err := b.spawnsStore().DeleteSpawn(context.Background(), fixture.Creature, 1); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("DeleteSpawn: %v", err)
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

// TestHandBuiltBotGetsFallbackFixture: a bot built without Fx gets one on
// first use that borrows its CharDB and opens the world store lazily.
func TestHandBuiltBotGetsFallbackFixture(t *testing.T) {
	_, _, world := fakeStores(t)
	world.Expect(spawnQueryStep)
	charsScript, chars := fakesql.Open()
	defer chars.Close()
	charsScript.Expect(characterStep)
	b := &ScenarioBot{CharDB: chars}
	if _, err := b.stateStore().LoadCharacter(context.Background(), 1, 0); err != nil {
		t.Fatalf("LoadCharacter: %v", err)
	}
	if b.Fx == nil || !b.Fx.Configured(fixture.StoreState) || b.Fx.Configured(fixture.StoreAccounts) {
		t.Fatalf("fallback fixture: %+v", b.Fx)
	}
	if b.stateStore() != b.Fx.State {
		t.Fatal("the borrowed CharDB is the fallback fixture's State store")
	}
	if _, err := b.spawnsStore().QuerySpawns(context.Background(), anyCreature); err != nil {
		t.Fatalf("QuerySpawns: %v", err)
	}
	if world.Opens() == 0 {
		t.Fatal("fallback world store not used")
	}
	var nilBot *ScenarioBot
	if _, err := nilBot.stateStore().LoadCharacter(context.Background(), 1, 0); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("nil bot: %v", err)
	}
}

// TestUnreachableCharactersFailsFast: with the default DSN but no characters
// database, the first read fails (ErrUnavailable) and the outcome is
// remembered for the scenario, so the read helpers do not poll a dead store.
func TestUnreachableCharactersFailsFast(t *testing.T) {
	_, chars, _ := fakeStores(t)
	chars.PingErr = errors.New("Error 1049: Unknown database 'acore_characters'")
	fx, _, charDB := openScenarioStores(t)
	b := &ScenarioBot{CharDB: charDB, Fx: fx}
	if _, err := b.stateStore().LoadCharacter(context.Background(), 1, 0); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	chars.PingErr = nil // remembered for the scenario: still unavailable
	if _, err := b.stateStore().LoadCharacter(context.Background(), 1, 0); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("second: %v", err)
	}

	// Reachable: one connection check, then reads.
	_, chars2, _ := fakeStores(t)
	chars2.Expect(characterStep, characterStep, characterStep)
	fx2, _, charDB2 := openScenarioStores(t)
	b2 := &ScenarioBot{CharDB: charDB2, Fx: fx2}
	for i := 0; i < 3; i++ {
		if _, err := b2.stateStore().LoadCharacter(context.Background(), 1, 0); err != nil {
			t.Fatalf("reachable: %v", err)
		}
	}
	if chars2.Opens() != 1 {
		t.Fatalf("opens=%d, want one connection", chars2.Opens())
	}
}

func TestInventoryEntryCount(t *testing.T) {
	ch := &fixture.Character{Inventory: []fixture.Item{
		{Entry: 7, Count: 2}, {Entry: 8, Count: 5}, {Entry: 7, Count: 3, Container: 99, Slot: 1},
	}}
	if n := InventoryEntryCount(ch, 7); n != 5 {
		t.Fatalf("got %d", n)
	}
	if n := InventoryEntryCount(nil, 7); n != 0 {
		t.Fatalf("nil: %d", n)
	}
}

func TestNewSpawnID(t *testing.T) {
	snap := SpawnSnapshot{X: 0, Y: 0, IDs: map[uint32]bool{10: true, 50: true}}
	after := []fixture.Spawn{{ID: 10}, {ID: 50, X: 1}}
	if id, n := NewSpawnID(snap, after); id != 0 || n != 0 {
		t.Fatalf("nothing new: %d %d", id, n)
	}
	// One new spawn, with an id lower than an old one: "highest id" would pick 50.
	after = append(after, fixture.Spawn{ID: 20, X: 3, Y: 4})
	if id, n := NewSpawnID(snap, after); id != 20 || n != 1 {
		t.Fatalf("lower new id: %d %d", id, n)
	}
	// Several new: the nearest stored position wins, ties take the highest id.
	after = append(after, fixture.Spawn{ID: 30, X: 1, Y: 1}, fixture.Spawn{ID: 31, X: -1, Y: 1})
	if id, n := NewSpawnID(snap, after); id != 31 || n != 3 {
		t.Fatalf("nearest: %d %d", id, n)
	}
}
