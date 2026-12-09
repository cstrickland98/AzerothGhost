// Package fixture is the store-neutral surface the e2e harness uses for test
// setup and durable-state oracles: accounts, saved character state and
// persistent spawns.
//
// A Fixture groups three stores. Each store is backed independently: the SQL
// backend (package fixture/sqlstore) talks to the AzerothCore databases; other
// backends can serve servers without those databases. A store that is not
// configured is never nil inside a Fixture built by New: it is a stub whose
// operations return ErrNotConfigured.
//
// Error contract (harness reaction in parentheses):
//   - ErrUnavailable wraps transport and driver errors (HarnessFailf).
//   - ErrNotConfigured: the store has no backend (HarnessFailf naming the store).
//   - ErrUnsupported: the backend cannot answer this oracle (Preconditionf).
//   - ErrNotFound, ErrExists, ErrMismatch, ErrOnline, ErrHasCharacters are
//     results that the caller interprets.
package fixture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"
)

// Sentinel errors. Backends wrap them; test with errors.Is.
var (
	ErrNotConfigured = errors.New("fixture: store not configured")
	ErrUnsupported   = errors.New("fixture: operation not supported by this backend")
	ErrNotFound      = errors.New("fixture: not found")
	ErrExists        = errors.New("fixture: already exists")
	ErrMismatch      = errors.New("fixture: id and name do not match")
	ErrOnline        = errors.New("fixture: account or character is online")
	ErrHasCharacters = errors.New("fixture: account still has characters")
	ErrUnavailable   = errors.New("fixture: backend unreachable")
)

// AccountID is an auth account id.
type AccountID uint32

// GUID is the player ObjectGuid as the client sees it. Backends use the low
// 32 bits (player GUIDs have no high part on 3.3.5).
type GUID uint64

// Low returns the low 32 bits, the character's database guid.
func (g GUID) Low() uint32 { return uint32(g) }

// Accounts manages auth accounts.
type Accounts interface {
	// EnsureAccount upper-cases name, creates the account (expansion 2) if it is
	// missing, otherwise resets its password. Returns the id.
	EnsureAccount(ctx context.Context, name, password string) (AccountID, error)
	// CreateAccount creates a new account and never touches an existing one:
	// a name collision returns ErrExists.
	CreateAccount(ctx context.Context, name, password string) (AccountID, error)
	// SetGMLevel sets the GM level on all realms; ErrNotFound for an unknown name.
	SetGMLevel(ctx context.Context, name string, level uint8) error
	// DeleteAccount removes the account and its auth-side data. ErrNotFound or
	// ErrMismatch if id's name is not name; ErrOnline while the account is
	// online. A failure after deletion started leaves the account unable to
	// log in.
	DeleteAccount(ctx context.Context, id AccountID, name string) error
}

// Facet selects parts of a Character for LoadCharacter.
type Facet uint32

// Facets. The base fields (GUID, Account) are always filled.
const (
	FacetOnline Facet = 1 << iota
	FacetMoney
	FacetInventory
	FacetMail
	FacetQuests
	FacetSpells
	FacetCooldowns
	FacetAchievements
	FacetAuras
	FacetInstanceBinds
	FacetGuild

	// FacetAll selects every facet.
	FacetAll = FacetOnline | FacetMoney | FacetInventory | FacetMail | FacetQuests | FacetSpells |
		FacetCooldowns | FacetAchievements | FacetAuras | FacetInstanceBinds | FacetGuild
)

// Has reports whether every facet in x is selected in f.
func (f Facet) Has(x Facet) bool { return f&x == x }

// Item is one stored item.
type Item struct {
	GUID      uint32 // low part of the item ObjectGuid the client sees
	Entry     uint32
	Count     uint32
	Container uint32 // 0 = the player's own slots; else the GUID low of the bag item
	Slot      uint8
}

// Quest is a quest's durable state. Status uses the e2eharness.QuestStatus*
// meanings; it is meaningful only when InLog is true.
type Quest struct {
	Status   uint8
	InLog    bool
	Rewarded bool
}

// InstanceBind is one instance save the character is bound to.
type InstanceBind struct {
	Map        uint32
	InstanceID uint32
	Difficulty uint8
}

// Character is the durable state of one character: what a login starting now
// would load. Only the facets requested from LoadCharacter are filled.
type Character struct {
	GUID          GUID
	Account       AccountID
	Online        bool
	Money         uint32
	Inventory     []Item
	Mail          []Item // items attached to mail this character received
	Quests        map[uint32]Quest
	Spells        map[uint32]bool
	Cooldowns     map[uint32]time.Time // spell -> end, whole seconds
	Achievements  map[uint32]bool
	Auras         []uint32 // spell ids of saved auras
	InstanceBinds []InstanceBind
	GuildID       uint32 // 0 = none
}

// State reads and adjusts saved character state.
type State interface {
	// LoadCharacter returns durable state; it never saves and never reads live
	// in-memory state. ErrNotFound if no such character exists.
	LoadCharacter(ctx context.Context, guid GUID, f Facet) (*Character, error)
	// ShiftLogoutTime adds d to the stored logout time (d < 0 moves it into the
	// past). ErrOnline unless the character is offline.
	ShiftLogoutTime(ctx context.Context, guid GUID, d time.Duration) error
	// ClearGuildState leaves the character in no guild, leading no guild,
	// owning no petition and having signed none. No-op if nothing to clear.
	ClearGuildState(ctx context.Context, guid GUID) error
	// PurgeAccount removes characters-side account data (tutorial flags,
	// account data). ErrOnline while any character of the account is online,
	// ErrHasCharacters while any character remains.
	PurgeAccount(ctx context.Context, id AccountID) error
}

// SpawnKind selects the spawn table.
type SpawnKind uint8

// Spawn kinds.
const (
	Creature SpawnKind = iota
	GameObject
)

func (k SpawnKind) String() string {
	switch k {
	case Creature:
		return "creature"
	case GameObject:
		return "gameobject"
	default:
		return fmt.Sprintf("SpawnKind(%d)", uint8(k))
	}
}

// Spawn is one persistent spawn record.
type Spawn struct {
	ID, Entry, Map uint32
	X, Y, Z        float32
	SpawnMask      uint8
	PhaseMask      uint32
}

// SpawnQuery filters persistent spawns.
type SpawnQuery struct {
	Kind                   SpawnKind
	Map                    uint32
	Entry                  uint32  // 0 = any
	MinX, MaxX, MinY, MaxY float32 // inclusive; all zero = whole map
	SpawnMask              uint8   // 0 = any; else match if (row & mask) != 0
	PhaseMask              uint32  // the same rule
}

// HasBox reports whether the query restricts positions.
func (q SpawnQuery) HasBox() bool {
	return q.MinX != 0 || q.MaxX != 0 || q.MinY != 0 || q.MaxY != 0
}

// Spawns reads and removes persistent spawns: the records a map loads when it
// is created. Ids are the ones `.npc delete <id>` and `.gobject delete <id>`
// accept.
type Spawns interface {
	// QuerySpawns returns matching spawns in ascending ID order.
	QuerySpawns(ctx context.Context, q SpawnQuery) ([]Spawn, error)
	// DeleteSpawn removes the record so the spawn will not come back. Deleting
	// an id that does not exist returns nil.
	DeleteSpawn(ctx context.Context, kind SpawnKind, id uint32) error
}

// Fixture groups the three stores. Use New so that missing stores become
// ErrNotConfigured stubs instead of nil interfaces.
type Fixture struct {
	Accounts Accounts
	State    State
	Spawns   Spawns
	Kind     string // "sql", "control" or "mixed"; for logs and RequireSQL

	closers []io.Closer
}

// Store names used in ErrNotConfigured messages.
const (
	StoreAccounts = "accounts"
	StoreState    = "state"
	StoreSpawns   = "spawns"
)

// New returns a Fixture. Nil stores are replaced by stubs that return
// ErrNotConfigured. Stores that implement io.Closer are closed by Close.
func New(kind string, a Accounts, s State, sp Spawns) *Fixture {
	f := &Fixture{Kind: kind}
	if a == nil {
		a = NotConfigured(StoreAccounts)
	}
	if s == nil {
		s = NotConfigured(StoreState)
	}
	if sp == nil {
		sp = NotConfigured(StoreSpawns)
	}
	f.Accounts, f.State, f.Spawns = a, s, sp
	for _, x := range []any{a, s, sp} {
		if c, ok := x.(io.Closer); ok {
			f.addCloser(c)
		}
	}
	return f
}

// addCloser registers c once. Closers whose dynamic type is not comparable
// (func values, structs holding slices) cannot be deduplicated and are always
// added.
func (f *Fixture) addCloser(c io.Closer) {
	if reflect.TypeOf(c).Comparable() {
		for _, have := range f.closers {
			if reflect.TypeOf(have) == reflect.TypeOf(c) && have == c {
				return
			}
		}
	}
	f.closers = append(f.closers, c)
}

// OnClose registers c to be closed by Close, after the stores.
func (f *Fixture) OnClose(c io.Closer) {
	if f == nil || c == nil {
		return
	}
	f.addCloser(c)
}

// Close closes every store that implements io.Closer and every closer
// registered with OnClose, in registration order. It is safe to call more than
// once; later calls do nothing.
func (f *Fixture) Close() error {
	if f == nil {
		return nil
	}
	cs := f.closers
	f.closers = nil
	var errs []error
	for _, c := range cs {
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Configured reports whether the named store has a backend. A Fixture built
// without New, or a nil Fixture, reports nil fields as not configured.
func (f *Fixture) Configured(store string) bool {
	if f == nil {
		return false
	}
	var x any
	switch store {
	case StoreAccounts:
		x = f.Accounts
	case StoreState:
		x = f.State
	case StoreSpawns:
		x = f.Spawns
	default:
		return false
	}
	if x == nil {
		return false
	}
	_, stub := x.(notConfigured)
	return !stub
}

// AccountsStore returns the Accounts store, or a stub returning
// ErrNotConfigured when f or the field is nil.
func (f *Fixture) AccountsStore() Accounts {
	if f == nil || f.Accounts == nil {
		return NotConfigured(StoreAccounts)
	}
	return f.Accounts
}

// StateStore returns the State store, or a stub returning ErrNotConfigured.
func (f *Fixture) StateStore() State {
	if f == nil || f.State == nil {
		return NotConfigured(StoreState)
	}
	return f.State
}

// SpawnsStore returns the Spawns store, or a stub returning ErrNotConfigured.
func (f *Fixture) SpawnsStore() Spawns {
	if f == nil || f.Spawns == nil {
		return NotConfigured(StoreSpawns)
	}
	return f.Spawns
}

// DeleteAccountPoll is the retry interval of Fixture.DeleteAccount while
// PurgeAccount or Accounts.DeleteAccount report ErrOnline or ErrHasCharacters.
var DeleteAccountPoll = 100 * time.Millisecond

// DeleteAccount removes an account across both stores, in this order:
//
//  1. Accounts.SetGMLevel(name, 0): revoke first;
//  2. State.PurgeAccount(id), retried while it returns ErrOnline or
//     ErrHasCharacters (the caller deletes characters through the protocol);
//  3. Accounts.DeleteAccount(id, name), retried while it returns ErrOnline.
//
// Retries stop at ctx's deadline; the last error is returned, wrapped with
// ctx.Err(). Steps 1 and 2 trust id and name; the ownership check is step 3.
func (f *Fixture) DeleteAccount(ctx context.Context, id AccountID, name string) error {
	acc, st := f.AccountsStore(), f.StateStore()
	if err := acc.SetGMLevel(ctx, name, 0); err != nil {
		return fmt.Errorf("revoke gm: %w", err)
	}
	if err := retry(ctx, func() error { return st.PurgeAccount(ctx, id) }, ErrOnline, ErrHasCharacters); err != nil {
		return fmt.Errorf("purge account: %w", err)
	}
	if err := retry(ctx, func() error { return acc.DeleteAccount(ctx, id, name) }, ErrOnline); err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	return nil
}

// retry calls op until it returns nil or an error that is none of transient,
// or ctx ends.
func retry(ctx context.Context, op func() error, transient ...error) error {
	for {
		err := op()
		if err == nil {
			return nil
		}
		again := false
		for _, tr := range transient {
			if errors.Is(err, tr) {
				again = true
				break
			}
		}
		if !again {
			return err
		}
		t := time.NewTimer(DeleteAccountPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("%w (%w)", err, ctx.Err())
		case <-t.C:
		}
	}
}
