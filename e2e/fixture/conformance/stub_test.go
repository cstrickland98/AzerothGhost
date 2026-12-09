package conformance_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/conformance"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control/stub"
)

// stubTarget runs the checks against the control client and the in-memory
// stub server, which plays the world side.
type stubTarget struct {
	s  *stub.Server
	fx *fixture.Fixture
}

var nextGUID atomic.Uint64

func newStubTarget(t *testing.T) *stubTarget {
	t.Helper()
	s, err := stub.Start("conformance")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	fx := control.Open(s.Config())
	t.Cleanup(func() { _ = fx.Close() })
	return &stubTarget{s: s, fx: fx}
}

func (st *stubTarget) Fixture(*testing.T) *fixture.Fixture { return st.fx }

func (st *stubTarget) Character(t *testing.T) conformance.Character {
	t.Helper()
	name := conformance.UniqueName("STUB")
	id, err := st.fx.AccountsStore().CreateAccount(context.Background(), name, "pw")
	if err != nil {
		t.Fatal(err)
	}
	guid := fixture.GUID(0x100 + nextGUID.Add(1))
	st.s.AddCharacter(id, guid)
	if err := st.s.Login(guid); err != nil {
		t.Fatal(err)
	}
	return &stubChar{s: st.s, guid: guid, acct: id, name: name}
}

type stubChar struct {
	s    *stub.Server
	guid fixture.GUID
	acct fixture.AccountID
	name string
}

func (c *stubChar) GUID() fixture.GUID                             { return c.guid }
func (c *stubChar) Account() (fixture.AccountID, string)           { return c.acct, c.name }
func (c *stubChar) Position(*testing.T) (uint32, float32, float32) { return 571, 5800, 600 }

func (c *stubChar) live(t *testing.T, f func(*fixture.Character)) {
	t.Helper()
	if err := c.s.Live(c.guid, f); err != nil {
		t.Fatal(err)
	}
}

func (c *stubChar) AddItem(t *testing.T, entry, count uint32) {
	c.live(t, func(ch *fixture.Character) {
		ch.Inventory = append(ch.Inventory, fixture.Item{GUID: uint32(len(ch.Inventory) + 1), Entry: entry, Count: count})
	})
}

func (c *stubChar) AddMoney(t *testing.T, copper uint32) {
	c.live(t, func(ch *fixture.Character) { ch.Money += copper })
}

func (c *stubChar) Save(t *testing.T) {
	if err := c.s.Save(c.guid); err != nil {
		t.Fatal(err)
	}
}

func (c *stubChar) Logout(t *testing.T) {
	if err := c.s.Logout(c.guid); err != nil {
		t.Fatal(err)
	}
}

func (c *stubChar) Login(t *testing.T) {
	if err := c.s.Login(c.guid); err != nil {
		t.Fatal(err)
	}
}

func (c *stubChar) SpawnCreature(t *testing.T, entry uint32) {
	m, x, y := c.Position(t)
	c.s.AddSpawn(fixture.Creature, fixture.Spawn{Entry: entry, Map: m, X: x + 1, Y: y - 1, SpawnMask: 1, PhaseMask: 1})
}

func (c *stubChar) RemoveLiveSpawn(*testing.T, fixture.SpawnKind, uint32) {}

func TestConformanceStub(t *testing.T) {
	conformance.Run(t, newStubTarget(t))
}

// TestVacuousPersistenceHasTeeth: a backend that answers reads from live
// state fails the vacuous-persistence check (and only that check is needed
// to catch it).
func TestVacuousPersistenceHasTeeth(t *testing.T) {
	old := conformance.Wait
	conformance.Wait = time.Second
	t.Cleanup(func() { conformance.Wait = old })
	tg := newStubTarget(t)
	tg.s.SetReadLive(true)
	err := conformance.CheckVacuousPersistence(t, tg.fx, tg.Character(t))
	if err == nil || !strings.Contains(err.Error(), "unsaved money change is visible") {
		t.Fatalf("a live-reading backend must fail the check, got %v", err)
	}
	t.Logf("caught as expected: %v", err)
}
