package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/internal/fakesql"
	"github.com/go-sql-driver/mysql"
)

var ctx = context.Background()

type step = fakesql.Step

var row = fakesql.Row

// scripted returns a Fixture over one fake database used for all three
// stores, and the script behind it.
func scripted(t *testing.T) (*fakesql.Script, *fixture.Fixture) {
	t.Helper()
	s, db := fakesql.Open()
	t.Cleanup(func() {
		_ = db.Close()
		if n := s.Remaining(); n != 0 {
			t.Errorf("%d expected statement(s) not run", n)
		}
	})
	return s, FromDBs(db, db, db)
}

func TestEnsureAccountInsertAndUpdate(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT id FROM account WHERE username=?"},
		step{Match: "INSERT INTO account (username, salt, verifier, expansion) VALUES (?,?,?,2)", LastInsertID: 41},
		step{Match: "SELECT id FROM account WHERE username=?", Rows: [][]driver.Value{row(int64(41))}},
		step{Match: "UPDATE account SET salt=?, verifier=? WHERE username=?"},
	)
	id, err := fx.Accounts.EnsureAccount(ctx, "bob", "pw")
	if err != nil || id != 41 {
		t.Fatalf("insert: id=%d err=%v", id, err)
	}
	id, err = fx.Accounts.EnsureAccount(ctx, "bob", "pw")
	if err != nil || id != 41 {
		t.Fatalf("update: id=%d err=%v", id, err)
	}
	calls := s.Calls()
	if calls[0].Args[0] != "BOB" {
		t.Fatalf("name not upper-cased: %v", calls[0].Args)
	}
	if salt, ok := calls[1].Args[1].([]byte); !ok || len(salt) != 32 {
		t.Fatalf("salt arg %T", calls[1].Args[1])
	}
}

func TestCreateAccountDuplicateIsErrExists(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "INSERT INTO account", Err: &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}},
		step{Match: "INSERT INTO account", LastInsertID: 9},
	)
	if _, err := fx.Accounts.CreateAccount(ctx, "dup", "pw"); !errors.Is(err, fixture.ErrExists) {
		t.Fatalf("got %v", err)
	}
	if id, err := fx.Accounts.CreateAccount(ctx, "new", "pw"); err != nil || id != 9 {
		t.Fatalf("id=%d err=%v", id, err)
	}
}

func TestSetGMLevel(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT id FROM account WHERE username=?", Rows: [][]driver.Value{row(int64(5))}},
		step{Match: "INSERT INTO account_access (id, gmlevel, RealmID) VALUES (?,?, -1) ON DUPLICATE KEY UPDATE"},
		step{Match: "SELECT id FROM account WHERE username=?", Rows: [][]driver.Value{row(int64(5))}},
		step{Match: "DELETE FROM account_access WHERE id = ?"},
		step{Match: "SELECT id FROM account WHERE username=?"},
	)
	if err := fx.Accounts.SetGMLevel(ctx, "a", 3); err != nil {
		t.Fatal(err)
	}
	if err := fx.Accounts.SetGMLevel(ctx, "a", 0); err != nil {
		t.Fatal(err)
	}
	if err := fx.Accounts.SetGMLevel(ctx, "ghost", 3); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if got := s.Calls()[1].Args; got[0] != int64(5) || got[1] != int64(3) {
		t.Fatalf("upsert args %v", got)
	}
}

func TestDeleteAccountOwnershipAndOnline(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT username FROM account WHERE id = ?"},
		step{Match: "SELECT username FROM account WHERE id = ?", Rows: [][]driver.Value{row("OTHER")}},
		step{Match: "SELECT username FROM account WHERE id = ?", Rows: [][]driver.Value{row("SPIKE")}},
		step{Match: "SELECT online FROM account WHERE id = ?", Rows: [][]driver.Value{row(int64(1))}},
	)
	if err := fx.Accounts.DeleteAccount(ctx, 3, "spike"); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := fx.Accounts.DeleteAccount(ctx, 3, "spike"); !errors.Is(err, fixture.ErrMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if err := fx.Accounts.DeleteAccount(ctx, 3, "spike"); !errors.Is(err, fixture.ErrOnline) {
		t.Fatalf("online: %v", err)
	}
}

func TestDeleteAccountSuccessAndQuarantine(t *testing.T) {
	s, fx := scripted(t)
	owned := []step{
		{Match: "SELECT username FROM account WHERE id = ?", Rows: [][]driver.Value{row("SPIKE")}},
		{Match: "SELECT online FROM account WHERE id = ?", Rows: [][]driver.Value{row(int64(0))}},
	}
	s.Expect(owned...)
	s.Expect(
		step{Match: "DELETE FROM account_access WHERE id = ?"},
		step{Match: "DELETE FROM realmcharacters WHERE acctid = ?"},
		step{Match: "DELETE FROM account_banned WHERE id = ?"},
		step{Match: "DELETE FROM account_muted WHERE guid = ?"},
		step{Match: "DELETE FROM account WHERE id = ?"},
	)
	if err := fx.Accounts.DeleteAccount(ctx, 3, "spike"); err != nil {
		t.Fatal(err)
	}
	if s.Commits() != 1 {
		t.Fatalf("commits %d", s.Commits())
	}

	boom := errors.New("lock wait timeout")
	s.Expect(owned...)
	s.Expect(
		step{Match: "DELETE FROM account_access WHERE id = ?"},
		step{Match: "DELETE FROM realmcharacters WHERE acctid = ?", Err: boom},
		step{Match: "INSERT INTO account_banned"},
	)
	err := fx.Accounts.DeleteAccount(ctx, 3, "spike")
	if !errors.Is(err, boom) || !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if s.Rollbacks() == 0 {
		t.Fatal("no rollback")
	}
	calls := s.Calls()
	if ban := calls[len(calls)-1]; ban.Args[0] != int64(3) || ban.Args[1] != "SPIKE" {
		t.Fatalf("quarantine args %v", ban.Args)
	}
}

func TestLoadCharacterNotFoundAndBase(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT account, online, money FROM characters WHERE guid = ?"},
		step{Match: "SELECT account, online, money FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(7), int64(1), int64(12345))}},
		step{Match: "SELECT account, online, money FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(7), int64(1), int64(12345))}},
	)
	if _, err := fx.State.LoadCharacter(ctx, 42, fixture.FacetMoney); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	full := fixture.GUID(1<<32 | 42) // high bits must not reach the query
	ch, err := fx.State.LoadCharacter(ctx, full, fixture.FacetMoney|fixture.FacetOnline)
	if err != nil {
		t.Fatal(err)
	}
	if ch.GUID != full || ch.Account != 7 || !ch.Online || ch.Money != 12345 {
		t.Fatalf("got %+v", ch)
	}
	if got := s.Calls()[1].Args[0]; got != int64(42) {
		t.Fatalf("guid arg %v, want low 32 bits", got)
	}
	// Unrequested facets stay zero.
	ch, err = fx.State.LoadCharacter(ctx, 42, 0)
	if err != nil || ch.Online || ch.Money != 0 || ch.Account != 7 {
		t.Fatalf("got %+v %v", ch, err)
	}
}

func TestLoadCharacterAllFacets(t *testing.T) {
	s, fx := scripted(t)
	end := time.Now().Add(time.Hour).Unix()
	s.Expect(
		step{Match: "FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(7), int64(0), int64(50))}},
		step{Match: "FROM character_inventory ci INNER JOIN item_instance ii ON ii.guid = ci.item WHERE ci.guid = ? ORDER BY ci.bag, ci.slot",
			Rows: [][]driver.Value{row(int64(100), int64(2589), int64(20), int64(0), int64(23)), row(int64(101), int64(6948), int64(1), int64(555), int64(0))}},
		step{Match: "FROM mail_items mi INNER JOIN mail m ON m.id = mi.mail_id INNER JOIN item_instance ii ON ii.guid = mi.item_guid WHERE m.receiver = ?",
			Rows: [][]driver.Value{row(int64(200), int64(40), int64(5))}},
		step{Match: "SELECT quest, status FROM character_queststatus WHERE guid = ?", Rows: [][]driver.Value{row(int64(10), int64(3))}},
		step{Match: "SELECT quest FROM character_queststatus_rewarded WHERE guid = ? AND active = 1", Rows: [][]driver.Value{row(int64(10)), row(int64(11))}},
		step{Match: "SELECT spell FROM character_spell WHERE guid = ?", Rows: [][]driver.Value{row(int64(133))}},
		step{Match: "SELECT spell, time FROM character_spell_cooldown WHERE guid = ? AND time > UNIX_TIMESTAMP()", Rows: [][]driver.Value{row(int64(34433), end)}},
		step{Match: "SELECT achievement FROM character_achievement WHERE guid = ?", Rows: [][]driver.Value{row(int64(3812))}},
		step{Match: "SELECT spell FROM character_aura WHERE guid = ? ORDER BY spell", Rows: [][]driver.Value{row(int64(1)), row(int64(2))}},
		step{Match: "FROM character_instance ci INNER JOIN instance i ON i.id = ci.instance WHERE ci.guid = ?", Rows: [][]driver.Value{row(int64(249), int64(77), int64(1))}},
		step{Match: "SELECT guildid FROM guild_member WHERE guid = ?"},
		step{Match: "SELECT guildid FROM guild WHERE leaderguid = ?", Rows: [][]driver.Value{row(int64(9))}},
	)
	ch, err := fx.State.LoadCharacter(ctx, 42, fixture.FacetAll)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Inventory) != 2 || ch.Inventory[0] != (fixture.Item{GUID: 100, Entry: 2589, Count: 20, Slot: 23}) ||
		ch.Inventory[1] != (fixture.Item{GUID: 101, Entry: 6948, Count: 1, Container: 555}) {
		t.Fatalf("inventory %+v", ch.Inventory)
	}
	if len(ch.Mail) != 1 || ch.Mail[0] != (fixture.Item{GUID: 200, Entry: 40, Count: 5}) {
		t.Fatalf("mail %+v", ch.Mail)
	}
	if ch.Quests[10] != (fixture.Quest{Status: 3, InLog: true, Rewarded: true}) || ch.Quests[11] != (fixture.Quest{Rewarded: true}) {
		t.Fatalf("quests %+v", ch.Quests)
	}
	if !ch.Spells[133] || !ch.Achievements[3812] || ch.Cooldowns[34433].Unix() != end {
		t.Fatalf("spells/achievements/cooldowns %+v %+v %+v", ch.Spells, ch.Achievements, ch.Cooldowns)
	}
	if len(ch.Auras) != 2 || ch.InstanceBinds[0] != (fixture.InstanceBind{Map: 249, InstanceID: 77, Difficulty: 1}) {
		t.Fatalf("auras/binds %+v %+v", ch.Auras, ch.InstanceBinds)
	}
	if ch.GuildID != 9 {
		t.Fatalf("guild %d", ch.GuildID)
	}
}

func TestLoadCharacterDriverErrorIsUnavailable(t *testing.T) {
	s, fx := scripted(t)
	boom := errors.New("connection reset")
	s.Expect(
		step{Match: "FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(7), int64(0), int64(0))}},
		step{Match: "FROM character_spell", Err: boom},
	)
	_, err := fx.State.LoadCharacter(ctx, 42, fixture.FacetSpells)
	if !errors.Is(err, fixture.ErrUnavailable) || !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestShiftLogoutTime(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT online FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(1))}},
		step{Match: "SELECT online FROM characters WHERE guid = ?"},
		step{Match: "SELECT online FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(0))}},
		step{Match: "UPDATE characters SET logout_time = logout_time - ? WHERE guid = ?"},
		step{Match: "SELECT online FROM characters WHERE guid = ?", Rows: [][]driver.Value{row(int64(0))}},
		step{Match: "UPDATE characters SET logout_time = logout_time + ? WHERE guid = ?"},
	)
	if err := fx.State.ShiftLogoutTime(ctx, 42, -time.Hour); !errors.Is(err, fixture.ErrOnline) {
		t.Fatalf("online: %v", err)
	}
	if err := fx.State.ShiftLogoutTime(ctx, 42, -time.Hour); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := fx.State.ShiftLogoutTime(ctx, 42, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := fx.State.ShiftLogoutTime(ctx, 42, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	calls := s.Calls()
	if calls[3].Args[0] != int64(3600) || calls[5].Args[0] != int64(90) {
		t.Fatalf("shift args %v %v", calls[3].Args, calls[5].Args)
	}
}

func TestClearGuildStateOrder(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT guildid FROM guild WHERE leaderguid=?", Rows: [][]driver.Value{row(int64(9))}},
		step{Match: "DELETE FROM guild_bank_item WHERE guildid=?"},
		step{Match: "DELETE FROM guild_bank_right WHERE guildid=?", Err: errors.New("ignored")},
		step{Match: "DELETE FROM guild_bank_tab WHERE guildid=?"},
		step{Match: "DELETE FROM guild_bank_eventlog WHERE guildid=?"},
		step{Match: "DELETE FROM guild_eventlog WHERE guildid=?"},
		step{Match: "DELETE FROM guild_member_withdraw"},
		step{Match: "DELETE FROM guild_member WHERE guildid=?"},
		step{Match: "DELETE FROM guild_rank WHERE guildid=?"},
		step{Match: "DELETE FROM guild WHERE guildid=?"},
		step{Match: "DELETE FROM guild_member WHERE guid=?"},
		step{Match: "DELETE ps FROM petition_sign ps WHERE ps.playerguid=? OR ps.ownerguid=?"},
		step{Match: "DELETE FROM petition WHERE ownerguid=?"},
		// No guild led: only the player rows.
		step{Match: "SELECT guildid FROM guild WHERE leaderguid=?"},
		step{Match: "DELETE FROM guild_member WHERE guid=?"},
		step{Match: "DELETE ps FROM petition_sign"},
		step{Match: "DELETE FROM petition WHERE ownerguid=?"},
	)
	if err := fx.State.ClearGuildState(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if err := fx.State.ClearGuildState(ctx, 42); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeAccount(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "SELECT COUNT(*) FROM characters WHERE account = ? AND online <> 0", Rows: [][]driver.Value{row(int64(1))}},
		step{Match: "SELECT COUNT(*) FROM characters WHERE account = ? AND online <> 0", Rows: [][]driver.Value{row(int64(0))}},
		step{Match: "SELECT COUNT(*) FROM characters WHERE account = ?", Rows: [][]driver.Value{row(int64(2))}},
		step{Match: "SELECT COUNT(*) FROM characters WHERE account = ? AND online <> 0", Rows: [][]driver.Value{row(int64(0))}},
		step{Match: "SELECT COUNT(*) FROM characters WHERE account = ?", Rows: [][]driver.Value{row(int64(0))}},
		step{Match: "DELETE FROM account_tutorial WHERE accountId = ?"},
		step{Match: "DELETE FROM account_data WHERE accountId = ?"},
	)
	if err := fx.State.PurgeAccount(ctx, 3); !errors.Is(err, fixture.ErrOnline) {
		t.Fatalf("online: %v", err)
	}
	if err := fx.State.PurgeAccount(ctx, 3); !errors.Is(err, fixture.ErrHasCharacters) {
		t.Fatalf("chars: %v", err)
	}
	if err := fx.State.PurgeAccount(ctx, 3); err != nil {
		t.Fatal(err)
	}
}

func TestBuildSpawnQuery(t *testing.T) {
	q, args, err := BuildSpawnQuery(fixture.SpawnQuery{Kind: fixture.GameObject, Map: 249})
	if err != nil {
		t.Fatal(err)
	}
	if q != "SELECT guid, id, map, position_x, position_y, position_z, spawnMask, phaseMask FROM gameobject WHERE map=? ORDER BY guid" || len(args) != 1 {
		t.Fatalf("whole map: %q %v", q, args)
	}
	q, args, err = BuildSpawnQuery(fixture.SpawnQuery{
		Kind: fixture.Creature, Map: 0, Entry: 19921,
		MinX: -10, MaxX: 10, MinY: -20, MaxY: 20, SpawnMask: 1, PhaseMask: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "FROM creature WHERE id=? AND map=? AND position_x BETWEEN ? AND ? AND position_y BETWEEN ? AND ? AND (spawnMask & ?) <> 0 AND (phaseMask & ?) <> 0 ORDER BY guid"
	if !strings.HasSuffix(q, want) || len(args) != 8 {
		t.Fatalf("filtered: %q %v", q, args)
	}
	if _, _, err := BuildSpawnQuery(fixture.SpawnQuery{Kind: 9}); !errors.Is(err, fixture.ErrUnsupported) {
		t.Fatalf("bad kind: %v", err)
	}
}

func TestQueryAndDeleteSpawns(t *testing.T) {
	s, fx := scripted(t)
	s.Expect(
		step{Match: "FROM creature WHERE id=? AND map=?", Rows: [][]driver.Value{
			row(int64(5), int64(19921), int64(0), 1.5, 2.5, 3.5, int64(1), int64(1)),
			row(int64(8), int64(19921), int64(0), 1.0, 2.0, 3.0, int64(1), int64(1)),
		}},
		step{Match: "DELETE FROM gameobject WHERE guid=?"},
	)
	got, err := fx.Spawns.QuerySpawns(ctx, fixture.SpawnQuery{Kind: fixture.Creature, Entry: 19921})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (fixture.Spawn{ID: 5, Entry: 19921, X: 1.5, Y: 2.5, Z: 3.5, SpawnMask: 1, PhaseMask: 1}) {
		t.Fatalf("got %+v", got)
	}
	if err := fx.Spawns.DeleteSpawn(ctx, fixture.Creature, 0); err != nil { // no statement
		t.Fatal(err)
	}
	if err := fx.Spawns.DeleteSpawn(ctx, fixture.GameObject, 12); err != nil {
		t.Fatal(err)
	}
}

func TestStatementHelpersKeepRawErrors(t *testing.T) {
	s, db := fakesql.Open()
	defer db.Close()
	s.Expect(
		step{Match: "SELECT money FROM characters WHERE guid=?"},
		step{Match: "SELECT status FROM character_queststatus WHERE guid=? AND quest=?"},
		step{Match: "SELECT COALESCE(SUM(ii.count), 0)", Rows: [][]driver.Value{row(nil)}},
		step{Match: "SELECT id FROM account WHERE username=?"},
	)
	if _, err := CharacterMoney(ctx, db, 1); err != sql.ErrNoRows {
		t.Fatalf("money: %v", err)
	}
	if st, ok, err := QuestStatus(ctx, db, 1, 2); st != 0 || ok || err != nil {
		t.Fatalf("quest: %d %v %v", st, ok, err)
	}
	if n, err := CharacterInventoryCount(ctx, db, 1, 2); n != 0 || err != nil {
		t.Fatalf("inventory: %d %v", n, err)
	}
	if err := SetGM(ctx, db, "ghost", 3); err != sql.ErrNoRows {
		t.Fatalf("setgm: %v", err)
	}
}

func TestConnLazyAndMemoised(t *testing.T) {
	s, dsn := fakesql.New()
	c := NewConn(fakesql.Driver, dsn)
	if !c.Configured() {
		t.Fatal("not configured")
	}
	h := c.Handle()
	if h == nil || s.Opens() != 0 {
		t.Fatalf("Handle must not connect: handle=%v opens=%d", h, s.Opens())
	}
	s.PingErr = errors.New("unknown database 'acore_characters'")
	if _, err := c.DB(ctx); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	s.PingErr = nil
	if _, err := c.DB(ctx); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("failed ping must be remembered: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if c.Handle() != nil {
		t.Fatal("handle after close")
	}
	if err := h.PingContext(ctx); err == nil {
		t.Fatal("owned handle not closed")
	}

	// A cancelled context is not remembered as a backend failure.
	s2, dsn2 := fakesql.New()
	_ = s2
	c2 := NewConn(fakesql.Driver, dsn2)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c2.DB(cctx); err == nil {
		t.Fatal("cancelled ctx succeeded")
	}
	if _, err := c2.DB(ctx); err != nil {
		t.Fatalf("after cancel: %v", err)
	}
	_ = c2.Close()
}

func TestConnNotConfiguredAndBorrowed(t *testing.T) {
	c := NewConn("", "")
	if c.Configured() || c.Handle() != nil {
		t.Fatal("empty dsn configured")
	}
	if _, err := c.DB(ctx); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
	var nilConn *Conn
	if nilConn.Configured() || nilConn.Handle() != nil || nilConn.Close() != nil {
		t.Fatal("nil conn")
	}

	_, db := fakesql.Open()
	b := Borrow(db)
	if !b.Configured() || b.Handle() != db {
		t.Fatal("borrowed")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("borrowed handle closed: %v", err)
	}
	_ = db.Close()
	if Borrow(nil).Configured() {
		t.Fatal("nil borrowed configured")
	}
}

func TestOpenNamesMissingStores(t *testing.T) {
	_, dsn := fakesql.New()
	fx := Open(Config{Driver: fakesql.Driver, AuthDSN: dsn})
	defer fx.Close()
	if fx.Kind != Kind || !fx.Configured(fixture.StoreAccounts) || fx.Configured(fixture.StoreState) || fx.Configured(fixture.StoreSpawns) {
		t.Fatalf("configured: %+v", fx)
	}
	_, err := fx.State.LoadCharacter(ctx, 1, fixture.FacetMoney)
	if !errors.Is(err, fixture.ErrNotConfigured) || !strings.Contains(err.Error(), "state") {
		t.Fatalf("got %v", err)
	}
	if StoreConn(fx.Accounts) == nil || StoreConn(fx.State) != nil {
		t.Fatal("StoreConn")
	}
}

func TestUnavailableKeepsSentinels(t *testing.T) {
	if Unavailable(nil) != nil {
		t.Fatal("nil")
	}
	e := fixture.NotConfiguredError("state")
	if Unavailable(e) != e {
		t.Fatal("sentinel rewrapped")
	}
	if err := Unavailable(errors.New("x")); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatal("not wrapped")
	}
}

func TestComputeSRP6Shape(t *testing.T) {
	salt, v := ComputeSRP6("BOB", "PW")
	salt2, v2 := ComputeSRP6("BOB", "PW")
	if len(salt) != 32 || len(v) != 32 || string(salt) == string(salt2) || string(v) == string(v2) {
		t.Fatal("salt must be random and both 32 bytes")
	}
}
