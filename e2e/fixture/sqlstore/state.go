package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// State is the acore_characters store.
type State struct{ c *Conn }

var _ fixture.State = (*State)(nil)

// NewState returns the State store over c.
func NewState(c *Conn) *State { return &State{c: c} }

// Close closes the store's Conn (a no-op for a borrowed handle).
func (s *State) Close() error { return s.c.Close() }

// LoadCharacter implements fixture.State. AzerothCore saves asynchronously,
// so the result can lag a `.save`; callers poll.
func (s *State) LoadCharacter(ctx context.Context, guid fixture.GUID, f fixture.Facet) (*fixture.Character, error) {
	db, err := open(ctx, s.c, fixture.StoreState)
	if err != nil {
		return nil, err
	}
	ch, err := LoadCharacter(ctx, db, guid.Low(), f)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: character guid %d", fixture.ErrNotFound, guid.Low())
	}
	if err != nil {
		return nil, Unavailable(err)
	}
	ch.GUID = guid
	return ch, nil
}

// ShiftLogoutTime implements fixture.State.
func (s *State) ShiftLogoutTime(ctx context.Context, guid fixture.GUID, d time.Duration) error {
	db, err := open(ctx, s.c, fixture.StoreState)
	if err != nil {
		return err
	}
	low := guid.Low()
	var online int
	switch err := db.QueryRowContext(ctx, `SELECT online FROM characters WHERE guid = ?`, low).Scan(&online); {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: character guid %d", fixture.ErrNotFound, low)
	case err != nil:
		return Unavailable(err)
	}
	if online != 0 {
		return fmt.Errorf("%w: character guid %d", fixture.ErrOnline, low)
	}
	secs := int64(d / time.Second)
	if secs < 0 {
		_, err = db.ExecContext(ctx, `UPDATE characters SET logout_time = logout_time - ? WHERE guid = ?`, -secs, low)
	} else {
		_, err = db.ExecContext(ctx, `UPDATE characters SET logout_time = logout_time + ? WHERE guid = ?`, secs, low)
	}
	return Unavailable(err)
}

// ClearGuildState implements fixture.State: CleanupGuildForLeader, then
// CleanupPlayer, in the order the harness has always used. It deletes rows
// under a running server, which is safe only for characters created by the
// test.
func (s *State) ClearGuildState(ctx context.Context, guid fixture.GUID) error {
	db, err := open(ctx, s.c, fixture.StoreState)
	if err != nil {
		return err
	}
	low := uint64(guid.Low())
	if err := CleanupGuildForLeader(ctx, db, low); err != nil {
		return Unavailable(err)
	}
	return Unavailable(CleanupPlayer(ctx, db, low))
}

// PurgeAccount implements fixture.State.
func (s *State) PurgeAccount(ctx context.Context, id fixture.AccountID) error {
	db, err := open(ctx, s.c, fixture.StoreState)
	if err != nil {
		return err
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM characters WHERE account = ? AND online <> 0`, id).Scan(&n); err != nil {
		return Unavailable(err)
	}
	if n != 0 {
		return fmt.Errorf("%w: %d character(s) of account %d", fixture.ErrOnline, n, id)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM characters WHERE account = ?`, id).Scan(&n); err != nil {
		return Unavailable(err)
	}
	if n != 0 {
		return fmt.Errorf("%w: %d character(s) of account %d", fixture.ErrHasCharacters, n, id)
	}
	// The account-scoped character rows AccountMgr::DeleteAccount removes in
	// addition to Player::DeleteFromDB's character-scoped cleanup.
	for _, q := range []string{
		`DELETE FROM account_tutorial WHERE accountId = ?`,
		`DELETE FROM account_data WHERE accountId = ?`,
	} {
		if _, err := db.ExecContext(ctx, q, id); err != nil {
			return Unavailable(err)
		}
	}
	return nil
}

// --- statements (raw database/sql errors) ---

// LoadCharacter reads the facets f of character guid (the characters.guid
// value, passed through unchanged). sql.ErrNoRows if the character does not
// exist. Character.GUID is set to guid.
func LoadCharacter(ctx context.Context, q Querier, guid uint32, f fixture.Facet) (*fixture.Character, error) {
	ch := &fixture.Character{GUID: fixture.GUID(guid)}
	var (
		account uint32
		online  int
		money   uint32
	)
	if err := q.QueryRowContext(ctx, `SELECT account, online, money FROM characters WHERE guid = ?`, guid).
		Scan(&account, &online, &money); err != nil {
		return nil, err
	}
	ch.Account = fixture.AccountID(account)
	if f.Has(fixture.FacetOnline) {
		ch.Online = online != 0
	}
	if f.Has(fixture.FacetMoney) {
		ch.Money = money
	}
	if f.Has(fixture.FacetInventory) {
		items, err := queryItems(ctx, q, `
			SELECT ii.guid, ii.itemEntry, ii.count, ci.bag, ci.slot
			FROM character_inventory ci
			INNER JOIN item_instance ii ON ii.guid = ci.item
			WHERE ci.guid = ? ORDER BY ci.bag, ci.slot`, guid, true)
		if err != nil {
			return nil, err
		}
		ch.Inventory = items
	}
	if f.Has(fixture.FacetMail) {
		items, err := queryItems(ctx, q, `
			SELECT ii.guid, ii.itemEntry, ii.count
			FROM mail_items mi
			INNER JOIN mail m ON m.id = mi.mail_id
			INNER JOIN item_instance ii ON ii.guid = mi.item_guid
			WHERE m.receiver = ? ORDER BY mi.mail_id, ii.guid`, guid, false)
		if err != nil {
			return nil, err
		}
		ch.Mail = items
	}
	if f.Has(fixture.FacetQuests) {
		quests := map[uint32]fixture.Quest{}
		err := eachRow(ctx, q, `SELECT quest, status FROM character_queststatus WHERE guid = ?`, guid,
			func(r *sql.Rows) error {
				var quest uint32
				var status uint8
				if err := r.Scan(&quest, &status); err != nil {
					return err
				}
				qs := quests[quest]
				qs.Status, qs.InLog = status, true
				quests[quest] = qs
				return nil
			})
		if err != nil {
			return nil, err
		}
		err = eachRow(ctx, q, `SELECT quest FROM character_queststatus_rewarded WHERE guid = ? AND active = 1`, guid,
			func(r *sql.Rows) error {
				var quest uint32
				if err := r.Scan(&quest); err != nil {
					return err
				}
				qs := quests[quest]
				qs.Rewarded = true
				quests[quest] = qs
				return nil
			})
		if err != nil {
			return nil, err
		}
		ch.Quests = quests
	}
	if f.Has(fixture.FacetSpells) {
		set, err := querySet(ctx, q, `SELECT spell FROM character_spell WHERE guid = ?`, guid)
		if err != nil {
			return nil, err
		}
		ch.Spells = set
	}
	if f.Has(fixture.FacetCooldowns) {
		// Login drops entries that already ended (Player::_LoadSpellCooldowns).
		cds := map[uint32]time.Time{}
		err := eachRow(ctx, q, `SELECT spell, time FROM character_spell_cooldown WHERE guid = ? AND time > UNIX_TIMESTAMP()`, guid,
			func(r *sql.Rows) error {
				var spell uint32
				var end int64
				if err := r.Scan(&spell, &end); err != nil {
					return err
				}
				cds[spell] = time.Unix(end, 0)
				return nil
			})
		if err != nil {
			return nil, err
		}
		ch.Cooldowns = cds
	}
	if f.Has(fixture.FacetAchievements) {
		set, err := querySet(ctx, q, `SELECT achievement FROM character_achievement WHERE guid = ?`, guid)
		if err != nil {
			return nil, err
		}
		ch.Achievements = set
	}
	if f.Has(fixture.FacetAuras) {
		var auras []uint32
		err := eachRow(ctx, q, `SELECT spell FROM character_aura WHERE guid = ? ORDER BY spell`, guid,
			func(r *sql.Rows) error {
				var spell uint32
				if err := r.Scan(&spell); err != nil {
					return err
				}
				auras = append(auras, spell)
				return nil
			})
		if err != nil {
			return nil, err
		}
		ch.Auras = auras
	}
	if f.Has(fixture.FacetInstanceBinds) {
		var binds []fixture.InstanceBind
		err := eachRow(ctx, q, `
			SELECT i.map, i.id, i.difficulty
			FROM character_instance ci
			INNER JOIN instance i ON i.id = ci.instance
			WHERE ci.guid = ? ORDER BY i.id`, guid,
			func(r *sql.Rows) error {
				var b fixture.InstanceBind
				if err := r.Scan(&b.Map, &b.InstanceID, &b.Difficulty); err != nil {
					return err
				}
				binds = append(binds, b)
				return nil
			})
		if err != nil {
			return nil, err
		}
		ch.InstanceBinds = binds
	}
	if f.Has(fixture.FacetGuild) {
		id, err := guildOf(ctx, q, guid)
		if err != nil {
			return nil, err
		}
		ch.GuildID = id
	}
	return ch, nil
}

// guildOf returns guild_member.guildid, else the guild the character leads,
// else 0.
func guildOf(ctx context.Context, q Querier, guid uint32) (uint32, error) {
	var id uint32
	err := q.QueryRowContext(ctx, `SELECT guildid FROM guild_member WHERE guid = ?`, guid).Scan(&id)
	if err == nil && id != 0 {
		return id, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	err = q.QueryRowContext(ctx, `SELECT guildid FROM guild WHERE leaderguid = ?`, guid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func eachRow(ctx context.Context, q Querier, query string, arg any, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func querySet(ctx context.Context, q Querier, query string, arg any) (map[uint32]bool, error) {
	set := map[uint32]bool{}
	err := eachRow(ctx, q, query, arg, func(r *sql.Rows) error {
		var id uint32
		if err := r.Scan(&id); err != nil {
			return err
		}
		set[id] = true
		return nil
	})
	return set, err
}

func queryItems(ctx context.Context, q Querier, query string, arg any, placed bool) ([]fixture.Item, error) {
	var items []fixture.Item
	err := eachRow(ctx, q, query, arg, func(r *sql.Rows) error {
		var it fixture.Item
		dest := []any{&it.GUID, &it.Entry, &it.Count}
		if placed {
			dest = append(dest, &it.Container, &it.Slot)
		}
		if err := r.Scan(dest...); err != nil {
			return err
		}
		items = append(items, it)
		return nil
	})
	return items, err
}

// CharacterMoney reads characters.money for guid.
func CharacterMoney(ctx context.Context, q Querier, guid uint64) (uint32, error) {
	var m uint32
	err := q.QueryRowContext(ctx, `SELECT money FROM characters WHERE guid=?`, guid).Scan(&m)
	return m, err
}

// CharacterInventoryCount sums item_instance.count for entry in character_inventory.
func CharacterInventoryCount(ctx context.Context, q Querier, guid uint64, entry uint32) (int, error) {
	var n sql.NullInt64
	err := q.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(ii.count), 0)
		FROM character_inventory ci
		INNER JOIN item_instance ii ON ii.guid = ci.item
		WHERE ci.guid=? AND ii.itemEntry=?`, guid, entry).Scan(&n)
	if err != nil {
		return 0, err
	}
	if !n.Valid {
		return 0, nil
	}
	return int(n.Int64), nil
}

// QuestStatus returns character_queststatus.status for guid+quest, or
// (0, false, nil) if no row.
func QuestStatus(ctx context.Context, q Querier, guid uint64, questID uint32) (status uint8, ok bool, err error) {
	err = q.QueryRowContext(ctx,
		`SELECT status FROM character_queststatus WHERE guid=? AND quest=?`,
		guid, questID,
	).Scan(&status)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return status, true, nil
}

// CleanupPlayer removes guild membership and petition rows for a character guid.
func CleanupPlayer(ctx context.Context, q Querier, guid uint64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM guild_member WHERE guid=?`, guid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE ps FROM petition_sign ps WHERE ps.playerguid=? OR ps.ownerguid=?`, guid, guid); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM petition WHERE ownerguid=?`, guid); err != nil {
		return err
	}
	return nil
}

// CleanupGuildForLeader deletes the guild led by leaderGUID with its bank,
// ranks, logs and members. No guild is not an error. Errors of the individual
// deletes are ignored, as the harness always did; only a failed lookup is
// returned.
func CleanupGuildForLeader(ctx context.Context, q Querier, leaderGUID uint64) error {
	var guildID uint32
	if err := q.QueryRowContext(ctx, `SELECT guildid FROM guild WHERE leaderguid=?`, leaderGUID).Scan(&guildID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_bank_item WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_bank_right WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_bank_tab WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_bank_eventlog WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_eventlog WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_member_withdraw WHERE guid IN (SELECT guid FROM guild_member WHERE guildid=?)`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_member WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild_rank WHERE guildid=?`, guildID)
	_, _ = q.ExecContext(ctx, `DELETE FROM guild WHERE guildid=?`, guildID)
	return nil
}
