package fixture

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeAccounts struct {
	log       *[]string
	deleteErr []error // returned in order by DeleteAccount; then nil
	gmErr     error
}

func (f *fakeAccounts) EnsureAccount(context.Context, string, string) (AccountID, error) {
	return 1, nil
}

func (f *fakeAccounts) CreateAccount(context.Context, string, string) (AccountID, error) {
	return 1, nil
}

func (f *fakeAccounts) SetGMLevel(_ context.Context, name string, level uint8) error {
	*f.log = append(*f.log, "gm "+name+" "+string(rune('0'+level)))
	return f.gmErr
}

func (f *fakeAccounts) DeleteAccount(context.Context, AccountID, string) error {
	*f.log = append(*f.log, "delete")
	if len(f.deleteErr) > 0 {
		err := f.deleteErr[0]
		f.deleteErr = f.deleteErr[1:]
		return err
	}
	return nil
}

func (f *fakeAccounts) Close() error {
	*f.log = append(*f.log, "close accounts")
	return nil
}

type fakeState struct {
	notConfigured // the other State methods are not used here
	log           *[]string
	purgeErr      []error
}

func (f *fakeState) PurgeAccount(context.Context, AccountID) error {
	*f.log = append(*f.log, "purge")
	if len(f.purgeErr) > 0 {
		err := f.purgeErr[0]
		f.purgeErr = f.purgeErr[1:]
		return err
	}
	return nil
}

func withPoll(t *testing.T, d time.Duration) {
	t.Helper()
	old := DeleteAccountPoll
	DeleteAccountPoll = d
	t.Cleanup(func() { DeleteAccountPoll = old })
}

func TestNewFillsMissingStores(t *testing.T) {
	f := New("sql", nil, nil, nil)
	ctx := context.Background()
	if _, err := f.Accounts.EnsureAccount(ctx, "a", "b"); !errors.Is(err, ErrNotConfigured) || !strings.Contains(err.Error(), StoreAccounts) {
		t.Fatalf("accounts: %v", err)
	}
	if _, err := f.State.LoadCharacter(ctx, 1, FacetMoney); !errors.Is(err, ErrNotConfigured) || !strings.Contains(err.Error(), StoreState) {
		t.Fatalf("state: %v", err)
	}
	if err := f.Spawns.DeleteSpawn(ctx, Creature, 1); !errors.Is(err, ErrNotConfigured) || !strings.Contains(err.Error(), StoreSpawns) {
		t.Fatalf("spawns: %v", err)
	}
	for _, s := range []string{StoreAccounts, StoreState, StoreSpawns} {
		if f.Configured(s) {
			t.Fatalf("%s reported configured", s)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNilFixtureAccessors(t *testing.T) {
	var f *Fixture
	if f.Configured(StoreState) {
		t.Fatal("nil fixture configured")
	}
	if err := f.StateStore().ShiftLogoutTime(context.Background(), 1, time.Hour); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	g := &Fixture{} // built without New
	if _, err := g.SpawnsStore().QuerySpawns(context.Background(), SpawnQuery{}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
	if g.Configured(StoreAccounts) || g.Configured("bogus") {
		t.Fatal("zero fixture configured")
	}
}

func TestCloseOnceAndOrder(t *testing.T) {
	var log []string
	acc := &fakeAccounts{log: &log}
	f := New("sql", acc, nil, nil)
	if !f.Configured(StoreAccounts) {
		t.Fatal("accounts not configured")
	}
	f.OnClose(closerFunc(func() error { log = append(log, "extra"); return nil }))
	f.OnClose(acc) // duplicate: ignored
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log, ","); got != "close accounts,extra" {
		t.Fatalf("close log %q", got)
	}
}

func TestOnCloseUncomparableClosers(t *testing.T) {
	n := 0
	f := New("sql", nil, nil, nil)
	f.OnClose(closerFunc(func() error { n++; return nil }))
	f.OnClose(closerFunc(func() error { n++; return nil })) // must not panic
	f.OnClose(nil)
	if err := f.Close(); err != nil || n != 2 {
		t.Fatalf("closed %d, err %v", n, err)
	}
}

type closerFunc func() error

func (c closerFunc) Close() error { return c() }

func TestDeleteAccountOrderAndRetry(t *testing.T) {
	withPoll(t, time.Millisecond)
	var log []string
	acc := &fakeAccounts{log: &log, deleteErr: []error{ErrOnline}}
	st := &fakeState{log: &log, purgeErr: []error{ErrOnline, ErrHasCharacters}}
	f := New("mixed", acc, st, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.DeleteAccount(ctx, 7, "SPIKE"); err != nil {
		t.Fatal(err)
	}
	want := "gm SPIKE 0,purge,purge,purge,delete,delete"
	if got := strings.Join(log, ","); got != want {
		t.Fatalf("order %q want %q", got, want)
	}
}

func TestDeleteAccountStopsOnHardError(t *testing.T) {
	withPoll(t, time.Millisecond)
	var log []string
	acc := &fakeAccounts{log: &log, deleteErr: []error{ErrMismatch}}
	st := &fakeState{log: &log}
	f := New("sql", acc, st, nil)
	err := f.DeleteAccount(context.Background(), 7, "X")
	if !errors.Is(err, ErrMismatch) {
		t.Fatalf("got %v", err)
	}
	if got := strings.Join(log, ","); got != "gm X 0,purge,delete" {
		t.Fatalf("order %q", got)
	}

	log = nil
	acc.gmErr = ErrNotFound
	if err := f.DeleteAccount(context.Background(), 7, "X"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if got := strings.Join(log, ","); got != "gm X 0" {
		t.Fatalf("revoke failure must stop: %q", got)
	}
}

func TestDeleteAccountDeadline(t *testing.T) {
	withPoll(t, time.Millisecond)
	var log []string
	st := &fakeState{log: &log}
	for i := 0; i < 1000; i++ {
		st.purgeErr = append(st.purgeErr, ErrHasCharacters)
	}
	f := New("sql", &fakeAccounts{log: &log}, st, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := f.DeleteAccount(ctx, 1, "X")
	if !errors.Is(err, ErrHasCharacters) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestDeleteAccountNotConfigured(t *testing.T) {
	f := New("sql", nil, nil, nil)
	if err := f.DeleteAccount(context.Background(), 1, "X"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
}

func TestFacetHasAndGUIDLow(t *testing.T) {
	f := FacetMoney | FacetQuests
	if !f.Has(FacetMoney) || !f.Has(FacetMoney|FacetQuests) || f.Has(FacetMoney|FacetMail) {
		t.Fatal("Has")
	}
	if !FacetAll.Has(FacetGuild) || !FacetAll.Has(FacetOnline) {
		t.Fatal("FacetAll")
	}
	if GUID(0x0000_0001_0000_002A).Low() != 42 {
		t.Fatal("Low")
	}
	if Creature.String() != "creature" || GameObject.String() != "gameobject" {
		t.Fatal("SpawnKind.String")
	}
	if (SpawnQuery{}).HasBox() || !(SpawnQuery{MaxY: 1}).HasBox() {
		t.Fatal("HasBox")
	}
}
