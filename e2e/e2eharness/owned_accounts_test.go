package e2eharness

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// recAccounts records Accounts calls; DeleteAccount returns the queued errors
// first, then nil.
type recAccounts struct {
	mu        sync.Mutex
	calls     []string
	created   map[string]fixture.AccountID
	deleteErr []error
}

func (a *recAccounts) log(s string) { a.mu.Lock(); a.calls = append(a.calls, s); a.mu.Unlock() }

func (a *recAccounts) EnsureAccount(context.Context, string, string) (fixture.AccountID, error) {
	return 0, errors.New("unexpected EnsureAccount")
}

func (a *recAccounts) CreateAccount(_ context.Context, name, _ string) (fixture.AccountID, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.created[name]; ok {
		return 0, fixture.ErrExists
	}
	id := fixture.AccountID(len(a.created) + 1)
	a.created[name] = id
	a.calls = append(a.calls, "create "+name)
	return id, nil
}

func (a *recAccounts) SetGMLevel(_ context.Context, name string, level uint8) error {
	a.log("gm " + name + " " + string('0'+rune(level)))
	return nil
}

func (a *recAccounts) DeleteAccount(_ context.Context, _ fixture.AccountID, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.deleteErr) > 0 {
		err := a.deleteErr[0]
		a.deleteErr = a.deleteErr[1:]
		a.calls = append(a.calls, "delete-retry "+name)
		return err
	}
	a.calls = append(a.calls, "delete "+name)
	return nil
}

// seqState answers PurgeAccount from a queue of results (then nil).
type seqState struct {
	fixture.State
	mu    sync.Mutex
	purge []error
	n     int
}

func (s *seqState) PurgeAccount(context.Context, fixture.AccountID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	if len(s.purge) == 0 {
		return nil
	}
	err := s.purge[0]
	s.purge = s.purge[1:]
	return err
}

func fastPolls(t *testing.T) {
	old := fixture.DeleteAccountPoll
	fixture.DeleteAccountPoll = time.Millisecond
	t.Cleanup(func() { fixture.DeleteAccountPoll = old })
}

func TestDeleteOwnedAccountOrder(t *testing.T) {
	fastPolls(t)
	acc := &recAccounts{created: map[string]fixture.AccountID{}, deleteErr: []error{fixture.ErrOnline}}
	st := &seqState{purge: []error{fixture.ErrOnline, fixture.ErrHasCharacters, fixture.ErrHasCharacters}}
	fx := fixture.New("test", acc, st, nil)
	var deletes []string
	old := deleteAccountCharacters
	deleteAccountCharacters = func(_ context.Context, account, _ string) error {
		deletes = append(deletes, account)
		return nil
	}
	t.Cleanup(func() { deleteAccountCharacters = old })

	if err := DeleteOwnedAccount(context.Background(), fx, 7, "OWN", "pw"); err != nil {
		t.Fatal(err)
	}
	// Characters are deleted once: the second ErrHasCharacters comes within
	// the redelete interval.
	if len(deletes) != 1 || deletes[0] != "OWN" {
		t.Fatalf("protocol deletes: %v", deletes)
	}
	want := []string{"gm OWN 0", "gm OWN 0", "delete-retry OWN", "delete OWN"}
	if len(acc.calls) != len(want) {
		t.Fatalf("calls %v want %v", acc.calls, want)
	}
	for i := range want {
		if acc.calls[i] != want[i] {
			t.Fatalf("calls %v want %v", acc.calls, want)
		}
	}
	// online, has, has, nil (loop) + nil (inside Fixture.DeleteAccount)
	if st.n != 5 {
		t.Fatalf("purge calls %d", st.n)
	}
}

func TestDeleteOwnedAccountStopsOnDeadline(t *testing.T) {
	fastPolls(t)
	acc := &recAccounts{created: map[string]fixture.AccountID{}}
	st := &seqState{}
	for i := 0; i < 1000; i++ {
		st.purge = append(st.purge, fixture.ErrOnline)
	}
	fx := fixture.New("test", acc, st, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := DeleteOwnedAccount(ctx, fx, 7, "OWN", "pw")
	if !errors.Is(err, fixture.ErrOnline) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	for _, c := range acc.calls {
		if c == "delete OWN" {
			t.Fatal("must not delete an account whose characters are online")
		}
	}
}

func TestDeleteOwnedAccountNeedsState(t *testing.T) {
	acc := &recAccounts{created: map[string]fixture.AccountID{}}
	fx := fixture.New("test", acc, nil, nil)
	if err := DeleteOwnedAccount(context.Background(), fx, 7, "OWN", "pw"); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
}

// TestCreateOwnedAccountsRegistersCleanup: accounts are created (not
// ensured), granted GM, and deleted when the test ends.
func TestCreateOwnedAccountsRegistersCleanup(t *testing.T) {
	fastPolls(t)
	acc := &recAccounts{created: map[string]fixture.AccountID{}}
	fx := fixture.New("test", acc, &seqState{}, nil)
	t.Run("scenario", func(t *testing.T) {
		ids := createOwnedAccounts(t, fx, []BotIdent{{Account: "own1"}, {Account: "own2"}})
		if len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
			t.Fatalf("ids %v", ids)
		}
	})
	want := []string{"create OWN1", "gm OWN1 3", "create OWN2", "gm OWN2 3",
		// cleanup is LIFO: the second account goes first
		"gm OWN2 0", "gm OWN2 0", "delete OWN2", "gm OWN1 0", "gm OWN1 0", "delete OWN1"}
	if len(acc.calls) != len(want) {
		t.Fatalf("calls %v want %v", acc.calls, want)
	}
	for i := range want {
		if acc.calls[i] != want[i] {
			t.Fatalf("calls %v want %v", acc.calls, want)
		}
	}
}
