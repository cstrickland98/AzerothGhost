package control_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control/stub"
)

const token = "s3cret-token"

func startStub(t *testing.T) *stub.Server {
	t.Helper()
	s, err := stub.Start(token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newClient(t *testing.T, cfg control.Config) *control.Client {
	t.Helper()
	c := control.New(cfg)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestHelloAndAccounts(t *testing.T) {
	s := startStub(t)
	c := newClient(t, s.Config())
	ctx := ctx(t)

	id, err := c.CreateAccount(ctx, "own1", "pw")
	if err != nil || id == 0 {
		t.Fatalf("create: %d %v", id, err)
	}
	if c.Server() != "stub" {
		t.Fatalf("server name %q", c.Server())
	}
	if _, err := c.CreateAccount(ctx, "OWN1", "pw"); !errors.Is(err, fixture.ErrExists) {
		t.Fatalf("create twice: %v", err)
	}
	if id2, err := c.EnsureAccount(ctx, "own1", "pw2"); err != nil || id2 != id {
		t.Fatalf("ensure existing: %d %v", id2, err)
	}
	if err := c.SetGMLevel(ctx, "own1", 3); err != nil {
		t.Fatalf("gm: %v", err)
	}
	if err := c.SetGMLevel(ctx, "nobody", 3); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("gm unknown: %v", err)
	}
	if err := c.DeleteAccount(ctx, id, "other"); !errors.Is(err, fixture.ErrMismatch) {
		t.Fatalf("delete mismatch: %v", err)
	}
	if err := c.DeleteAccount(ctx, id, "own1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := c.DeleteAccount(ctx, id, "own1"); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("delete again: %v", err)
	}
	if ops := s.Ops(); len(ops) == 0 || ops[0] != control.OpHello {
		t.Fatalf("first op must be hello: %v", ops)
	}
}

func TestStateReadsAreDurable(t *testing.T) {
	s := startStub(t)
	c := newClient(t, s.Config())
	ctx := ctx(t)
	acct, _ := c.CreateAccount(ctx, "st", "pw")
	const guid fixture.GUID = 0x1_0000_0042 // high bits survive the wire
	s.AddCharacter(acct, guid)
	if err := s.Login(guid); err != nil {
		t.Fatal(err)
	}
	if err := s.Live(guid, func(ch *fixture.Character) {
		ch.Money = 500
		ch.Inventory = append(ch.Inventory, fixture.Item{GUID: 9, Entry: 25, Count: 2})
		ch.Quests = map[uint32]fixture.Quest{77: {Status: 3, InLog: true}}
		ch.Cooldowns = map[uint32]time.Time{133: time.Unix(2_000_000_000, 0)}
		ch.Spells = map[uint32]bool{133: true}
	}); err != nil {
		t.Fatal(err)
	}
	all := fixture.FacetAll
	ch, err := c.LoadCharacter(ctx, guid, all)
	if err != nil {
		t.Fatal(err)
	}
	if ch.GUID != guid || ch.Account != acct || !ch.Online {
		t.Fatalf("base: %+v", ch)
	}
	if ch.Money != 0 || len(ch.Inventory) != 0 || len(ch.Quests) != 0 {
		t.Fatalf("unsaved live changes must not be visible: %+v", ch)
	}
	if ch.Quests == nil || ch.Spells == nil || ch.Cooldowns == nil || ch.Achievements == nil {
		t.Fatal("requested map facets must be non-nil")
	}
	if err := s.Save(guid); err != nil {
		t.Fatal(err)
	}
	ch, err = c.LoadCharacter(ctx, guid, all)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Money != 500 || len(ch.Inventory) != 1 || ch.Inventory[0].Count != 2 ||
		ch.Quests[77] != (fixture.Quest{Status: 3, InLog: true}) ||
		!ch.Cooldowns[133].Equal(time.Unix(2_000_000_000, 0)) || !ch.Spells[133] {
		t.Fatalf("after save: %+v", ch)
	}
	// Only requested facets are filled.
	ch, err = c.LoadCharacter(ctx, guid, fixture.FacetMoney)
	if err != nil || ch.Money != 500 || ch.Inventory != nil || ch.Quests != nil || ch.Online {
		t.Fatalf("money only: %+v %v", ch, err)
	}
	if _, err := c.LoadCharacter(ctx, 0xDEAD, fixture.FacetMoney); !errors.Is(err, fixture.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}

	// Offline-only and account-scoped ops.
	if err := c.ShiftLogoutTime(ctx, guid, -time.Hour); !errors.Is(err, fixture.ErrOnline) {
		t.Fatalf("shift online: %v", err)
	}
	if err := c.PurgeAccount(ctx, acct); !errors.Is(err, fixture.ErrOnline) {
		t.Fatalf("purge online: %v", err)
	}
	if err := c.DeleteAccount(ctx, acct, "st"); !errors.Is(err, fixture.ErrOnline) {
		t.Fatalf("delete online account: %v", err)
	}
	if err := s.Logout(guid); err != nil {
		t.Fatal(err)
	}
	before := s.LogoutTime(guid)
	if err := c.ShiftLogoutTime(ctx, guid, -time.Hour); err != nil {
		t.Fatalf("shift: %v", err)
	}
	if got := s.LogoutTime(guid); got != before-3600 {
		t.Fatalf("logout time %d want %d", got, before-3600)
	}
	if err := c.PurgeAccount(ctx, acct); !errors.Is(err, fixture.ErrHasCharacters) {
		t.Fatalf("purge with characters: %v", err)
	}
	if err := c.ClearGuildState(ctx, guid); err != nil {
		t.Fatalf("clear guild: %v", err)
	}
	s.DeleteCharacter(guid)
	if err := c.PurgeAccount(ctx, acct); err != nil {
		t.Fatalf("purge: %v", err)
	}
}

func TestSpawns(t *testing.T) {
	s := startStub(t)
	c := newClient(t, s.Config())
	ctx := ctx(t)
	a := s.AddSpawn(fixture.Creature, fixture.Spawn{Entry: 7, Map: 1, X: 10, Y: 10, SpawnMask: 1, PhaseMask: 1})
	b := s.AddSpawn(fixture.Creature, fixture.Spawn{Entry: 7, Map: 1, X: 500, Y: 10, SpawnMask: 2, PhaseMask: 1})
	s.AddSpawn(fixture.GameObject, fixture.Spawn{Entry: 7, Map: 1, X: 10, Y: 10})
	got, err := c.QuerySpawns(ctx, fixture.SpawnQuery{Kind: fixture.Creature, Map: 1, Entry: 7})
	if err != nil || len(got) != 2 || got[0].ID != a || got[1].ID != b {
		t.Fatalf("all: %+v %v", got, err)
	}
	got, _ = c.QuerySpawns(ctx, fixture.SpawnQuery{Kind: fixture.Creature, Map: 1, MinX: 0, MaxX: 20, MinY: 0, MaxY: 20})
	if len(got) != 1 || got[0].ID != a || got[0].X != 10 {
		t.Fatalf("box: %+v", got)
	}
	got, _ = c.QuerySpawns(ctx, fixture.SpawnQuery{Kind: fixture.Creature, Map: 1, SpawnMask: 2})
	if len(got) != 1 || got[0].ID != b {
		t.Fatalf("mask: %+v", got)
	}
	if err := c.DeleteSpawn(ctx, fixture.Creature, a); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteSpawn(ctx, fixture.Creature, a); err != nil {
		t.Fatalf("delete is repeatable: %v", err)
	}
	got, _ = c.QuerySpawns(ctx, fixture.SpawnQuery{Kind: fixture.Creature, Map: 1, Entry: 7})
	if len(got) != 1 || got[0].ID != b {
		t.Fatalf("after delete: %+v", got)
	}
	if _, err := c.QuerySpawns(ctx, fixture.SpawnQuery{Kind: 9}); !errors.Is(err, fixture.ErrUnsupported) {
		t.Fatalf("bad kind: %v", err)
	}
}

func TestBadTokenIsRefused(t *testing.T) {
	s := startStub(t)
	c := newClient(t, control.Config{Addr: s.Addr(), Token: "wrong-token-value"})
	_, err := c.LoadCharacter(ctx(t), 1, 0)
	if !errors.Is(err, fixture.ErrUnavailable) || !strings.Contains(err.Error(), control.CodeUnauthorized) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "wrong-token-value") || strings.Contains(err.Error(), token) {
		t.Fatal("errors must not contain the token")
	}
}

// rawServer answers hello with reply (nil: never answers) and then echoes
// nothing. It returns the address.
func rawServer(t *testing.T, reply func(hello control.Request) *control.Response) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				sc := bufio.NewScanner(conn)
				if !sc.Scan() {
					return
				}
				var h control.Request
				_ = json.Unmarshal(sc.Bytes(), &h)
				if r := reply(h); r != nil {
					b, _ := json.Marshal(r)
					_, _ = conn.Write(append(b, '\n'))
				}
				for sc.Scan() { // swallow requests, never answer
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func TestVersionMismatchIsRefused(t *testing.T) {
	var got control.Request
	var mu sync.Mutex
	addr := rawServer(t, func(h control.Request) *control.Response {
		mu.Lock()
		got = h
		mu.Unlock()
		return &control.Response{Error: &control.Error{Code: control.CodeUnsupportedVersion, Msg: "want 2", Versions: []int{2}}}
	})
	c := newClient(t, control.Config{Addr: addr, Token: token})
	if _, err := c.LoadCharacter(ctx(t), 1, 0); !errors.Is(err, fixture.ErrUnavailable) || !strings.Contains(err.Error(), control.CodeUnsupportedVersion) {
		t.Fatalf("server refusal: %v", err)
	}
	mu.Lock()
	if got.Op != control.OpHello || got.Version != control.Version || got.Token != token || got.ID != 0 {
		t.Fatalf("hello: %+v", got)
	}
	mu.Unlock()

	// A server that accepts but answers with another version is refused by the client.
	res, _ := json.Marshal(control.HelloResult{Version: control.Version + 1})
	addr = rawServer(t, func(control.Request) *control.Response { return &control.Response{OK: true, Result: res} })
	c = newClient(t, control.Config{Addr: addr, Token: token})
	if _, err := c.LoadCharacter(ctx(t), 1, 0); !errors.Is(err, fixture.ErrUnavailable) || !strings.Contains(err.Error(), "version") {
		t.Fatalf("client refusal: %v", err)
	}
}

func TestDeadlineAndNoReply(t *testing.T) {
	res, _ := json.Marshal(control.HelloResult{Version: control.Version})
	addr := rawServer(t, func(control.Request) *control.Response { return &control.Response{OK: true, Result: res} })
	c := newClient(t, control.Config{Addr: addr, Token: token})
	cctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := c.LoadCharacter(cctx, 1, 0)
	if !errors.Is(err, fixture.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	// Hello that never comes back: bounded by DialTimeout.
	addr = rawServer(t, func(control.Request) *control.Response { return nil })
	c = newClient(t, control.Config{Addr: addr, Token: token, DialTimeout: 100 * time.Millisecond})
	if _, err := c.LoadCharacter(context.Background(), 1, 0); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("hello timeout: %v", err)
	}
}

func TestReconnectAndConcurrency(t *testing.T) {
	s := startStub(t)
	c := newClient(t, s.Config())
	ctx := ctx(t)
	acct, err := c.CreateAccount(ctx, "rc", "pw")
	if err != nil {
		t.Fatal(err)
	}
	s.AddCharacter(acct, 5)
	s.DropConnections()
	// The broken connection fails at most the request in flight; the next redials.
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err = c.LoadCharacter(ctx, 5, fixture.FacetMoney)
		if err == nil || time.Now().After(deadline) {
			break
		}
		if !errors.Is(err, fixture.ErrUnavailable) {
			t.Fatalf("broken connection: %v", err)
		}
	}
	if err != nil {
		t.Fatalf("no reconnect: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.LoadCharacter(ctx, 5, fixture.FacetAll); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestNotConfiguredAndClosed(t *testing.T) {
	c := control.New(control.Config{})
	if _, err := c.LoadCharacter(context.Background(), 1, 0); !errors.Is(err, fixture.ErrNotConfigured) {
		t.Fatalf("no addr: %v", err)
	}
	s := startStub(t)
	c = control.New(s.Config())
	_ = c.Close()
	if _, err := c.LoadCharacter(context.Background(), 1, 0); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("closed: %v", err)
	}
	fx := control.Open(s.Config())
	if fx.Kind != control.Kind || !fx.Configured(fixture.StoreAccounts) || !fx.Configured(fixture.StoreState) || !fx.Configured(fixture.StoreSpawns) {
		t.Fatalf("Open: %+v", fx)
	}
	_ = fx.Close()
}

func TestErrorCodes(t *testing.T) {
	for code, want := range map[string]error{
		control.CodeNotConfigured:      fixture.ErrNotConfigured,
		control.CodeUnsupported:        fixture.ErrUnsupported,
		control.CodeNotFound:           fixture.ErrNotFound,
		control.CodeExists:             fixture.ErrExists,
		control.CodeMismatch:           fixture.ErrMismatch,
		control.CodeOnline:             fixture.ErrOnline,
		control.CodeHasCharacters:      fixture.ErrHasCharacters,
		control.CodeUnavailable:        fixture.ErrUnavailable,
		control.CodeBadRequest:         fixture.ErrUnavailable,
		control.CodeUnauthorized:       fixture.ErrUnavailable,
		control.CodeUnsupportedVersion: fixture.ErrUnavailable,
		"something_new":                fixture.ErrUnavailable,
	} {
		err := control.ErrorFor(&control.Error{Code: code, Msg: "m"})
		if !errors.Is(err, want) {
			t.Errorf("%s: %v", code, err)
		}
		if want != fixture.ErrUnavailable && control.CodeFor(err) != code {
			t.Errorf("CodeFor(%v) = %s, want %s", err, control.CodeFor(err), code)
		}
	}
	if err := control.ErrorFor(nil); !errors.Is(err, fixture.ErrUnavailable) {
		t.Fatalf("nil: %v", err)
	}
	if control.CodeFor(errors.New("driver")) != control.CodeUnavailable {
		t.Fatal("plain errors are unavailable")
	}
}

func TestWireShapes(t *testing.T) {
	b, _ := json.Marshal(control.Request{ID: 7, Op: control.OpLoadCharacter, GUID: 0x1_0000_00FF, Facets: []string{"money", "inventory"}})
	if string(b) != `{"id":7,"op":"load_character","guid":"0x1000000ff","facets":["money","inventory"]}` {
		t.Fatalf("request: %s", b)
	}
	var g control.HexGUID
	for _, in := range []string{`"0x1000000FF"`, `"4294967551"`} {
		if err := json.Unmarshal([]byte(in), &g); err != nil || g != 0x1_0000_00FF {
			t.Fatalf("%s: %x %v", in, uint64(g), err)
		}
	}
	if err := json.Unmarshal([]byte(`4294967551`), &g); err == nil {
		t.Fatal("a JSON number is not a guid")
	}
	f, err := control.ParseFacets(control.FacetNames(fixture.FacetAll))
	if err != nil || f != fixture.FacetAll {
		t.Fatalf("facets: %v %v", f, err)
	}
	if _, err := control.ParseFacets([]string{"pets"}); err == nil {
		t.Fatal("unknown facet")
	}
	ch := control.EncodeCharacter(&fixture.Character{GUID: 1, Money: 5, Quests: map[uint32]fixture.Quest{9: {Rewarded: true}}}, fixture.FacetQuests)
	b, _ = json.Marshal(ch)
	if string(b) != `{"guid":"0x1","account":0,"quests":{"9":{"rewarded":true}}}` {
		t.Fatalf("character: %s", b)
	}
}
