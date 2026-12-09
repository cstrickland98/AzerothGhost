// Package conformance checks that a fixture backend means what package
// fixture says, against a running server. The same checks run on AzerothCore
// with the SQL backend and on the rewrite with the test-control backend
// (P6-FIXTURE 6.3); passing on both is how the backends are shown to agree.
//
// The checks are driven through Target, which supplies the backend and the
// world side (a logged-in character, GM actions). The live entry point is
// TestConformance (build tag e2e) in this package; it drives a real server
// through e2eharness. Unit tests run the same checks against the in-memory
// control stub.
//
// Waits: an SQL backend sees `.save` and logout asynchronously, so reads that
// expect a change are polled for up to Wait. Reads that expect no change are
// made once.
package conformance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// Target is a backend under test plus the world side of its server.
type Target interface {
	// Fixture returns the backend under test. Its stores must be configured.
	Fixture(t *testing.T) *fixture.Fixture
	// Character returns a new character, in the world, of an account the
	// target created for this test and deletes afterwards.
	Character(t *testing.T) Character
}

// Character is a logged-in character and the world-side actions the checks
// need. Methods fail t on infrastructure errors.
type Character interface {
	GUID() fixture.GUID
	Account() (id fixture.AccountID, name string)
	// AddItem gives count of item entry to the live character, unsaved.
	AddItem(t *testing.T, entry, count uint32)
	// AddMoney gives copper to the live character, unsaved.
	AddMoney(t *testing.T, copper uint32)
	// Save makes the live state durable (`.save`).
	Save(t *testing.T)
	// Logout takes the character out of the world; Login brings it back.
	Logout(t *testing.T)
	Login(t *testing.T)
	// Position returns the character's map and position.
	Position(t *testing.T) (mapID uint32, x, y float32)
	// SpawnCreature adds a persistent creature spawn of entry at the
	// character (`.npc add`).
	SpawnCreature(t *testing.T, entry uint32)
	// RemoveLiveSpawn removes the live object of a spawn whose record
	// DeleteSpawn already removed (a backend may leave it in the world).
	RemoveLiveSpawn(t *testing.T, kind fixture.SpawnKind, id uint32)
}

// Check is one conformance check. It returns an error when the backend
// does not conform.
type Check struct {
	Name string
	Run  func(t *testing.T, fx *fixture.Fixture, c Character) error
	// NeedsCharacter is false for checks that only use the stores.
	NeedsCharacter bool
}

// Checks lists every check, in run order.
var Checks = []Check{
	{"UnknownCharacter", CheckUnknownCharacter, false},
	{"Accounts", CheckAccounts, false},
	{"VacuousPersistence", CheckVacuousPersistence, true},
	{"InventoryAfterSave", CheckInventoryAfterSave, true},
	{"SpawnLifecycle", CheckSpawnLifecycle, true},
	{"ClearGuildStateNoop", CheckClearGuildStateNoop, true},
	{"OfflineOps", CheckOfflineOps, true}, // last: logs the character out and in
}

// Wait bounds the polls for asynchronous saves and logouts.
var Wait = 15 * time.Second

// Poll is the interval between polled reads.
var Poll = 200 * time.Millisecond

// Item and creature used by the checks: Linen Cloth (stacks to 20) and the
// Heroic Training Dummy.
const (
	ItemEntry     uint32 = 2589
	CreatureEntry uint32 = 31146
)

// Run runs every check as a subtest of t. A character is made on first need,
// on t (so it outlives the subtest), and shared.
func Run(t *testing.T, tg Target) {
	fx := tg.Fixture(t)
	var c Character
	for _, chk := range Checks {
		if chk.NeedsCharacter && c == nil {
			c = tg.Character(t)
		}
		t.Run(chk.Name, func(t *testing.T) {
			if err := chk.Run(t, fx, c); err != nil {
				t.Fatalf("%s does not conform: %v", fx.Kind, err)
			}
		})
	}
}

func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

func load(guid fixture.GUID, f fixture.Facet, fx *fixture.Fixture) (*fixture.Character, error) {
	ctx, cancel := opCtx()
	defer cancel()
	return fx.StateStore().LoadCharacter(ctx, guid, f)
}

// pollUntil calls f until it reports done, it returns an error, or Wait
// passes. The last error, or a timeout naming what, is returned.
func pollUntil(what string, f func() (bool, error)) error {
	deadline := time.Now().Add(Wait)
	for {
		done, err := f()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: not seen within %s", what, Wait)
		}
		time.Sleep(Poll)
	}
}

func expectErr(what string, err, want error) error {
	if !errors.Is(err, want) {
		return fmt.Errorf("%s: got %v, want %v", what, err, want)
	}
	return nil
}

// UniqueName returns prefix plus 8 random hex digits, upper case.
func UniqueName(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return strings.ToUpper(prefix + hex.EncodeToString(b[:]))
}

func countEntry(ch *fixture.Character, entry uint32) int {
	n := 0
	for _, it := range ch.Inventory {
		if it.Entry == entry {
			n += int(it.Count)
		}
	}
	return n
}

// CheckUnknownCharacter: LoadCharacter of a GUID no character has is
// ErrNotFound, whatever the facets.
func CheckUnknownCharacter(_ *testing.T, fx *fixture.Fixture, _ Character) error {
	const guid fixture.GUID = 0x7FFF_FFF0
	for _, f := range []fixture.Facet{0, fixture.FacetMoney, fixture.FacetAll} {
		if _, err := load(guid, f, fx); !errors.Is(err, fixture.ErrNotFound) {
			return fmt.Errorf("facets %v: got %v, want ErrNotFound", f, err)
		}
	}
	return nil
}

// CheckAccounts: create, create again, ensure, GM level, delete with the
// wrong name, delete, delete again.
func CheckAccounts(t *testing.T, fx *fixture.Fixture, _ Character) error {
	acc := fx.AccountsStore()
	ctx, cancel := opCtx()
	defer cancel()
	name := UniqueName("CONF")
	id, err := acc.CreateAccount(ctx, name, "conf")
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	deleted := false
	defer func() {
		if !deleted {
			if err := fx.DeleteAccount(context.Background(), id, name); err != nil {
				t.Logf("cleanup: delete account %s: %v", name, err)
			}
		}
	}()
	if id == 0 {
		return errors.New("create: account id 0")
	}
	if _, err := acc.CreateAccount(ctx, strings.ToLower(name), "conf"); !errors.Is(err, fixture.ErrExists) {
		return fmt.Errorf("create twice (other case): got %v, want ErrExists", err)
	}
	if id2, err := acc.EnsureAccount(ctx, name, "conf2"); err != nil || id2 != id {
		return fmt.Errorf("ensure existing: id %d err %v, want id %d", id2, err, id)
	}
	if err := acc.SetGMLevel(ctx, name, 2); err != nil {
		return fmt.Errorf("set gm level: %w", err)
	}
	if err := acc.SetGMLevel(ctx, name, 0); err != nil {
		return fmt.Errorf("revoke gm level: %w", err)
	}
	if err := expectErr("gm level of unknown account", acc.SetGMLevel(ctx, UniqueName("NONE"), 0), fixture.ErrNotFound); err != nil {
		return err
	}
	if err := expectErr("delete with the wrong name", acc.DeleteAccount(ctx, id, name+"X"), fixture.ErrMismatch); err != nil {
		return err
	}
	if err := acc.DeleteAccount(ctx, id, name); err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	deleted = true
	return expectErr("delete again", acc.DeleteAccount(ctx, id, name), fixture.ErrNotFound)
}

// CheckVacuousPersistence: a live change that was not saved must not be
// visible; after Save it must be. A backend that reads live state would make
// every "survives save/relog" test pass without testing anything.
func CheckVacuousPersistence(t *testing.T, fx *fixture.Fixture, c Character) error {
	c.Save(t)
	var before uint32
	// Settle: the saved value stops changing.
	last := int64(-1)
	if err := pollUntil("saved money settles", func() (bool, error) {
		ch, err := load(c.GUID(), fixture.FacetMoney, fx)
		if err != nil {
			return false, err
		}
		done := int64(ch.Money) == last
		last, before = int64(ch.Money), ch.Money
		return done, nil
	}); err != nil {
		return err
	}
	const delta = 12345
	c.AddMoney(t, delta)
	ch, err := load(c.GUID(), fixture.FacetMoney, fx)
	if err != nil {
		return err
	}
	if ch.Money != before {
		return fmt.Errorf("unsaved money change is visible: read %d, saved value %d (the backend reads live state)", ch.Money, before)
	}
	c.Save(t)
	return pollUntil(fmt.Sprintf("money %d after save", before+delta), func() (bool, error) {
		ch, err := load(c.GUID(), fixture.FacetMoney, fx)
		if err != nil {
			return false, err
		}
		return ch.Money == before+delta, nil
	})
}

// CheckInventoryAfterSave: items added live are in FacetInventory after
// Save, and the other facets are left empty.
func CheckInventoryAfterSave(t *testing.T, fx *fixture.Fixture, c Character) error {
	ch, err := load(c.GUID(), fixture.FacetInventory, fx)
	if err != nil {
		return err
	}
	before := countEntry(ch, ItemEntry)
	c.AddItem(t, ItemEntry, 3)
	c.Save(t)
	err = pollUntil(fmt.Sprintf("%d of item %d after save", before+3, ItemEntry), func() (bool, error) {
		ch, err := load(c.GUID(), fixture.FacetInventory, fx)
		if err != nil {
			return false, err
		}
		return countEntry(ch, ItemEntry) == before+3, nil
	})
	if err != nil {
		return err
	}
	ch, err = load(c.GUID(), fixture.FacetInventory, fx)
	if err != nil {
		return err
	}
	if ch.GUID != c.GUID() {
		return fmt.Errorf("character guid %v, want %v", ch.GUID, c.GUID())
	}
	if id, _ := c.Account(); ch.Account != id {
		return fmt.Errorf("character account %d, want %d", ch.Account, id)
	}
	if ch.Money != 0 || ch.Quests != nil || ch.Spells != nil || ch.Mail != nil {
		return fmt.Errorf("facets that were not requested are filled: %+v", ch)
	}
	return nil
}

// CheckSpawnLifecycle: a new spawn is found by set difference in a box
// query; DeleteSpawn removes it; deleting again succeeds.
func CheckSpawnLifecycle(t *testing.T, fx *fixture.Fixture, c Character) error {
	sp := fx.SpawnsStore()
	query := func(q fixture.SpawnQuery) (map[uint32]fixture.Spawn, error) {
		ctx, cancel := opCtx()
		defer cancel()
		rows, err := sp.QuerySpawns(ctx, q)
		out := map[uint32]fixture.Spawn{}
		for _, r := range rows {
			out[r.ID] = r
		}
		return out, err
	}
	mapID, x, y := c.Position(t)
	q := fixture.SpawnQuery{Kind: fixture.Creature, Map: mapID, Entry: CreatureEntry,
		MinX: x - 30, MaxX: x + 30, MinY: y - 30, MaxY: y + 30}
	before, err := query(q)
	if err != nil {
		return fmt.Errorf("query before: %w", err)
	}
	c.SpawnCreature(t, CreatureEntry)
	var id uint32
	err = pollUntil("new spawn in the query", func() (bool, error) {
		now, err := query(q)
		if err != nil {
			return false, err
		}
		var added []uint32
		for k := range now {
			if _, ok := before[k]; !ok {
				added = append(added, k)
			}
		}
		switch len(added) {
		case 0:
			return false, nil
		case 1:
			id = added[0]
			s := now[id]
			if s.Entry != CreatureEntry || s.Map != mapID || s.X < q.MinX || s.X > q.MaxX || s.Y < q.MinY || s.Y > q.MaxY {
				return false, fmt.Errorf("new spawn %+v does not match the query %+v", s, q)
			}
			return true, nil
		}
		return false, fmt.Errorf("%d new spawns after one GM spawn: %v", len(added), added)
	})
	if err != nil {
		return err
	}
	defer c.RemoveLiveSpawn(t, fixture.Creature, id)
	ctx, cancel := opCtx()
	defer cancel()
	if err := sp.DeleteSpawn(ctx, fixture.Creature, id); err != nil {
		return fmt.Errorf("delete spawn %d: %w", id, err)
	}
	after, err := query(q)
	if err != nil {
		return fmt.Errorf("query after delete: %w", err)
	}
	if _, ok := after[id]; ok {
		return fmt.Errorf("spawn %d still returned after DeleteSpawn", id)
	}
	if err := sp.DeleteSpawn(ctx, fixture.Creature, id); err != nil {
		return fmt.Errorf("delete spawn %d again: %w (must succeed)", id, err)
	}
	return nil
}

// CheckClearGuildStateNoop: clearing a character without guild state
// succeeds and leaves guild 0.
func CheckClearGuildStateNoop(_ *testing.T, fx *fixture.Fixture, c Character) error {
	ctx, cancel := opCtx()
	defer cancel()
	if err := fx.StateStore().ClearGuildState(ctx, c.GUID()); err != nil {
		return fmt.Errorf("clear guild state: %w", err)
	}
	ch, err := load(c.GUID(), fixture.FacetGuild, fx)
	if err != nil {
		return err
	}
	if ch.GuildID != 0 {
		return fmt.Errorf("guild %d after clear", ch.GuildID)
	}
	return nil
}

// CheckOfflineOps: offline-only operations refuse an online character with
// ErrOnline, and work once it is offline; PurgeAccount refuses while a
// character remains; the character logs back in after ShiftLogoutTime.
func CheckOfflineOps(t *testing.T, fx *fixture.Fixture, c Character) error {
	st := fx.StateStore()
	acct, name := c.Account()
	ctx, cancel := opCtx()
	defer cancel()
	if ch, err := load(c.GUID(), fixture.FacetOnline, fx); err != nil || !ch.Online {
		return fmt.Errorf("online facet while in the world: %+v %v", ch, err)
	}
	if err := expectErr("shift logout time while online", st.ShiftLogoutTime(ctx, c.GUID(), -time.Hour), fixture.ErrOnline); err != nil {
		return err
	}
	if err := expectErr("purge account while online", st.PurgeAccount(ctx, acct), fixture.ErrOnline); err != nil {
		return err
	}
	if err := expectErr("delete account while online", fx.AccountsStore().DeleteAccount(ctx, acct, name), fixture.ErrOnline); err != nil {
		return err
	}
	c.Logout(t)
	if err := pollUntil("character offline", func() (bool, error) {
		ch, err := load(c.GUID(), fixture.FacetOnline, fx)
		return err == nil && !ch.Online, err
	}); err != nil {
		return err
	}
	ctx2, cancel2 := opCtx()
	defer cancel2()
	if err := st.ShiftLogoutTime(ctx2, c.GUID(), -time.Hour); err != nil {
		return fmt.Errorf("shift logout time while offline: %w", err)
	}
	if err := expectErr("purge account with a character", st.PurgeAccount(ctx2, acct), fixture.ErrHasCharacters); err != nil {
		return err
	}
	c.Login(t)
	return pollUntil("character online again", func() (bool, error) {
		ch, err := load(c.GUID(), fixture.FacetOnline, fx)
		return err == nil && ch.Online, err
	})
}
