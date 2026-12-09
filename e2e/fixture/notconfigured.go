package fixture

import (
	"context"
	"fmt"
	"time"
)

// notConfigured implements every store; each operation returns
// ErrNotConfigured naming the store.
type notConfigured struct{ store string }

// NotConfigured returns a stub for the named store (StoreAccounts, StoreState
// or StoreSpawns). It implements Accounts, State and Spawns; every operation
// returns an error wrapping ErrNotConfigured.
func NotConfigured(store string) interface {
	Accounts
	State
	Spawns
} {
	return notConfigured{store: store}
}

func (n notConfigured) err() error { return NotConfiguredError(n.store) }

// NotConfiguredError returns an error wrapping ErrNotConfigured for store.
func NotConfiguredError(store string) error {
	return fmt.Errorf("%w: %s", ErrNotConfigured, store)
}

func (n notConfigured) EnsureAccount(context.Context, string, string) (AccountID, error) {
	return 0, n.err()
}

func (n notConfigured) CreateAccount(context.Context, string, string) (AccountID, error) {
	return 0, n.err()
}

func (n notConfigured) SetGMLevel(context.Context, string, uint8) error { return n.err() }

func (n notConfigured) DeleteAccount(context.Context, AccountID, string) error { return n.err() }

func (n notConfigured) LoadCharacter(context.Context, GUID, Facet) (*Character, error) {
	return nil, n.err()
}

func (n notConfigured) ShiftLogoutTime(context.Context, GUID, time.Duration) error { return n.err() }

func (n notConfigured) ClearGuildState(context.Context, GUID) error { return n.err() }

func (n notConfigured) PurgeAccount(context.Context, AccountID) error { return n.err() }

func (n notConfigured) QuerySpawns(context.Context, SpawnQuery) ([]Spawn, error) {
	return nil, n.err()
}

func (n notConfigured) DeleteSpawn(context.Context, SpawnKind, uint32) error { return n.err() }
