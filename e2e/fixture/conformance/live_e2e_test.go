//go:build e2e

package conformance_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/e2eharness"
	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/conformance"
)

// TestConformance runs the conformance checks against the configured
// backend (E2E_*_DSN, or E2E_CONTROL_ADDR) and a live server:
//
//	go test -tags=e2e ./e2e/fixture/conformance -run TestConformance -count=1 -v -timeout 10m
func TestConformance(t *testing.T) {
	conformance.Run(t, liveTarget{})
}

type liveTarget struct{}

func (liveTarget) Fixture(t *testing.T) *fixture.Fixture { return e2eharness.NewFixture(t) }

// Character logs in one bot on an account the scenario owns: created now,
// deleted (with its character) when the test ends.
func (liveTarget) Character(t *testing.T) conformance.Character {
	b := e2eharness.NewSolo(t, e2eharness.ScenarioOpts{Prefix: "Conf", Level: 10, OwnAccounts: true})
	return &liveChar{b: b}
}

type liveChar struct{ b *e2eharness.ScenarioBot }

func (c *liveChar) GUID() fixture.GUID { return fixture.GUID(c.b.GUID) }

func (c *liveChar) Account() (fixture.AccountID, string) { return c.b.AccountID, c.b.Ident.Account }

func (c *liveChar) Position(*testing.T) (uint32, float32, float32) {
	x, y, _, m := c.b.Pos()
	return m, x, y
}

func (c *liveChar) AddItem(t *testing.T, entry, count uint32) { c.b.AddItemWait(t, entry, count) }

func (c *liveChar) AddMoney(t *testing.T, copper uint32) {
	c.b.GM(t, fmt.Sprintf(".modify money %d", copper))
}

func (c *liveChar) Save(t *testing.T)   { c.b.Save(t) }
func (c *liveChar) Logout(t *testing.T) { c.b.Logout(t) }
func (c *liveChar) Login(t *testing.T)  { c.b.Login(t) }

func (c *liveChar) SpawnCreature(t *testing.T, entry uint32) {
	// If the check fails before it deletes the spawn, remove what this
	// command added (and only that) here.
	snap := c.b.SnapshotSpawns(t, fixture.Creature, entry)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		after, err := c.b.Fx.SpawnsStore().QuerySpawns(ctx, snap.Query)
		cancel()
		if err != nil {
			t.Logf("spawn cleanup: %v", err)
			return
		}
		for _, sp := range after {
			if !snap.IDs[sp.ID] {
				c.b.DespawnCreatureSpawn(t, sp.ID)
			}
		}
	})
	c.b.GM(t, fmt.Sprintf(".npc add %d", entry))
}

func (c *liveChar) RemoveLiveSpawn(t *testing.T, kind fixture.SpawnKind, id uint32) {
	if kind == fixture.GameObject {
		c.b.DespawnGameObjectSpawn(t, id)
		return
	}
	c.b.DespawnCreatureSpawn(t, id)
}
