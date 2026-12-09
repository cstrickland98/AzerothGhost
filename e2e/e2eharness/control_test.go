package e2eharness

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control/stub"
	"github.com/azerothcore/AzerothGhost/e2e/internal/fakesql"
)

// withControl starts a stub control port and points E2E_CONTROL_* at it.
func withControl(t *testing.T) *stub.Server {
	t.Helper()
	s, err := stub.Start("tok")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Setenv("E2E_CONTROL_ADDR", s.Addr())
	t.Setenv("E2E_CONTROL_TOKEN", "tok")
	return s
}

func TestControlStoreSelection(t *testing.T) {
	auth, chars, world := fakeStores(t)
	withControl(t)

	fx := NewFixture(t)
	if fx.Kind != "mixed" {
		t.Fatalf("kind %q", fx.Kind)
	}
	if _, ok := fx.State.(*control.Client); !ok {
		t.Fatalf("state store %T", fx.State)
	}
	if _, ok := fx.Spawns.(*control.Client); !ok {
		t.Fatalf("spawns store %T", fx.Spawns)
	}
	if _, ok := fx.Accounts.(*control.Client); ok {
		t.Fatal("accounts stay SQL while E2E_AUTH_DSN is not empty")
	}

	t.Setenv("E2E_AUTH_DSN", "")
	fx = NewFixture(t)
	if fx.Kind != control.Kind {
		t.Fatalf("kind %q", fx.Kind)
	}
	if _, ok := fx.Accounts.(*control.Client); !ok {
		t.Fatalf("accounts store %T", fx.Accounts)
	}
	if auth.Opens()+chars.Opens()+world.Opens() != 0 {
		t.Fatal("no SQL store may be used")
	}
}

// TestControlScenarioAccounts: with every store on the control port,
// scenario setup needs no database at all.
func TestControlScenarioAccounts(t *testing.T) {
	fakeStores(t)
	s := withControl(t)
	t.Setenv("E2E_AUTH_DSN", "")
	fx, authDB, charDB := openScenarioStores(t)
	if authDB != nil || charDB != nil {
		t.Fatalf("no SQL handles expected: %v %v", authDB, charDB)
	}
	ensureAccounts(t, fx, []BotIdent{{Account: "ctl1"}})
	ops := s.Ops()
	if len(ops) != 3 || ops[1] != control.OpEnsureAccount || ops[2] != control.OpSetGMLevel {
		t.Fatalf("ops %v", ops)
	}
}

func TestControlReadAndSpawnHelpers(t *testing.T) {
	fakeStores(t)
	s := withControl(t)
	fx := NewFixture(t)
	const guid = 0x77
	s.AddCharacter(1, guid)
	_ = s.Live(guid, func(ch *fixture.Character) {
		ch.Inventory = []fixture.Item{{GUID: 1, Entry: 25, Count: 2}, {GUID: 2, Entry: 25, Count: 1}}
		ch.Quests = map[uint32]fixture.Quest{9: {Rewarded: true}, 10: {Status: QuestStatusIncomplete, InLog: true}}
	})
	b := &ScenarioBot{Session: &Session{GUID: guid}, Fx: fx}
	if n := b.InventoryCountNoSave(t, 25); n != 0 {
		t.Fatalf("unsaved inventory visible: %d", n)
	}
	_ = s.Save(guid)
	if n := b.InventoryCountNoSave(t, 25); n != 3 {
		t.Fatalf("inventory %d", n)
	}
	if st, ok := b.QuestStatus(t, 10); !ok || st != QuestStatusIncomplete {
		t.Fatalf("quest 10: %d %v", st, ok)
	}
	if _, ok := b.QuestStatus(t, 9); ok {
		t.Fatal("a rewarded-only quest is not in the log")
	}

	id := s.AddSpawn(fixture.Creature, fixture.Spawn{Entry: 7, Map: 0})
	if got := b.querySpawns(t, fixture.SpawnQuery{Kind: fixture.Creature, Entry: 7}); len(got) != 1 || got[0].ID != id {
		t.Fatalf("spawns %+v", got)
	}
	b.DespawnCreatureSpawn(t, id) // no world socket: store delete only
	if got := b.querySpawns(t, fixture.SpawnQuery{Kind: fixture.Creature, Entry: 7}); len(got) != 0 {
		t.Fatalf("after despawn %+v", got)
	}
}

// TestRequireSQL: an SQL state store passes; with the control port the
// scenario has no characters handle (RequireSQL would fail it as
// oracle-only).
func TestRequireSQL(t *testing.T) {
	fakeStores(t)
	_, _, charDB := openScenarioStores(t)
	RequireSQL(t, &ScenarioBot{CharDB: charDB}) // must not fail
	withControl(t)
	if _, _, charDB := openScenarioStores(t); charDB != nil {
		t.Fatal("control state store must not yield a characters handle")
	}
}

// TestRequireSQLFails runs RequireSQL in a child process (it ends the test
// with Fatalf) for a switched-off state store (harness failure) and a
// control state store (precondition, oracle-only).
func TestRequireSQLFails(t *testing.T) {
	if mode := os.Getenv("E2E_REQUIRESQL_CHILD"); mode != "" {
		fakeStores(t)
		if mode == "off" {
			t.Setenv("E2E_CHAR_DSN", "")
		} else {
			withControl(t)
		}
		fx, _, charDB := openScenarioStores(t)
		RequireSQL(t, &ScenarioBot{CharDB: charDB, Fx: fx})
		return
	}
	for mode, want := range map[string]string{
		"off":     e2eFailPrefix + "harness: oracle-only test (tag sql): needs the state store",
		"control": e2eFailPrefix + "precondition: oracle-only: this test reads the characters database (tag \"sql\"), but the state store is mixed",
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRequireSQLFails$", "-test.count=1")
		cmd.Env = append(os.Environ(), "E2E_REQUIRESQL_CHILD="+mode)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), want) {
			t.Fatalf("%s: err=%v, output lacks %q:\n%s", mode, err, want, out)
		}
	}
}

// TestControlHandBuiltBot: a hand-built bot borrows its CharDB and uses the
// control port for spawns.
func TestControlHandBuiltBot(t *testing.T) {
	fakeStores(t)
	s := withControl(t)
	_, chars := fakesql.Open()
	defer chars.Close()
	b := &ScenarioBot{CharDB: chars}
	fx := b.fixtureOf()
	if fx.Kind != "mixed" || fx.Configured(fixture.StoreAccounts) {
		t.Fatalf("fallback: kind=%q accounts=%v", fx.Kind, fx.Configured(fixture.StoreAccounts))
	}
	if _, ok := b.stateStore().(*control.Client); ok {
		t.Fatal("the bot's CharDB must win")
	}
	s.AddSpawn(fixture.GameObject, fixture.Spawn{Entry: 3})
	got, err := b.spawnsStore().QuerySpawns(context.Background(), fixture.SpawnQuery{Kind: fixture.GameObject, Entry: 3})
	if err != nil || len(got) != 1 {
		t.Fatalf("control spawns: %v %v", got, err)
	}
	_ = fx.Close()
}
