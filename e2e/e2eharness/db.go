package e2eharness

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/sqlstore"
)

// OpenAuthDB opens and pings the auth database (acore_auth). It returns an
// error wrapping fixture.ErrNotConfigured when E2E_AUTH_DSN is set to "".
func OpenAuthDB() (*sql.DB, error) {
	return openPinged(storeDSN("E2E_AUTH_DSN", AuthDSN), fixture.StoreAccounts)
}

// openPinged opens dsn and pings it; dsn == "" means the store is off.
func openPinged(dsn, store string) (*sql.DB, error) {
	if dsn == "" {
		return nil, fixture.NotConfiguredError(store)
	}
	db, err := sql.Open(fixtureDriver, dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// OpenCharDB opens and pings the characters database (acore_characters). It
// returns an error wrapping fixture.ErrNotConfigured when E2E_CHAR_DSN is set
// to "".
func OpenCharDB() (*sql.DB, error) {
	return openPinged(storeDSN("E2E_CHAR_DSN", CharDSN), fixture.StoreState)
}

// OpenWorldDB opens and pings the world database (acore_world) — used for
// spawn-id cleanup of persistent `.npc add` / `.gobject add` residue. It
// returns an error wrapping fixture.ErrNotConfigured when E2E_WORLD_DSN is set
// to "".
func OpenWorldDB() (*sql.DB, error) {
	return openPinged(storeDSN("E2E_WORLD_DSN", WorldDSN), fixture.StoreSpawns)
}

// EnsureAccount creates or updates an account with the given password (SRP6).
//
// Deprecated: use Fixture.Accounts.EnsureAccount (ScenarioBot.Fx). This
// wrapper runs the same statements through fixture/sqlstore.
func EnsureAccount(db *sql.DB, username, password string) error {
	if db == nil {
		return fixture.NotConfiguredError(fixture.StoreAccounts)
	}
	_, err := sqlstore.EnsureAccount(context.Background(), db, username, password)
	return err
}

// SetGM sets GM level for an account on all realms (RealmID=-1).
//
// Deprecated: use Fixture.Accounts.SetGMLevel (ScenarioBot.Fx). This wrapper
// runs the same statements through fixture/sqlstore.
func SetGM(db *sql.DB, username string, level int) error {
	if db == nil {
		return fixture.NotConfiguredError(fixture.StoreAccounts)
	}
	return sqlstore.SetGM(context.Background(), db, username, level)
}

// CleanupPlayer removes guild membership and petition rows for a character guid.
//
// Deprecated: use Fixture.State.ClearGuildState (ScenarioBot.Fx).
func CleanupPlayer(db *sql.DB, guid uint64) error {
	if db == nil {
		return fixture.NotConfiguredError(fixture.StoreState)
	}
	return sqlstore.CleanupPlayer(context.Background(), db, guid)
}

// CleanupGuildForLeader deletes the guild led by leaderGUID with its bank,
// ranks, logs and members. Errors are ignored.
//
// Deprecated: use Fixture.State.ClearGuildState (ScenarioBot.Fx).
func CleanupGuildForLeader(db *sql.DB, leaderGUID uint64) {
	if db == nil {
		return
	}
	_ = sqlstore.CleanupGuildForLeader(context.Background(), db, leaderGUID)
}

// SeedGuildCharter inserts a guild charter item + petition row for ownerGUID.
// The owner must be offline (or re-login after seed) so worldserver loads the item.
//
// Deprecated: no test uses it; SQL-only (AzerothCore schema). Obtain items
// through GM `.additem` and the protocol instead.
func SeedGuildCharter(db *sql.DB, ownerGUID uint64, guildName string) (itemLow uint32, petitionID uint32, err error) {
	// Ensure world will not treat the character as still online and overwrite inventory.
	_, _ = db.Exec(`UPDATE characters SET online=0 WHERE guid=?`, ownerGUID)

	var maxItem uint32
	if err = db.QueryRow(`SELECT IFNULL(MAX(guid),0) FROM item_instance`).Scan(&maxItem); err != nil {
		return 0, 0, err
	}
	itemLow = maxItem + 1

	petitionID = uint32(time.Now().Unix()%0x7fffffff) + 1
	for {
		var n int
		_ = db.QueryRow(`SELECT COUNT(*) FROM petition WHERE petition_id=?`, petitionID).Scan(&n)
		if n == 0 {
			break
		}
		petitionID++
	}

	// 12 enchantment slots * 3 fields = 36 ints; petition_id in first.
	ench := fmt.Sprintf("%d 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0", petitionID)

	tx, err := db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	if _, err = tx.Exec(`DELETE FROM petition_sign WHERE ownerguid=?`, ownerGUID); err != nil {
		return 0, 0, err
	}
	if _, err = tx.Exec(`DELETE FROM petition WHERE ownerguid=? AND type=9`, ownerGUID); err != nil {
		return 0, 0, err
	}
	if _, err = tx.Exec(`
		DELETE ci FROM character_inventory ci
		INNER JOIN item_instance ii ON ii.guid=ci.item
		WHERE ci.guid=? AND ii.itemEntry=?`, ownerGUID, ItemGuildCharter); err != nil {
		return 0, 0, err
	}
	if _, err = tx.Exec(`DELETE FROM item_instance WHERE owner_guid=? AND itemEntry=?`, ownerGUID, ItemGuildCharter); err != nil {
		return 0, 0, err
	}

	if _, err = tx.Exec(`
		INSERT INTO item_instance
		(guid, itemEntry, owner_guid, creatorGuid, giftCreatorGuid, count, duration, charges, flags, enchantments, randomPropertyId, durability, playedTime, text)
		VALUES (?, ?, ?, 0, 0, 1, 0, '0 0 0 0 0 ', 1, ?, 0, 0, 0, '')`,
		itemLow, ItemGuildCharter, ownerGUID, ench,
	); err != nil {
		return 0, 0, fmt.Errorf("item_instance: %w", err)
	}

	// Backpack slots in bag 0 are 23..38 (0..18 equipment, 19..22 bags).
	slot := -1
	for s := 23; s <= 38; s++ {
		var n int
		_ = tx.QueryRow(`SELECT COUNT(*) FROM character_inventory WHERE guid=? AND bag=0 AND slot=?`, ownerGUID, s).Scan(&n)
		if n == 0 {
			slot = s
			break
		}
	}
	if slot < 0 {
		return 0, 0, fmt.Errorf("no free backpack slot")
	}
	if _, err = tx.Exec(`INSERT INTO character_inventory (guid, bag, slot, item) VALUES (?, 0, ?, ?)`, ownerGUID, slot, itemLow); err != nil {
		return 0, 0, fmt.Errorf("character_inventory: %w", err)
	}
	if _, err = tx.Exec(
		`INSERT INTO petition (ownerguid, petitionguid, petition_id, name, type) VALUES (?,?,?,?,9)`,
		ownerGUID, itemLow, petitionID, guildName,
	); err != nil {
		return 0, 0, fmt.Errorf("petition: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, err
	}
	return itemLow, petitionID, nil
}

// SeedStackableItem places a tradable stackable item into the first free backpack slot.
// Character should be offline (or re-login after seed).
//
// Deprecated: no test uses it; SQL-only (AzerothCore schema).
func SeedStackableItem(db *sql.DB, ownerGUID uint64, itemEntry, count uint32) (itemLow uint32, bag uint32, slot uint8, err error) {
	var maxItem uint32
	if err = db.QueryRow(`SELECT IFNULL(MAX(guid),0) FROM item_instance`).Scan(&maxItem); err != nil {
		return 0, 0, 0, err
	}
	itemLow = maxItem + 1

	tx, err := db.Begin()
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()

	// Clear prior copies of this entry in backpack for a clean seed.
	if _, err = tx.Exec(`
		DELETE ci FROM character_inventory ci
		INNER JOIN item_instance ii ON ii.guid=ci.item
		WHERE ci.guid=? AND ii.itemEntry=?`, ownerGUID, itemEntry); err != nil {
		return 0, 0, 0, err
	}
	if _, err = tx.Exec(`DELETE FROM item_instance WHERE owner_guid=? AND itemEntry=?`, ownerGUID, itemEntry); err != nil {
		return 0, 0, 0, err
	}

	ench := "0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	if _, err = tx.Exec(`
		INSERT INTO item_instance
		(guid, itemEntry, owner_guid, creatorGuid, giftCreatorGuid, count, duration, charges, flags, enchantments, randomPropertyId, durability, playedTime, text)
		VALUES (?, ?, ?, 0, 0, ?, 0, '0 0 0 0 0 ', 0, ?, 0, 0, 0, '')`,
		itemLow, itemEntry, ownerGUID, count, ench,
	); err != nil {
		return 0, 0, 0, fmt.Errorf("item_instance: %w", err)
	}

	slotFound := -1
	for s := 23; s <= 38; s++ {
		var n int
		_ = tx.QueryRow(`SELECT COUNT(*) FROM character_inventory WHERE guid=? AND bag=0 AND slot=?`, ownerGUID, s).Scan(&n)
		if n == 0 {
			slotFound = s
			break
		}
	}
	if slotFound < 0 {
		return 0, 0, 0, fmt.Errorf("no free backpack slot")
	}
	if _, err = tx.Exec(`INSERT INTO character_inventory (guid, bag, slot, item) VALUES (?, 0, ?, ?)`, ownerGUID, slotFound, itemLow); err != nil {
		return 0, 0, 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	return itemLow, 0, uint8(slotFound), nil
}

// ItemGUID packs a HighGuid::Item ObjectGuid from the item_instance low guid.
func ItemGUID(low uint32) uint64 {
	return uint64(low) | (uint64(0x4000) << 48)
}

// CountGuildBankItems returns number of rows in guild_bank_item for guild/tab (tab < 0 = all).
//
// Deprecated: no test uses it; SQL-only (AzerothCore schema).
func CountGuildBankItems(db *sql.DB, guildID uint32, tab int) (int, error) {
	var n int
	var err error
	if tab < 0 {
		err = db.QueryRow(`SELECT COUNT(*) FROM guild_bank_item WHERE guildid=?`, guildID).Scan(&n)
	} else {
		err = db.QueryRow(`SELECT COUNT(*) FROM guild_bank_item WHERE guildid=? AND TabId=?`, guildID, tab).Scan(&n)
	}
	return n, err
}

// GuildBankMoney returns guild.BankMoney for guildID.
//
// Deprecated: no test uses it; SQL-only (AzerothCore schema).
func GuildBankMoney(db *sql.DB, guildID uint32) (uint64, error) {
	var m uint64
	err := db.QueryRow(`SELECT BankMoney FROM guild WHERE guildid=?`, guildID).Scan(&m)
	return m, err
}

// CountGuildBankTabs returns purchased tab count.
//
// Deprecated: no test uses it; SQL-only (AzerothCore schema).
func CountGuildBankTabs(db *sql.DB, guildID uint32) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM guild_bank_tab WHERE guildid=?`, guildID).Scan(&n)
	return n, err
}
