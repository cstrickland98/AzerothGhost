// Package control is the test-control backend of package fixture: a client
// for a server's dedicated test-control port, which speaks newline-delimited
// JSON over TCP (see PROTOCOL.md next to this file). It serves all three
// stores (Accounts, State, Spawns), so a server without the AzerothCore
// databases can still run tests that read durable state or clean up spawns.
//
// The wire types in this file are shared with servers written in Go, such as
// the in-memory stub in package control/stub.
package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// Version is the protocol version this package speaks. A server refuses any
// other version at hello.
const Version = 1

// Kind is the fixture Kind of a Fixture whose stores are all control stores.
const Kind = "control"

// Operation names (the "op" field).
const (
	OpHello           = "hello"
	OpEnsureAccount   = "ensure_account"
	OpCreateAccount   = "create_account"
	OpSetGMLevel      = "set_gm_level"
	OpDeleteAccount   = "delete_account"
	OpLoadCharacter   = "load_character"
	OpShiftLogoutTime = "shift_logout_time"
	OpClearGuildState = "clear_guild_state"
	OpPurgeAccount    = "purge_account"
	OpQuerySpawns     = "query_spawns"
	OpDeleteSpawn     = "delete_spawn"
)

// Error codes. The first eight map one to one to the fixture sentinels; the
// protocol codes map to fixture.ErrUnavailable on the client.
const (
	CodeNotConfigured = "not_configured"
	CodeUnsupported   = "unsupported"
	CodeNotFound      = "not_found"
	CodeExists        = "exists"
	CodeMismatch      = "mismatch"
	CodeOnline        = "online"
	CodeHasCharacters = "has_characters"
	CodeUnavailable   = "unavailable"

	CodeBadRequest         = "bad_request"
	CodeUnauthorized       = "unauthorized"
	CodeUnsupportedVersion = "unsupported_version"
)

// codeSentinels pairs each sentinel code with its fixture error.
var codeSentinels = []struct {
	code string
	err  error
}{
	{CodeNotConfigured, fixture.ErrNotConfigured},
	{CodeUnsupported, fixture.ErrUnsupported},
	{CodeNotFound, fixture.ErrNotFound},
	{CodeExists, fixture.ErrExists},
	{CodeMismatch, fixture.ErrMismatch},
	{CodeOnline, fixture.ErrOnline},
	{CodeHasCharacters, fixture.ErrHasCharacters},
	{CodeUnavailable, fixture.ErrUnavailable},
}

// ErrorFor returns the client-side error for a wire error: the matching
// fixture sentinel wrapped with the server's message. Protocol codes and
// unknown codes wrap fixture.ErrUnavailable; never nil.
func ErrorFor(e *Error) error {
	if e == nil {
		return fmt.Errorf("%w: control: empty error", fixture.ErrUnavailable)
	}
	for _, cs := range codeSentinels {
		if cs.code == e.Code {
			if e.Msg == "" {
				return fmt.Errorf("%w (control)", cs.err)
			}
			return fmt.Errorf("%w: control: %s", cs.err, e.Msg)
		}
	}
	return fmt.Errorf("%w: control: %s: %s", fixture.ErrUnavailable, e.Code, e.Msg)
}

// CodeFor returns the wire code for err: the code of the first fixture
// sentinel err wraps (in the order of the table above), else
// CodeUnavailable. For servers.
func CodeFor(err error) string {
	for _, cs := range codeSentinels {
		if errors.Is(err, cs.err) {
			return cs.code
		}
	}
	return CodeUnavailable
}

// HexGUID is a 64-bit ObjectGuid. On the wire it is a JSON string, "0x"
// followed by hexadecimal digits, because JSON numbers lose precision above
// 2^53. Decoding also accepts a decimal string.
type HexGUID uint64

// MarshalJSON implements json.Marshaler.
func (g HexGUID) MarshalJSON() ([]byte, error) {
	return []byte(`"0x` + strconv.FormatUint(uint64(g), 16) + `"`), nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (g *HexGUID) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("guid: want a string: %w", err)
	}
	var v uint64
	var err error
	if h, ok := strings.CutPrefix(strings.ToLower(s), "0x"); ok {
		v, err = strconv.ParseUint(h, 16, 64)
	} else {
		v, err = strconv.ParseUint(s, 10, 64)
	}
	if err != nil {
		return fmt.Errorf("guid %q: %w", s, err)
	}
	*g = HexGUID(v)
	return nil
}

// Request is one client line. Only the fields of its op are set; a numeric
// field that is absent means 0.
type Request struct {
	ID uint64 `json:"id,omitempty"`
	Op string `json:"op"`

	// hello
	Version int    `json:"version,omitempty"`
	Token   string `json:"token,omitempty"`

	// accounts
	Name      string `json:"name,omitempty"`
	Password  string `json:"password,omitempty"`
	Level     uint8  `json:"level,omitempty"`
	AccountID uint32 `json:"account_id,omitempty"`

	// state
	GUID    HexGUID  `json:"guid,omitempty"`
	Facets  []string `json:"facets,omitempty"`
	Seconds int64    `json:"seconds,omitempty"`

	// spawns
	Kind      string  `json:"kind,omitempty"`
	SpawnID   uint32  `json:"spawn_id,omitempty"`
	Map       uint32  `json:"map,omitempty"`
	Entry     uint32  `json:"entry,omitempty"`
	MinX      float32 `json:"min_x,omitempty"`
	MaxX      float32 `json:"max_x,omitempty"`
	MinY      float32 `json:"min_y,omitempty"`
	MaxY      float32 `json:"max_y,omitempty"`
	SpawnMask uint8   `json:"spawn_mask,omitempty"`
	PhaseMask uint32  `json:"phase_mask,omitempty"`
}

// Response is one server line: ok with a result, or an error.
type Response struct {
	ID     uint64          `json:"id,omitempty"`
	OK     bool            `json:"ok,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Error is a wire error.
type Error struct {
	Code     string `json:"code"`
	Msg      string `json:"msg,omitempty"`
	Versions []int  `json:"versions,omitempty"` // with unsupported_version: what the server speaks
}

// HelloResult is the result of hello.
type HelloResult struct {
	Version int    `json:"version"`
	Server  string `json:"server,omitempty"`
}

// AccountResult is the result of ensure_account and create_account.
type AccountResult struct {
	AccountID uint32 `json:"account_id"`
}

// SpawnsResult is the result of query_spawns.
type SpawnsResult struct {
	Spawns []Spawn `json:"spawns"`
}

// Spawn is one spawn record on the wire.
type Spawn struct {
	ID        uint32  `json:"id"`
	Entry     uint32  `json:"entry"`
	Map       uint32  `json:"map"`
	X         float32 `json:"x"`
	Y         float32 `json:"y"`
	Z         float32 `json:"z"`
	SpawnMask uint8   `json:"spawn_mask"`
	PhaseMask uint32  `json:"phase_mask"`
}

// Item is one item on the wire.
type Item struct {
	GUID      uint32 `json:"guid"`
	Entry     uint32 `json:"entry"`
	Count     uint32 `json:"count"`
	Container uint32 `json:"container,omitempty"`
	Slot      uint8  `json:"slot,omitempty"`
}

// Quest is one quest on the wire.
type Quest struct {
	Status   uint8 `json:"status,omitempty"`
	InLog    bool  `json:"in_log,omitempty"`
	Rewarded bool  `json:"rewarded,omitempty"`
}

// InstanceBind is one instance bind on the wire.
type InstanceBind struct {
	Map        uint32 `json:"map"`
	InstanceID uint32 `json:"instance_id"`
	Difficulty uint8  `json:"difficulty"`
}

// Character is the result of load_character. Facets that were not requested
// are omitted; a requested facet may be omitted when it is empty (false, 0,
// no entries).
type Character struct {
	GUID          HexGUID          `json:"guid"`
	Account       uint32           `json:"account"`
	Online        bool             `json:"online,omitempty"`
	Money         uint32           `json:"money,omitempty"`
	Inventory     []Item           `json:"inventory,omitempty"`
	Mail          []Item           `json:"mail,omitempty"`
	Quests        map[uint32]Quest `json:"quests,omitempty"`
	Spells        []uint32         `json:"spells,omitempty"`
	Cooldowns     map[uint32]int64 `json:"cooldowns,omitempty"` // spell -> end, Unix seconds
	Achievements  []uint32         `json:"achievements,omitempty"`
	Auras         []uint32         `json:"auras,omitempty"`
	InstanceBinds []InstanceBind   `json:"instance_binds,omitempty"`
	GuildID       uint32           `json:"guild_id,omitempty"`
}

// facetNames lists the wire names of the facets, in bit order.
var facetNames = []struct {
	f    fixture.Facet
	name string
}{
	{fixture.FacetOnline, "online"},
	{fixture.FacetMoney, "money"},
	{fixture.FacetInventory, "inventory"},
	{fixture.FacetMail, "mail"},
	{fixture.FacetQuests, "quests"},
	{fixture.FacetSpells, "spells"},
	{fixture.FacetCooldowns, "cooldowns"},
	{fixture.FacetAchievements, "achievements"},
	{fixture.FacetAuras, "auras"},
	{fixture.FacetInstanceBinds, "instance_binds"},
	{fixture.FacetGuild, "guild"},
}

// FacetNames returns the wire names of the facets in f.
func FacetNames(f fixture.Facet) []string {
	var out []string
	for _, fn := range facetNames {
		if f.Has(fn.f) {
			out = append(out, fn.name)
		}
	}
	return out
}

// ParseFacets returns the facets named in names; an unknown name is an error.
func ParseFacets(names []string) (fixture.Facet, error) {
	var f fixture.Facet
next:
	for _, n := range names {
		for _, fn := range facetNames {
			if fn.name == n {
				f |= fn.f
				continue next
			}
		}
		return 0, fmt.Errorf("unknown facet %q", n)
	}
	return f, nil
}

// SpawnKindName returns the wire name of k.
func SpawnKindName(k fixture.SpawnKind) (string, error) {
	switch k {
	case fixture.Creature:
		return "creature", nil
	case fixture.GameObject:
		return "gameobject", nil
	}
	return "", fmt.Errorf("%w: spawn kind %d", fixture.ErrUnsupported, uint8(k))
}

// ParseSpawnKind returns the kind named n.
func ParseSpawnKind(n string) (fixture.SpawnKind, error) {
	switch n {
	case "creature":
		return fixture.Creature, nil
	case "gameobject":
		return fixture.GameObject, nil
	}
	return 0, fmt.Errorf("%w: spawn kind %q", fixture.ErrUnsupported, n)
}

// EncodeCharacter returns the wire form of the facets f of ch.
func EncodeCharacter(ch *fixture.Character, f fixture.Facet) Character {
	out := Character{GUID: HexGUID(ch.GUID), Account: uint32(ch.Account)}
	if f.Has(fixture.FacetOnline) {
		out.Online = ch.Online
	}
	if f.Has(fixture.FacetMoney) {
		out.Money = ch.Money
	}
	if f.Has(fixture.FacetInventory) {
		out.Inventory = encodeItems(ch.Inventory)
	}
	if f.Has(fixture.FacetMail) {
		out.Mail = encodeItems(ch.Mail)
	}
	if f.Has(fixture.FacetQuests) && len(ch.Quests) > 0 {
		out.Quests = map[uint32]Quest{}
		for id, q := range ch.Quests {
			out.Quests[id] = Quest{Status: q.Status, InLog: q.InLog, Rewarded: q.Rewarded}
		}
	}
	if f.Has(fixture.FacetSpells) {
		out.Spells = setList(ch.Spells)
	}
	if f.Has(fixture.FacetCooldowns) && len(ch.Cooldowns) > 0 {
		out.Cooldowns = map[uint32]int64{}
		for id, end := range ch.Cooldowns {
			out.Cooldowns[id] = end.Unix()
		}
	}
	if f.Has(fixture.FacetAchievements) {
		out.Achievements = setList(ch.Achievements)
	}
	if f.Has(fixture.FacetAuras) {
		out.Auras = append([]uint32(nil), ch.Auras...)
	}
	if f.Has(fixture.FacetInstanceBinds) {
		for _, b := range ch.InstanceBinds {
			out.InstanceBinds = append(out.InstanceBinds, InstanceBind{Map: b.Map, InstanceID: b.InstanceID, Difficulty: b.Difficulty})
		}
	}
	if f.Has(fixture.FacetGuild) {
		out.GuildID = ch.GuildID
	}
	return out
}

// DecodeCharacter returns the fixture form of c for the requested facets f.
// Requested map facets are non-nil even when empty; facets that were not
// requested stay zero, whatever the server sent.
func DecodeCharacter(c Character, f fixture.Facet) *fixture.Character {
	ch := &fixture.Character{GUID: fixture.GUID(c.GUID), Account: fixture.AccountID(c.Account)}
	if f.Has(fixture.FacetOnline) {
		ch.Online = c.Online
	}
	if f.Has(fixture.FacetMoney) {
		ch.Money = c.Money
	}
	if f.Has(fixture.FacetInventory) {
		ch.Inventory = decodeItems(c.Inventory)
	}
	if f.Has(fixture.FacetMail) {
		ch.Mail = decodeItems(c.Mail)
	}
	if f.Has(fixture.FacetQuests) {
		ch.Quests = map[uint32]fixture.Quest{}
		for id, q := range c.Quests {
			ch.Quests[id] = fixture.Quest{Status: q.Status, InLog: q.InLog, Rewarded: q.Rewarded}
		}
	}
	if f.Has(fixture.FacetSpells) {
		ch.Spells = listSet(c.Spells)
	}
	if f.Has(fixture.FacetCooldowns) {
		ch.Cooldowns = map[uint32]time.Time{}
		for id, end := range c.Cooldowns {
			ch.Cooldowns[id] = time.Unix(end, 0)
		}
	}
	if f.Has(fixture.FacetAchievements) {
		ch.Achievements = listSet(c.Achievements)
	}
	if f.Has(fixture.FacetAuras) {
		ch.Auras = append([]uint32(nil), c.Auras...)
	}
	if f.Has(fixture.FacetInstanceBinds) {
		for _, b := range c.InstanceBinds {
			ch.InstanceBinds = append(ch.InstanceBinds, fixture.InstanceBind{Map: b.Map, InstanceID: b.InstanceID, Difficulty: b.Difficulty})
		}
	}
	if f.Has(fixture.FacetGuild) {
		ch.GuildID = c.GuildID
	}
	return ch
}

func encodeItems(in []fixture.Item) []Item {
	var out []Item
	for _, it := range in {
		out = append(out, Item{GUID: it.GUID, Entry: it.Entry, Count: it.Count, Container: it.Container, Slot: it.Slot})
	}
	return out
}

func decodeItems(in []Item) []fixture.Item {
	var out []fixture.Item
	for _, it := range in {
		out = append(out, fixture.Item{GUID: it.GUID, Entry: it.Entry, Count: it.Count, Container: it.Container, Slot: it.Slot})
	}
	return out
}

func setList(set map[uint32]bool) []uint32 {
	var out []uint32
	for id, ok := range set {
		if ok {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func listSet(list []uint32) map[uint32]bool {
	set := make(map[uint32]bool, len(list))
	for _, id := range list {
		set[id] = true
	}
	return set
}

// EncodeSpawn returns the wire form of s.
func EncodeSpawn(s fixture.Spawn) Spawn {
	return Spawn{ID: s.ID, Entry: s.Entry, Map: s.Map, X: s.X, Y: s.Y, Z: s.Z, SpawnMask: s.SpawnMask, PhaseMask: s.PhaseMask}
}

// DecodeSpawn returns the fixture form of s.
func DecodeSpawn(s Spawn) fixture.Spawn {
	return fixture.Spawn{ID: s.ID, Entry: s.Entry, Map: s.Map, X: s.X, Y: s.Y, Z: s.Z, SpawnMask: s.SpawnMask, PhaseMask: s.PhaseMask}
}

// SpawnQuery returns the fixture query of a query_spawns request.
func (r *Request) SpawnQuery() (fixture.SpawnQuery, error) {
	k, err := ParseSpawnKind(r.Kind)
	if err != nil {
		return fixture.SpawnQuery{}, err
	}
	return fixture.SpawnQuery{
		Kind: k, Map: r.Map, Entry: r.Entry,
		MinX: r.MinX, MaxX: r.MaxX, MinY: r.MinY, MaxY: r.MaxY,
		SpawnMask: r.SpawnMask, PhaseMask: r.PhaseMask,
	}, nil
}
