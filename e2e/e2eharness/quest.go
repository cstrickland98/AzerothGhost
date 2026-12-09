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

// QuestStatus returns character_queststatus.status for guid+quest, or
// (0, false) if no row (quest never taken / wiped).
//
// Call SaveCharacter first for online players so the worldserver flushes.
//
// Deprecated: use Fixture.State.LoadCharacter with FacetQuests (ScenarioBot.Fx).
func QuestStatus(db *sql.DB, charGUID uint64, questID uint32) (status uint8, ok bool, err error) {
	if db == nil {
		return 0, false, fixture.NotConfiguredError(fixture.StoreState)
	}
	return sqlstore.QuestStatus(context.Background(), db, charGUID, questID)
}

// MustQuestStatus fails the test on SQL error.
//
// Deprecated: takes a *sql.DB; use the ScenarioBot quest helpers.
func MustQuestStatus(t *testing.T, db *sql.DB, charGUID uint64, questID uint32) (status uint8, ok bool) {
	t.Helper()
	status, ok, err := QuestStatus(db, charGUID, questID)
	if err != nil {
		t.Fatalf("quest status guid=%d quest=%d: %v", charGUID, questID, err)
	}
	return status, ok
}

// WaitQuestStatus polls DB until status matches want.
// Prefer AssertQuestStatusEqual after SaveCharacter for one-shot checks.
//
// Deprecated: takes a *sql.DB; use the ScenarioBot quest helpers.
func WaitQuestStatus(t *testing.T, db *sql.DB, charGUID uint64, questID uint32, want uint8, timeout time.Duration) uint8 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last uint8
	var lastOK bool
	for time.Now().Before(deadline) {
		st, ok := MustQuestStatus(t, db, charGUID, questID)
		last, lastOK = st, ok
		if ok && st == want {
			return st
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !lastOK {
		t.Fatalf("quest %d: no character_queststatus row for guid=%d within %s", questID, charGUID, timeout)
	}
	t.Fatalf("quest %d status=%d want=%d within %s", questID, last, want, timeout)
	return last
}

// AssertQuestStatusEqual saves and asserts quest status.
//
// Deprecated: takes a *sql.DB; use ScenarioBot.AssertQuestStatus.
func AssertQuestStatusEqual(t *testing.T, db *sql.DB, sess *Session, questID uint32, want uint8) {
	t.Helper()
	SaveCharacter(t, sess.World)
	// Extra poll — .save is not always instant on all cores.
	deadline := time.Now().Add(5 * time.Second)
	var last uint8
	var lastOK bool
	for time.Now().Before(deadline) {
		st, ok := MustQuestStatus(t, db, sess.GUID, questID)
		last, lastOK = st, ok
		if ok && st == want {
			t.Logf("quest %d status=%d (want %d) OK", questID, st, want)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !lastOK {
		t.Fatalf("quest %d: no DB row after save (guid=%d) — want status=%d", questID, sess.GUID, want)
	}
	t.Fatalf("quest %d status=%d want=%d (guid=%d)", questID, last, want, sess.GUID)
}

// QuestStatusName is a debug label for status bytes.
func QuestStatusName(status uint8) string {
	switch status {
	case QuestStatusNone:
		return "NONE"
	case QuestStatusComplete:
		return "COMPLETE"
	case QuestStatusIncomplete:
		return "INCOMPLETE"
	case QuestStatusFailed:
		return "FAILED"
	default:
		return fmt.Sprintf("STATUS_%d", status)
	}
}
