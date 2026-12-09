package sqlstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// Spawns is the acore_world store.
type Spawns struct{ c *Conn }

var _ fixture.Spawns = (*Spawns)(nil)

// NewSpawns returns the Spawns store over c.
func NewSpawns(c *Conn) *Spawns { return &Spawns{c: c} }

// Close closes the store's Conn (a no-op for a borrowed handle).
func (s *Spawns) Close() error { return s.c.Close() }

// QuerySpawns implements fixture.Spawns. On AzerothCore a `.npc add` row
// lands after the command's reply; callers keep their settle-and-retry.
func (s *Spawns) QuerySpawns(ctx context.Context, q fixture.SpawnQuery) ([]fixture.Spawn, error) {
	db, err := open(ctx, s.c, fixture.StoreSpawns)
	if err != nil {
		return nil, err
	}
	out, err := QuerySpawns(ctx, db, q)
	return out, Unavailable(err)
}

// DeleteSpawn implements fixture.Spawns. It removes the row only; the live
// object stays until the harness sends `.npc delete` / `.gobject delete`.
func (s *Spawns) DeleteSpawn(ctx context.Context, kind fixture.SpawnKind, id uint32) error {
	db, err := open(ctx, s.c, fixture.StoreSpawns)
	if err != nil {
		return err
	}
	return Unavailable(DeleteSpawn(ctx, db, kind, id))
}

func spawnTable(kind fixture.SpawnKind) (string, error) {
	switch kind {
	case fixture.Creature:
		return "creature", nil
	case fixture.GameObject:
		return "gameobject", nil
	default:
		return "", fmt.Errorf("%w: spawn kind %d", fixture.ErrUnsupported, uint8(kind))
	}
}

// BuildSpawnQuery returns the SELECT and its arguments for q.
func BuildSpawnQuery(q fixture.SpawnQuery) (string, []any, error) {
	table, err := spawnTable(q.Kind)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT guid, id, map, position_x, position_y, position_z, spawnMask, phaseMask FROM %s WHERE ", table)
	var conds []string
	var args []any
	if q.Entry != 0 {
		conds = append(conds, "id=?")
		args = append(args, q.Entry)
	}
	conds = append(conds, "map=?")
	args = append(args, q.Map)
	if q.HasBox() {
		conds = append(conds, "position_x BETWEEN ? AND ?", "position_y BETWEEN ? AND ?")
		args = append(args, q.MinX, q.MaxX, q.MinY, q.MaxY)
	}
	if q.SpawnMask != 0 {
		conds = append(conds, "(spawnMask & ?) <> 0")
		args = append(args, q.SpawnMask)
	}
	if q.PhaseMask != 0 {
		conds = append(conds, "(phaseMask & ?) <> 0")
		args = append(args, q.PhaseMask)
	}
	b.WriteString(strings.Join(conds, " AND "))
	b.WriteString(" ORDER BY guid")
	return b.String(), args, nil
}

// QuerySpawns runs BuildSpawnQuery(q) and returns rows in ascending id order.
func QuerySpawns(ctx context.Context, q Querier, sq fixture.SpawnQuery) ([]fixture.Spawn, error) {
	query, args, err := BuildSpawnQuery(sq)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fixture.Spawn
	for rows.Next() {
		var s fixture.Spawn
		if err := rows.Scan(&s.ID, &s.Entry, &s.Map, &s.X, &s.Y, &s.Z, &s.SpawnMask, &s.PhaseMask); err != nil {
			return out, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteSpawn deletes the spawn row. id 0 and missing rows are no-ops.
func DeleteSpawn(ctx context.Context, q Querier, kind fixture.SpawnKind, id uint32) error {
	if id == 0 {
		return nil
	}
	table, err := spawnTable(kind)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "DELETE FROM "+table+" WHERE guid=?", id)
	return err
}
