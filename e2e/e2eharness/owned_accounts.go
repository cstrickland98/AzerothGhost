package e2eharness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/client"
	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// OwnedAccountCleanupTimeout bounds the deletion of one owned account at the
// end of a test, character logout and deletion included.
var OwnedAccountCleanupTimeout = 2 * time.Minute

// ownedCharacterRedelete is how long DeleteOwnedAccount waits for deleted
// characters to disappear before it deletes them again.
const ownedCharacterRedelete = 5 * time.Second

// deleteAccountCharacters is DeleteAccountCharacters; tests replace it.
var deleteAccountCharacters = DeleteAccountCharacters

// createOwnedAccounts creates one new account per identity with
// Accounts.CreateAccount (never an existing one: a name collision is a
// harness failure), registers its deletion on t, and grants GM level 3. The
// deletion is registered before the GM grant and before login, so it runs
// after the sessions close (t.Cleanup is LIFO) and also when login fails.
func createOwnedAccounts(t *testing.T, fx *fixture.Fixture, idents []BotIdent) []fixture.AccountID {
	t.Helper()
	acc := fx.AccountsStore()
	ids := make([]fixture.AccountID, len(idents))
	for i, ident := range idents {
		name := strings.ToUpper(ident.Account)
		ctx, cancel := opCtx()
		id, err := acc.CreateAccount(ctx, name, DefaultPassword)
		cancel()
		if err != nil {
			failStore(t, fixture.StoreAccounts, "create owned account "+name, err)
		}
		ids[i] = id
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), OwnedAccountCleanupTimeout)
			defer cancel()
			if err := DeleteOwnedAccount(ctx, fx, id, name, DefaultPassword); err != nil {
				t.Errorf(e2eFailPrefix+"harness: delete owned account %s (id %d): %v", name, id, err)
				return
			}
			t.Logf("removed test account %s (id %d)", name, id)
		})
		ctx, cancel = opCtx()
		err = acc.SetGMLevel(ctx, name, 3)
		cancel()
		if err != nil {
			failStore(t, fixture.StoreAccounts, "grant GM to "+name, err)
		}
	}
	return ids
}

// DeleteOwnedAccount deletes an account the test created, with its
// characters:
//
//  1. Accounts.SetGMLevel(name, 0): revoke first;
//  2. State.PurgeAccount is polled: while it reports ErrOnline a character is
//     still in the world (logout saves are async); while it reports
//     ErrHasCharacters the characters are deleted through the
//     character-selection protocol (DeleteAccountCharacters), again if they
//     are still there after a few seconds;
//  3. Fixture.DeleteAccount: revoke, purge, then Accounts.DeleteAccount, which
//     is retried while the account is still online (the deletion session
//     itself logs the account in).
//
// It stops at ctx's deadline. id and name must come from the test's own
// CreateAccount; the ownership check is in Accounts.DeleteAccount (step 3).
func DeleteOwnedAccount(ctx context.Context, fx *fixture.Fixture, id fixture.AccountID, name, password string) error {
	if err := fx.AccountsStore().SetGMLevel(ctx, name, 0); err != nil {
		return fmt.Errorf("revoke gm: %w", err)
	}
	st := fx.StateStore()
	var lastDelete time.Time
	for {
		err := st.PurgeAccount(ctx, id)
		switch {
		case err == nil:
			return fx.DeleteAccount(ctx, id, name)
		case errors.Is(err, fixture.ErrHasCharacters) && time.Since(lastDelete) >= ownedCharacterRedelete:
			if derr := deleteAccountCharacters(ctx, name, password); derr != nil {
				return fmt.Errorf("delete characters: %w", derr)
			}
			lastDelete = time.Now()
		case errors.Is(err, fixture.ErrOnline), errors.Is(err, fixture.ErrHasCharacters):
		default:
			return fmt.Errorf("purge account: %w", err)
		}
		timer := time.NewTimer(fixture.DeleteAccountPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("purge account: %w (%w)", err, ctx.Err())
		case <-timer.C:
		}
	}
}

// DeleteAccountCharacters logs in to the character list of account and
// deletes every character on it through the protocol (CMSG_CHAR_DELETE), so
// the server cleans up inventory, spells, pets, groups and its own caches.
// The account must not be in the world.
func DeleteAccountCharacters(ctx context.Context, account, password string) error {
	account = strings.ToUpper(account)
	auth := client.NewAuthClient(account, password)
	realms, err := auth.Authenticate(AuthAddr)
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	if len(realms) == 0 {
		return fmt.Errorf("auth returned no realms")
	}
	w := client.NewWorldClient(account, auth.SessionKey(), func(string, ...interface{}) {})
	defer w.Close()
	lists := make(chan []client.CharEnumEntry, 1)
	w.OnCharList = func(chars []client.CharEnumEntry) {
		select {
		case lists <- chars:
		default:
		}
	}
	deleted := make(chan byte, 1)
	stop := w.AddPacketHook(func(opcode uint16, data []byte) {
		if opcode == 0x003C && len(data) > 0 { // SMSG_CHAR_DELETE
			select {
			case deleted <- data[0]:
			default:
			}
		}
	})
	defer stop()
	if err := w.Connect(realms[0].Address); err != nil {
		return err
	}
	go func() { _ = w.Run() }()
	if err := w.WaitForSessionPhase(client.PhaseAuthed, 20*time.Second); err != nil {
		return err
	}
	for _, send := range []func() error{w.SendReadyForAccountDataTimes, w.SendRealmSplit, w.RequestCharList} {
		if err := send(); err != nil {
			return err
		}
	}
	var chars []client.CharEnumEntry
	select {
	case chars = <-lists:
	case <-ctx.Done():
		return fmt.Errorf("character list: %w", ctx.Err())
	}
	for _, char := range chars {
		if err := w.DeleteCharacter(char.GUID); err != nil {
			return err
		}
		select {
		case code := <-deleted:
			if code != 0x47 { // CHAR_DELETE_SUCCESS
				return fmt.Errorf("delete character %d: response %#x", char.GUID, code)
			}
		case <-ctx.Done():
			return fmt.Errorf("delete character %d: %w", char.GUID, ctx.Err())
		}
	}
	return nil
}
