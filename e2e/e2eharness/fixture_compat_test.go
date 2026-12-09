package e2eharness

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/internal/fakesql"
)

// The deprecated *sql.DB helpers delegate to fixture/sqlstore; their return
// shapes must not change.

func TestCompatWrappersReturnShapes(t *testing.T) {
	s, db := fakesql.Open()
	defer db.Close()
	s.Expect(
		fakesql.Step{Match: "SELECT money FROM characters WHERE guid=?"},
		fakesql.Step{Match: "SELECT status FROM character_queststatus WHERE guid=? AND quest=?"},
		fakesql.Step{Match: "SELECT id FROM account WHERE username=?"},
		fakesql.Step{Match: "SELECT guildid FROM guild WHERE leaderguid=?", Err: errors.New("swallowed")},
		fakesql.Step{Match: "DELETE FROM guild_member WHERE guid=?", Err: errors.New("returned")},
	)
	if _, err := CharacterMoney(db, 1); err != sql.ErrNoRows {
		t.Fatalf("CharacterMoney: %v", err)
	}
	if st, ok, err := QuestStatus(db, 1, 2); st != 0 || ok || err != nil {
		t.Fatalf("QuestStatus: %d %v %v", st, ok, err)
	}
	if err := SetGM(db, "ghost", 3); err != sql.ErrNoRows {
		t.Fatalf("SetGM: %v", err)
	}
	CleanupGuildForLeader(db, 1)
	if err := CleanupPlayer(db, 1); err == nil || err.Error() != "returned" {
		t.Fatalf("CleanupPlayer: %v", err)
	}
	if n := s.Remaining(); n != 0 {
		t.Fatalf("%d statements not run", n)
	}
}

func TestCompatWrappersNilDB(t *testing.T) {
	if _, err := CharacterMoney(nil, 1); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("CharacterMoney: %v", err)
	}
	if _, err := CharacterInventoryCount(nil, 1, 2); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("CharacterInventoryCount: %v", err)
	}
	if _, _, err := QuestStatus(nil, 1, 2); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("QuestStatus: %v", err)
	}
	if err := EnsureAccount(nil, "a", "b"); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("EnsureAccount: %v", err)
	}
	CleanupGuildForLeader(nil, 1) // must not panic
	if _, _, err := LatestCreatureSpawnNear(nil, 1, 0, 0, 0, 0); err == nil || err.Error() != "world db nil" {
		t.Fatalf("LatestCreatureSpawnNear: %v", err)
	}
}

func TestCompatSpawnNearHelpers(t *testing.T) {
	s, db := fakesql.Open()
	defer db.Close()
	rows := [][]driver.Value{
		fakesql.Row(int64(3), int64(7), int64(0), 1.0, 1.0, 1.0, int64(1), int64(1)),
		fakesql.Row(int64(9), int64(7), int64(0), 2.0, 2.0, 2.0, int64(1), int64(1)),
	}
	s.Expect(
		fakesql.Step{Match: "FROM creature WHERE id=? AND map=? AND position_x BETWEEN ? AND ? AND position_y BETWEEN ? AND ? ORDER BY guid", Rows: rows},
		fakesql.Step{Match: "FROM gameobject WHERE id=? AND map=?"},
		fakesql.Step{Match: "FROM gameobject WHERE id=? AND map=?", Rows: rows},
		fakesql.Step{Match: "DELETE FROM creature WHERE guid=?"},
	)
	id, ok, err := LatestCreatureSpawnNear(db, 7, 0, 100, 200, 0)
	if err != nil || !ok || id != 9 {
		t.Fatalf("latest: %d %v %v", id, ok, err)
	}
	// radius 0 defaults to 25 for Latest*.
	if args := s.Calls()[0].Args; args[2] != float64(75) || args[3] != float64(125) || args[4] != float64(175) || args[5] != float64(225) {
		t.Fatalf("box args %v", args)
	}
	if _, ok, err := LatestGameObjectSpawnNear(db, 7, 0, 0, 0, 5); ok || err != nil {
		t.Fatalf("empty latest: %v %v", ok, err)
	}
	ids, err := ListGameObjectSpawnsNear(db, 7, 0, 0, 0, 0)
	if err != nil || len(ids) != 2 || ids[0] != 3 || ids[1] != 9 {
		t.Fatalf("list: %v %v", ids, err)
	}
	// radius 0 defaults to 100 for List*.
	if args := s.Calls()[2].Args; args[2] != float64(-100) || args[3] != float64(100) {
		t.Fatalf("list box args %v", args)
	}
	if ids, err := ListCreatureSpawnsNear(db, 0, 0, 0, 0, 0); err != nil || len(ids) != 0 {
		t.Fatalf("entry 0 must match nothing: %v %v", ids, err)
	}
	// The spawn helpers delete through a Spawns store; a caller-owned world
	// handle (bot.WorldDB) is wrapped as a borrowed SQL store.
	b := &ScenarioBot{WorldDB: db, Fx: fixture.New("sql", nil, nil, nil)}
	ctx := context.Background()
	if err := b.spawnsStore().DeleteSpawn(ctx, fixture.Creature, 0); err != nil { // no statement
		t.Fatal(err)
	}
	if err := b.spawnsStore().DeleteSpawn(ctx, fixture.Creature, 9); err != nil {
		t.Fatal(err)
	}
	if n := s.Remaining(); n != 0 {
		t.Fatalf("%d statements not run", n)
	}
}
