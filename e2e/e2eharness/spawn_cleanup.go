package e2eharness

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/sqlstore"
)

// Game object / creature entries that e2e has been known to litter.
const (
	// GameObjectGiftOfTheObserver is Algalon's chest (GO 194821) used by #26894 loot tests.
	// `.gobject add` is a persistent DB spawn — always DespawnGameObjectSpawn after use.
	GameObjectGiftOfTheObserver uint32 = 194821

	// spawnDBSettle is how long to wait between spawn-store reads while a new
	// `.npc add` / `.gobject add` record lands (AzerothCore writes it after the reply).
	spawnDBSettle = 400 * time.Millisecond
	// spawnDeleteSettle is how long to leave the socket open after a live despawn command
	// so the chat handler actually runs (commands are async).
	spawnDeleteSettle = 350 * time.Millisecond
	// spawnCaptureRadius is the half-width of the square around the bot in
	// which a new spawn is looked for.
	spawnCaptureRadius = 30
	// spawnCaptureTimeout bounds the wait for a new spawn record.
	spawnCaptureTimeout = 3 * time.Second
)

// LatestCreatureSpawnNear returns the highest creature.guid for entry near (x,y) on map.
//
// Deprecated: use Fixture.Spawns.QuerySpawns (ScenarioBot.Fx).
func LatestCreatureSpawnNear(db *sql.DB, entry uint32, mapID uint32, x, y, radius float32) (spawnID uint32, ok bool, err error) {
	if radius <= 0 {
		radius = 25
	}
	return latestSpawnNear(db, fixture.Creature, entry, mapID, x, y, radius)
}

// LatestGameObjectSpawnNear returns the highest gameobject.guid for entry near (x,y) on map.
//
// Deprecated: use Fixture.Spawns.QuerySpawns (ScenarioBot.Fx).
func LatestGameObjectSpawnNear(db *sql.DB, entry uint32, mapID uint32, x, y, radius float32) (spawnID uint32, ok bool, err error) {
	if radius <= 0 {
		radius = 25
	}
	return latestSpawnNear(db, fixture.GameObject, entry, mapID, x, y, radius)
}

// ListCreatureSpawnsNear returns all creature.guid for entry near (x,y) on map.
//
// Deprecated: use Fixture.Spawns.QuerySpawns (ScenarioBot.Fx).
func ListCreatureSpawnsNear(db *sql.DB, entry uint32, mapID uint32, x, y, radius float32) ([]uint32, error) {
	if radius <= 0 {
		radius = 100
	}
	return listSpawnsNear(db, fixture.Creature, entry, mapID, x, y, radius)
}

// ListGameObjectSpawnsNear returns all gameobject.guid for entry near (x,y) on map.
//
// Deprecated: use Fixture.Spawns.QuerySpawns (ScenarioBot.Fx).
func ListGameObjectSpawnsNear(db *sql.DB, entry uint32, mapID uint32, x, y, radius float32) ([]uint32, error) {
	if radius <= 0 {
		radius = 100
	}
	return listSpawnsNear(db, fixture.GameObject, entry, mapID, x, y, radius)
}

// spawnNearQuery is the SpawnQuery of the *SpawnNear helpers: entry on map
// within a square of half-width radius around (x,y).
func spawnNearQuery(kind fixture.SpawnKind, entry, mapID uint32, x, y, radius float32) fixture.SpawnQuery {
	return fixture.SpawnQuery{
		Kind: kind, Map: mapID, Entry: entry,
		MinX: x - radius, MaxX: x + radius,
		MinY: y - radius, MaxY: y + radius,
	}
}

func listSpawnsNear(db *sql.DB, kind fixture.SpawnKind, entry, mapID uint32, x, y, radius float32) ([]uint32, error) {
	if db == nil {
		return nil, fmt.Errorf("world db nil")
	}
	if entry == 0 { // no spawn has entry 0; SpawnQuery would read 0 as "any"
		return nil, nil
	}
	spawns, err := sqlstore.QuerySpawns(context.Background(), db, spawnNearQuery(kind, entry, mapID, x, y, radius))
	var out []uint32
	for _, sp := range spawns {
		out = append(out, sp.ID)
	}
	return out, err
}

func latestSpawnNear(db *sql.DB, kind fixture.SpawnKind, entry, mapID uint32, x, y, radius float32) (uint32, bool, error) {
	ids, err := listSpawnsNear(db, kind, entry, mapID, x, y, radius)
	if err != nil {
		return 0, false, err
	}
	if len(ids) == 0 {
		return 0, false, nil
	}
	return ids[len(ids)-1], true, nil
}

// querySpawns runs q on the bot's Spawns store. Store errors fail the test
// per the fixture error contract (failStore).
func (b *ScenarioBot) querySpawns(t *testing.T, q fixture.SpawnQuery) []fixture.Spawn {
	t.Helper()
	if q.Entry == 0 { // no spawn has entry 0; SpawnQuery would read 0 as "any"
		return nil
	}
	ctx, cancel := opCtx()
	defer cancel()
	spawns, err := b.spawnsStore().QuerySpawns(ctx, q)
	if err != nil {
		failStore(t, fixture.StoreSpawns, "query "+q.Kind.String()+" spawns", err)
	}
	return spawns
}

// SpawnSnapshot is the set of persistent spawns matching Query, taken before
// a GM spawn command (`.npc add`, `.gobject add`). CaptureNewSpawn compares
// against it, so the new spawn is found by set difference, not by "highest id".
type SpawnSnapshot struct {
	Query fixture.SpawnQuery
	X, Y  float32 // the bot's position when the snapshot was taken
	IDs   map[uint32]bool
}

// SnapshotSpawns records the persistent spawns of kind and entry around the
// bot. Take it after any pre-despawn and before the GM spawn command.
func (b *ScenarioBot) SnapshotSpawns(t *testing.T, kind fixture.SpawnKind, entry uint32) SpawnSnapshot {
	t.Helper()
	px, py, _, mapID := b.Pos()
	snap := SpawnSnapshot{
		Query: spawnNearQuery(kind, entry, mapID, px, py, spawnCaptureRadius),
		X:     px, Y: py,
		IDs: map[uint32]bool{},
	}
	for _, sp := range b.querySpawns(t, snap.Query) {
		snap.IDs[sp.ID] = true
	}
	return snap
}

// CaptureNewSpawn polls the Spawns store until a spawn that is not in snap
// appears and returns its id, or 0 when none appears in time. Store errors
// fail the test (failStore).
func (b *ScenarioBot) CaptureNewSpawn(t *testing.T, snap SpawnSnapshot) uint32 {
	t.Helper()
	deadline := time.Now().Add(spawnCaptureTimeout)
	for {
		id, n := NewSpawnID(snap, b.querySpawns(t, snap.Query))
		if n > 1 {
			t.Logf("CaptureNewSpawn %s entry=%d: %d new spawns, took the nearest (%d)", snap.Query.Kind, snap.Query.Entry, n, id)
		}
		if id != 0 {
			return id
		}
		if !time.Now().Before(deadline) {
			return 0
		}
		time.Sleep(spawnDBSettle)
	}
}

// NewSpawnID returns the spawn in after that is not in snap, and how many such
// spawns there are. With several, it returns the one whose stored position is
// nearest to the snapshot position (ties: the highest id).
func NewSpawnID(snap SpawnSnapshot, after []fixture.Spawn) (id uint32, n int) {
	var best float32
	for _, sp := range after {
		if snap.IDs[sp.ID] {
			continue
		}
		n++
		dx, dy := sp.X-snap.X, sp.Y-snap.Y
		d := dx*dx + dy*dy
		if id == 0 || d < best || (d == best && sp.ID > id) {
			id, best = sp.ID, d
		}
	}
	return id, n
}

// canSendGM is true only when the world socket is still open. SessionAlive alone
// is wrong after Close: phase can stay non-zero while writes fail with
// "use of closed network connection".
func (b *ScenarioBot) canSendGM() bool {
	return b != nil && b.World != nil && !b.World.IsStopped()
}

// softGM sends a GM chat command without failing the test. Used only from cleanup.
func softGM(b *ScenarioBot, cmd string) {
	if b == nil || !b.canSendGM() {
		return
	}
	_ = b.World.SendGMCommand(cmd) // ignore closed-conn errors
}

// despawnSpawn removes a persistent spawn completely:
//  1. Fixture.Spawns.DeleteSpawn: the record goes, the spawn does not come back
//     (survives Session.Close) — this is the real cleanup;
//  2. a soft live `.npc delete N` / `.gobject delete N` while the socket is
//     still open (never MustGM: t.Cleanup can run after Close).
//
// A store error fails the test (failStore), but only after step 2 ran.
func (b *ScenarioBot) despawnSpawn(t *testing.T, kind fixture.SpawnKind, spawnID uint32) {
	t.Helper()
	if spawnID == 0 {
		return
	}
	ctx, cancel := opCtx()
	err := b.spawnsStore().DeleteSpawn(ctx, kind, spawnID)
	cancel()
	if err == nil {
		t.Logf("deleted %s spawn %d", kind, spawnID)
	}
	if b.canSendGM() {
		cmd := ".npc delete"
		if kind == fixture.GameObject {
			cmd = ".gobject delete"
		}
		softGM(b, ".gm on")
		softGM(b, fmt.Sprintf("%s %d", cmd, spawnID))
		time.Sleep(spawnDeleteSettle)
	}
	if err != nil {
		failStore(t, fixture.StoreSpawns, fmt.Sprintf("delete %s spawn %d", kind, spawnID), err)
	}
}

// DespawnCreatureSpawn removes a persistent creature spawn completely: the
// spawn record through Fx.Spawns, then a soft live `.npc delete N` if the
// socket is still open. Safe from t.Cleanup.
func (b *ScenarioBot) DespawnCreatureSpawn(t *testing.T, spawnID uint32) {
	t.Helper()
	b.despawnSpawn(t, fixture.Creature, spawnID)
}

// DespawnGameObjectSpawn removes a persistent GO: the spawn record through
// Fx.Spawns, then a soft live `.gobject delete N`.
func (b *ScenarioBot) DespawnGameObjectSpawn(t *testing.T, spawnID uint32) {
	t.Helper()
	b.despawnSpawn(t, fixture.GameObject, spawnID)
}

// DespawnNPC select+`.npc delete` for a unit still in the client cache (when no DB id).
// Soft only — never fails the test if the socket is already closed.
func (b *ScenarioBot) DespawnNPC(t *testing.T, guid uint64) {
	t.Helper()
	if guid == 0 || !b.canSendGM() {
		return
	}
	if b.World.GetObject(guid) == nil {
		return
	}
	softGM(b, ".gm on")
	_ = b.World.SetTarget(guid)
	time.Sleep(80 * time.Millisecond)
	if !b.canSendGM() {
		return
	}
	softGM(b, ".npc delete")
	time.Sleep(spawnDeleteSettle)
}

// DespawnNearbyEntry deletes cache units of entry AND every matching persistent
// spawn (Fx.Spawns) near the bot.
func (b *ScenarioBot) DespawnNearbyEntry(t *testing.T, entry uint32, maxDist float32) {
	t.Helper()
	if maxDist <= 0 {
		maxDist = 100
	}
	if b.canSendGM() {
		softGM(b, ".gm on")
		for _, u := range b.UnitsByEntry(maxDist, entry) {
			b.DespawnNPC(t, u.GUID)
		}
	}
	px, py, _, mapID := float32(0), float32(0), float32(0), uint32(0)
	if b != nil && b.World != nil {
		px, py, _, mapID = b.Pos()
	}
	for _, sp := range b.querySpawns(t, spawnNearQuery(fixture.Creature, entry, mapID, px, py, maxDist)) {
		b.DespawnCreatureSpawn(t, sp.ID)
	}
}

// DespawnNearbyGameObjectEntry deletes all persistent gameobjects of entry near the bot.
func (b *ScenarioBot) DespawnNearbyGameObjectEntry(t *testing.T, entry uint32, maxDist float32) {
	t.Helper()
	if maxDist <= 0 {
		maxDist = 100
	}
	px, py, _, mapID := b.Pos()
	for _, sp := range b.querySpawns(t, spawnNearQuery(fixture.GameObject, entry, mapID, px, py, maxDist)) {
		b.DespawnGameObjectSpawn(t, sp.ID)
	}
}

// SpawnGameObject runs `.gobject add <entry>`, finds the new spawn id by set
// difference (with settle+retry), registers t.Cleanup that removes the spawn,
// and returns the spawn id (0 if it never appeared).
func (b *ScenarioBot) SpawnGameObject(t *testing.T, entry uint32) uint32 {
	t.Helper()
	b.DespawnNearbyGameObjectEntry(t, entry, 80)

	snap := b.SnapshotSpawns(t, fixture.GameObject, entry)
	MustGM(t, b.World, ".gm on")
	MustGM(t, b.World, fmt.Sprintf(".gobject add %d", entry))

	spawnID := b.CaptureNewSpawn(t, snap)
	if spawnID != 0 {
		sid := spawnID
		t.Cleanup(func() { b.DespawnGameObjectSpawn(t, sid) })
		t.Logf("SpawnGameObject entry=%d spawnId=%d", entry, spawnID)
	} else {
		t.Logf("SpawnGameObject entry=%d: no new spawn record within %s — WILL LITTER", entry, spawnCaptureTimeout)
	}
	return spawnID
}

// CaptureCreatureSpawnID returns the highest persistent creature spawn id for
// entry near the bot (after `.npc add`), retrying until the record lands.
// It has no "before" set, so it cannot tell a new spawn from an older one
// with a higher id; prefer SpawnPersistent, or SnapshotSpawns before the GM
// command and CaptureNewSpawn after it.
func (b *ScenarioBot) CaptureCreatureSpawnID(t *testing.T, entry uint32) uint32 {
	t.Helper()
	px, py, _, mapID := b.Pos()
	q := spawnNearQuery(fixture.Creature, entry, mapID, px, py, spawnCaptureRadius)
	deadline := time.Now().Add(spawnCaptureTimeout)
	for {
		if spawns := b.querySpawns(t, q); len(spawns) > 0 {
			return spawns[len(spawns)-1].ID // ascending ID
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(spawnDBSettle)
	}
	t.Logf("CaptureCreatureSpawnID entry=%d: no spawn record near (%.0f,%.0f)", entry, px, py)
	return 0
}

// SpawnPersistent adds a persistent creature (`.npc add`, not temp), waits for live GUID,
// captures the spawn id by set difference, registers spawn + live cleanup.
// Use for training dummies / pull targets.
//
// Do NOT use `.npc add temp` for e2e fixtures: temps are not spawn records,
// live ~120s (TEMPSUMMON_CORPSE_DESPAWN), and select-delete races Session.Close.
func (b *ScenarioBot) SpawnPersistent(t *testing.T, entry uint32, timeout time.Duration) (liveGUID uint64, spawnID uint32) {
	t.Helper()
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	b.DespawnNearbyEntry(t, entry, 100)

	known := map[uint64]struct{}{}
	for _, u := range b.UnitsByEntry(100, entry) {
		known[u.GUID] = struct{}{}
	}

	snap := b.SnapshotSpawns(t, fixture.Creature, entry)
	MustGM(t, b.World, ".gm on")
	MustGM(t, b.World, fmt.Sprintf(".npc add %d", entry))
	spawnID = b.CaptureNewSpawn(t, snap)

	newOnes := b.WaitNewUnits(t, known, []uint32{entry}, timeout)
	if len(newOnes) == 0 {
		Preconditionf(t, "SpawnPersistent: entry %d not in object cache after .npc add", entry)
	}
	// Closest to bot.
	liveGUID = newOnes[0].GUID
	best := float32(1e9)
	px, py, pz, _ := b.Pos()
	for _, u := range newOnes {
		obj := b.World.GetObject(u.GUID)
		if obj == nil || !obj.HasKnownPosition() {
			continue
		}
		ox, oy, oz := obj.InterpolatedPosition()
		d := Distance3D(px, py, pz, ox, oy, oz)
		if d < best {
			best = d
			liveGUID = u.GUID
		}
	}
	t.Logf("SpawnPersistent entry=%d live=0x%X spawn=%d dist=%.1f", entry, liveGUID, spawnID, best)

	sid, lg := spawnID, liveGUID
	t.Cleanup(func() {
		if sid != 0 {
			b.DespawnCreatureSpawn(t, sid)
			return
		}
		// Last resort: select delete (may no-op if cache empty / session dead).
		b.DespawnNPC(t, lg)
		t.Logf("SpawnPersistent cleanup: no spawn id for entry live=0x%X — may litter until purge", lg)
	})
	return liveGUID, spawnID
}
