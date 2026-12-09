// Package stub is an in-memory test-control server (PROTOCOL.md in package
// control) for unit tests of the control client and of the fixture
// conformance suite. It is not a game server: tests drive the "world side"
// through its methods (characters going online, live changes, saves,
// spawns).
//
// It models the rule a real control port must follow: reads return durable
// state only. A character has a live copy that the world-side methods change
// and a durable copy that load_character reads; Save (or Logout) copies live
// to durable. Fixture writes (shift_logout_time, clear_guild_state,
// purge_account, the account ops, delete_spawn) are durable at once.
package stub

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
	"github.com/azerothcore/AzerothGhost/e2e/fixture/control"
)

type account struct {
	id       fixture.AccountID
	name     string
	password string
	gm       uint8
	online   bool
}

type character struct {
	live, durable *fixture.Character
	logoutTime    int64 // Unix seconds, durable
}

// Server is a running stub. Its methods are safe for concurrent use.
type Server struct {
	ln    net.Listener
	token string

	mu       sync.Mutex
	accounts map[fixture.AccountID]*account
	nextAcct fixture.AccountID
	chars    map[fixture.GUID]*character
	spawns   map[fixture.SpawnKind]map[uint32]fixture.Spawn
	nextSpID uint32
	conns    map[net.Conn]bool
	ops      []string
	readLive bool

	wg sync.WaitGroup
}

// SetReadLive makes load_character answer from live state, which breaks the
// durable-read rule on purpose: tests use it to show that the conformance
// suite catches a backend that reads live state.
func (s *Server) SetReadLive(on bool) {
	s.mu.Lock()
	s.readLive = on
	s.mu.Unlock()
}

// Start listens on 127.0.0.1 (a free port) and serves until Close. Clients
// must say hello with token.
func Start(token string) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{
		ln: ln, token: token,
		accounts: map[fixture.AccountID]*account{},
		chars:    map[fixture.GUID]*character{},
		spawns:   map[fixture.SpawnKind]map[uint32]fixture.Spawn{fixture.Creature: {}, fixture.GameObject: {}},
		nextSpID: 1000,
		conns:    map[net.Conn]bool{},
	}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Addr returns the listen address (host:port).
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Config returns a control.Config for this server.
func (s *Server) Config() control.Config { return control.Config{Addr: s.Addr(), Token: s.token} }

// Close stops the server and closes every connection.
func (s *Server) Close() error {
	err := s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return err
}

// DropConnections closes every client connection (the listener stays up), to
// test reconnects.
func (s *Server) DropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close()
	}
}

// Ops returns the ops received so far, hello included, in order.
func (s *Server) Ops() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

// --- world side ---

// AddCharacter creates a character of account (offline, durable at once).
func (s *Server) AddCharacter(acct fixture.AccountID, guid fixture.GUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := &fixture.Character{GUID: guid, Account: acct}
	s.chars[guid] = &character{live: ch, durable: cloneChar(ch), logoutTime: time.Now().Unix()}
}

// DeleteCharacter removes a character (as a protocol character delete would).
func (s *Server) DeleteCharacter(guid fixture.GUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.chars, guid)
}

// Login puts the character and its account online.
func (s *Server) Login(guid fixture.GUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chars[guid]
	if !ok {
		return fmt.Errorf("%w: character %d", fixture.ErrNotFound, guid)
	}
	c.live.Online = true
	c.durable.Online = true
	if a := s.accounts[c.live.Account]; a != nil {
		a.online = true
	}
	return nil
}

// Logout saves the character and takes it and its account offline.
func (s *Server) Logout(guid fixture.GUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chars[guid]
	if !ok {
		return fmt.Errorf("%w: character %d", fixture.ErrNotFound, guid)
	}
	c.live.Online = false
	c.durable = cloneChar(c.live)
	c.logoutTime = time.Now().Unix()
	if a := s.accounts[c.live.Account]; a != nil {
		a.online = false
	}
	return nil
}

// Live changes the live (unsaved) state of a character.
func (s *Server) Live(guid fixture.GUID, change func(*fixture.Character)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chars[guid]
	if !ok {
		return fmt.Errorf("%w: character %d", fixture.ErrNotFound, guid)
	}
	change(c.live)
	return nil
}

// LiveCharacter returns a copy of the live state of a character.
func (s *Server) LiveCharacter(guid fixture.GUID) (*fixture.Character, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chars[guid]
	if !ok {
		return nil, false
	}
	return cloneChar(c.live), true
}

// Save makes the live state of a character durable (the `.save` step).
func (s *Server) Save(guid fixture.GUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.chars[guid]
	if !ok {
		return fmt.Errorf("%w: character %d", fixture.ErrNotFound, guid)
	}
	c.durable = cloneChar(c.live)
	return nil
}

// LogoutTime returns the durable logout time of a character (Unix seconds).
func (s *Server) LogoutTime(guid fixture.GUID) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.chars[guid]; ok {
		return c.logoutTime
	}
	return 0
}

// AddSpawn stores a persistent spawn (as `.npc add` / `.gobject add` would)
// and returns its id, higher than any before.
func (s *Server) AddSpawn(kind fixture.SpawnKind, sp fixture.Spawn) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSpID++
	sp.ID = s.nextSpID
	s.spawns[kind][sp.ID] = sp
	return sp.ID
}

// --- serving ---

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[conn] = true
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(conn)
	}
}

func (s *Server) serve(conn net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), control.MaxLine+1)
	w := bufio.NewWriter(conn)
	reply := func(r control.Response) bool {
		b, _ := json.Marshal(r)
		_, err := w.Write(append(b, '\n'))
		return err == nil && w.Flush() == nil
	}
	fail := func(id uint64, code, msg string) control.Response {
		return control.Response{ID: id, Error: &control.Error{Code: code, Msg: msg}}
	}

	// hello
	if !sc.Scan() {
		return
	}
	var hello control.Request
	if err := json.Unmarshal(sc.Bytes(), &hello); err != nil || hello.Op != control.OpHello {
		reply(fail(0, control.CodeBadRequest, "first line must be hello"))
		return
	}
	s.logOp(hello.Op)
	if hello.Version != control.Version {
		r := fail(0, control.CodeUnsupportedVersion, fmt.Sprintf("version %d not supported", hello.Version))
		r.Error.Versions = []int{control.Version}
		reply(r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(hello.Token), []byte(s.token)) != 1 {
		reply(fail(0, control.CodeUnauthorized, "bad token"))
		return
	}
	res, _ := json.Marshal(control.HelloResult{Version: control.Version, Server: "stub"})
	if !reply(control.Response{OK: true, Result: res}) {
		return
	}

	for sc.Scan() {
		var req control.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			reply(fail(0, control.CodeBadRequest, err.Error()))
			return
		}
		s.logOp(req.Op)
		if req.ID == 0 {
			reply(fail(0, control.CodeBadRequest, "missing id"))
			return
		}
		result, err := s.handle(&req)
		var resp control.Response
		if err != nil {
			code := control.CodeFor(err)
			if errors.Is(err, errBadRequest) {
				code = control.CodeBadRequest
			}
			resp = fail(req.ID, code, err.Error())
		} else {
			if result == nil {
				result = struct{}{}
			}
			b, _ := json.Marshal(result)
			resp = control.Response{ID: req.ID, OK: true, Result: b}
		}
		if !reply(resp) {
			return
		}
	}
}

func (s *Server) logOp(op string) {
	s.mu.Lock()
	s.ops = append(s.ops, op)
	s.mu.Unlock()
}

var errBadRequest = errors.New("bad request")

func (s *Server) handle(r *control.Request) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Op {
	case control.OpEnsureAccount:
		name := strings.ToUpper(r.Name)
		if a := s.accountByName(name); a != nil {
			a.password = r.Password
			return control.AccountResult{AccountID: uint32(a.id)}, nil
		}
		return control.AccountResult{AccountID: uint32(s.newAccount(name, r.Password))}, nil
	case control.OpCreateAccount:
		name := strings.ToUpper(r.Name)
		if s.accountByName(name) != nil {
			return nil, fmt.Errorf("%w: account %s", fixture.ErrExists, name)
		}
		return control.AccountResult{AccountID: uint32(s.newAccount(name, r.Password))}, nil
	case control.OpSetGMLevel:
		a := s.accountByName(strings.ToUpper(r.Name))
		if a == nil {
			return nil, fmt.Errorf("%w: account %s", fixture.ErrNotFound, strings.ToUpper(r.Name))
		}
		a.gm = r.Level
		return nil, nil
	case control.OpDeleteAccount:
		a := s.accounts[fixture.AccountID(r.AccountID)]
		if a == nil {
			return nil, fmt.Errorf("%w: account id %d", fixture.ErrNotFound, r.AccountID)
		}
		if a.name != strings.ToUpper(r.Name) {
			return nil, fmt.Errorf("%w: account id %d is %s", fixture.ErrMismatch, r.AccountID, a.name)
		}
		if a.online {
			return nil, fmt.Errorf("%w: account %s", fixture.ErrOnline, a.name)
		}
		delete(s.accounts, a.id)
		return nil, nil
	case control.OpLoadCharacter:
		f, err := control.ParseFacets(r.Facets)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errBadRequest, err)
		}
		c, ok := s.chars[fixture.GUID(r.GUID)]
		if !ok {
			return nil, fmt.Errorf("%w: character %s", fixture.ErrNotFound, guidString(r.GUID))
		}
		src := c.durable
		if s.readLive {
			src = c.live
		}
		return control.EncodeCharacter(src, f), nil
	case control.OpShiftLogoutTime:
		c, ok := s.chars[fixture.GUID(r.GUID)]
		if !ok {
			return nil, fmt.Errorf("%w: character %s", fixture.ErrNotFound, guidString(r.GUID))
		}
		if c.live.Online {
			return nil, fmt.Errorf("%w: character %s", fixture.ErrOnline, guidString(r.GUID))
		}
		c.logoutTime += r.Seconds
		return nil, nil
	case control.OpClearGuildState:
		if c, ok := s.chars[fixture.GUID(r.GUID)]; ok {
			c.live.GuildID, c.durable.GuildID = 0, 0
		}
		return nil, nil
	case control.OpPurgeAccount:
		n, online := 0, 0
		for _, c := range s.chars {
			if c.live.Account == fixture.AccountID(r.AccountID) {
				n++
				if c.live.Online {
					online++
				}
			}
		}
		switch {
		case online > 0:
			return nil, fmt.Errorf("%w: %d character(s) online", fixture.ErrOnline, online)
		case n > 0:
			return nil, fmt.Errorf("%w: %d character(s)", fixture.ErrHasCharacters, n)
		}
		return nil, nil
	case control.OpQuerySpawns:
		q, err := r.SpawnQuery()
		if err != nil {
			return nil, err
		}
		out := control.SpawnsResult{Spawns: []control.Spawn{}}
		for _, sp := range s.spawns[q.Kind] {
			if matches(q, sp) {
				out.Spawns = append(out.Spawns, control.EncodeSpawn(sp))
			}
		}
		sort.Slice(out.Spawns, func(i, j int) bool { return out.Spawns[i].ID < out.Spawns[j].ID })
		return out, nil
	case control.OpDeleteSpawn:
		k, err := control.ParseSpawnKind(r.Kind)
		if err != nil {
			return nil, err
		}
		delete(s.spawns[k], r.SpawnID)
		return nil, nil
	}
	return nil, fmt.Errorf("%w: op %q", fixture.ErrUnsupported, r.Op)
}

func (s *Server) accountByName(name string) *account {
	for _, a := range s.accounts {
		if a.name == name {
			return a
		}
	}
	return nil
}

func (s *Server) newAccount(name, password string) fixture.AccountID {
	s.nextAcct++
	s.accounts[s.nextAcct] = &account{id: s.nextAcct, name: name, password: password}
	return s.nextAcct
}

func matches(q fixture.SpawnQuery, sp fixture.Spawn) bool {
	if sp.Map != q.Map || (q.Entry != 0 && sp.Entry != q.Entry) {
		return false
	}
	if q.HasBox() && (sp.X < q.MinX || sp.X > q.MaxX || sp.Y < q.MinY || sp.Y > q.MaxY) {
		return false
	}
	if q.SpawnMask != 0 && sp.SpawnMask&q.SpawnMask == 0 {
		return false
	}
	if q.PhaseMask != 0 && sp.PhaseMask&q.PhaseMask == 0 {
		return false
	}
	return true
}

func guidString(g control.HexGUID) string { return fmt.Sprintf("0x%X", uint64(g)) }

func cloneChar(c *fixture.Character) *fixture.Character {
	out := *c
	out.Inventory = append([]fixture.Item(nil), c.Inventory...)
	out.Mail = append([]fixture.Item(nil), c.Mail...)
	out.Auras = append([]uint32(nil), c.Auras...)
	out.InstanceBinds = append([]fixture.InstanceBind(nil), c.InstanceBinds...)
	out.Quests = cloneMap(c.Quests)
	out.Spells = cloneMap(c.Spells)
	out.Cooldowns = cloneMap(c.Cooldowns)
	out.Achievements = cloneMap(c.Achievements)
	return &out
}

func cloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
