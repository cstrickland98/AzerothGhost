package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// Config locates a test-control port.
type Config struct {
	Addr  string // host:port, from E2E_CONTROL_ADDR; empty = not configured
	Token string // shared secret, from E2E_CONTROL_TOKEN; never logged

	// DialTimeout bounds dial plus hello when the caller's context has no
	// earlier deadline. Default 10 s.
	DialTimeout time.Duration
}

// MaxLine is the longest line either side accepts, newline excluded.
const MaxLine = 16 << 20

// Client is a connection to a test-control port. It implements
// fixture.Accounts, fixture.State and fixture.Spawns. It dials on first use,
// sends hello, and redials on the next operation after the connection
// breaks. It is safe for concurrent use: requests are matched to replies by
// id, so several can be in flight.
type Client struct {
	cfg Config

	mu      sync.Mutex
	conn    net.Conn
	pending map[uint64]chan *Response
	nextID  uint64
	closed  bool
	server  string // from the hello reply

	writeMu sync.Mutex
}

var (
	_ fixture.Accounts = (*Client)(nil)
	_ fixture.State    = (*Client)(nil)
	_ fixture.Spawns   = (*Client)(nil)
)

// New returns a Client for cfg. No connection is made here.
func New(cfg Config) *Client {
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	return &Client{cfg: cfg, pending: map[uint64]chan *Response{}}
}

// Open returns a Fixture whose three stores are a new Client for cfg.
// Closing the Fixture closes the Client.
func Open(cfg Config) *fixture.Fixture {
	c := New(cfg)
	return fixture.New(Kind, c, c, c)
}

// Close closes the connection; later operations return ErrUnavailable.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		c.drop(conn, errors.New("client closed"))
	}
	return nil
}

// Server returns the server name from the last hello reply ("" before).
func (c *Client) Server() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.server
}

func unavailable(format string, args ...any) error {
	return fmt.Errorf("%w: control: %s", fixture.ErrUnavailable, fmt.Sprintf(format, args...))
}

// connectLocked dials and says hello. c.mu is held.
func (c *Client) connectLocked(ctx context.Context) error {
	if c.cfg.Addr == "" {
		return fixture.NotConfiguredError("control")
	}
	dctx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(dctx, "tcp", c.cfg.Addr)
	if err != nil {
		return unavailable("dial %s: %v", c.cfg.Addr, err)
	}
	if dl, ok := dctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	sc := newScanner(conn)
	hello, _ := json.Marshal(Request{Op: OpHello, Version: Version, Token: c.cfg.Token})
	if _, err := conn.Write(append(hello, '\n')); err != nil {
		conn.Close()
		return unavailable("hello to %s: %v", c.cfg.Addr, err)
	}
	if !sc.Scan() {
		conn.Close()
		return unavailable("hello to %s: no reply: %v", c.cfg.Addr, scanErr(sc))
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		conn.Close()
		return unavailable("hello to %s: bad reply: %v", c.cfg.Addr, err)
	}
	if resp.Error != nil {
		conn.Close()
		return fmt.Errorf("hello to %s: %w", c.cfg.Addr, ErrorFor(resp.Error))
	}
	var hr HelloResult
	if err := json.Unmarshal(resp.Result, &hr); err != nil || !resp.OK || hr.Version != Version {
		conn.Close()
		return unavailable("hello to %s: server speaks version %d, want %d", c.cfg.Addr, hr.Version, Version)
	}
	_ = conn.SetDeadline(time.Time{})
	c.conn, c.server = conn, hr.Server
	go c.read(conn, sc)
	return nil
}

func newScanner(conn net.Conn) *bufio.Scanner {
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), MaxLine+1)
	return sc
}

func scanErr(sc *bufio.Scanner) error {
	if err := sc.Err(); err != nil {
		return err
	}
	return errors.New("connection closed")
}

// read dispatches replies to their callers until the connection breaks.
func (c *Client) read(conn net.Conn, sc *bufio.Scanner) {
	for sc.Scan() {
		var resp Response
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
			c.drop(conn, fmt.Errorf("bad reply: %w", err))
			return
		}
		c.mu.Lock()
		ch := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- &resp
		}
	}
	c.drop(conn, scanErr(sc))
}

// drop closes conn and fails every request waiting on it. The next operation
// redials.
func (c *Client) drop(conn net.Conn, cause error) {
	c.mu.Lock()
	if c.conn != conn {
		c.mu.Unlock()
		_ = conn.Close()
		return
	}
	c.conn = nil
	pending := c.pending
	c.pending = map[uint64]chan *Response{}
	c.mu.Unlock()
	_ = conn.Close()
	for _, ch := range pending {
		ch <- &Response{Error: &Error{Code: CodeUnavailable, Msg: "connection lost: " + cause.Error()}}
	}
}

// call sends req and decodes the result into out (if non-nil).
func (c *Client) call(ctx context.Context, req Request, out any) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: control: %w", fixture.ErrUnavailable, err)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return unavailable("client closed")
	}
	if c.conn == nil {
		if err := c.connectLocked(ctx); err != nil {
			c.mu.Unlock()
			return err
		}
	}
	c.nextID++
	req.ID = c.nextID
	ch := make(chan *Response, 1)
	c.pending[req.ID] = ch
	conn := c.conn
	c.mu.Unlock()

	line, err := json.Marshal(req)
	if err != nil {
		c.forget(req.ID)
		return fmt.Errorf("%w: control: encode %s: %v", fixture.ErrUnsupported, req.Op, err)
	}
	c.writeMu.Lock()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetWriteDeadline(dl)
	}
	_, err = conn.Write(append(line, '\n'))
	_ = conn.SetWriteDeadline(time.Time{})
	c.writeMu.Unlock()
	if err != nil {
		c.drop(conn, err)
		return unavailable("%s: %v", req.Op, err)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return ErrorFor(resp.Error)
		}
		if out != nil {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return unavailable("%s: bad result: %v", req.Op, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.forget(req.ID)
		return fmt.Errorf("%w: control: %s: %w", fixture.ErrUnavailable, req.Op, ctx.Err())
	}
}

func (c *Client) forget(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// --- fixture.Accounts ---

// EnsureAccount implements fixture.Accounts.
func (c *Client) EnsureAccount(ctx context.Context, name, password string) (fixture.AccountID, error) {
	var r AccountResult
	err := c.call(ctx, Request{Op: OpEnsureAccount, Name: name, Password: password}, &r)
	return fixture.AccountID(r.AccountID), err
}

// CreateAccount implements fixture.Accounts.
func (c *Client) CreateAccount(ctx context.Context, name, password string) (fixture.AccountID, error) {
	var r AccountResult
	err := c.call(ctx, Request{Op: OpCreateAccount, Name: name, Password: password}, &r)
	return fixture.AccountID(r.AccountID), err
}

// SetGMLevel implements fixture.Accounts.
func (c *Client) SetGMLevel(ctx context.Context, name string, level uint8) error {
	return c.call(ctx, Request{Op: OpSetGMLevel, Name: name, Level: level}, nil)
}

// DeleteAccount implements fixture.Accounts.
func (c *Client) DeleteAccount(ctx context.Context, id fixture.AccountID, name string) error {
	return c.call(ctx, Request{Op: OpDeleteAccount, AccountID: uint32(id), Name: name}, nil)
}

// --- fixture.State ---

// LoadCharacter implements fixture.State.
func (c *Client) LoadCharacter(ctx context.Context, guid fixture.GUID, f fixture.Facet) (*fixture.Character, error) {
	var r Character
	if err := c.call(ctx, Request{Op: OpLoadCharacter, GUID: HexGUID(guid), Facets: FacetNames(f)}, &r); err != nil {
		return nil, err
	}
	ch := DecodeCharacter(r, f)
	ch.GUID = guid
	return ch, nil
}

// ShiftLogoutTime implements fixture.State. d is sent in whole seconds.
func (c *Client) ShiftLogoutTime(ctx context.Context, guid fixture.GUID, d time.Duration) error {
	return c.call(ctx, Request{Op: OpShiftLogoutTime, GUID: HexGUID(guid), Seconds: int64(d / time.Second)}, nil)
}

// ClearGuildState implements fixture.State.
func (c *Client) ClearGuildState(ctx context.Context, guid fixture.GUID) error {
	return c.call(ctx, Request{Op: OpClearGuildState, GUID: HexGUID(guid)}, nil)
}

// PurgeAccount implements fixture.State.
func (c *Client) PurgeAccount(ctx context.Context, id fixture.AccountID) error {
	return c.call(ctx, Request{Op: OpPurgeAccount, AccountID: uint32(id)}, nil)
}

// --- fixture.Spawns ---

// QuerySpawns implements fixture.Spawns.
func (c *Client) QuerySpawns(ctx context.Context, q fixture.SpawnQuery) ([]fixture.Spawn, error) {
	kind, err := SpawnKindName(q.Kind)
	if err != nil {
		return nil, err
	}
	var r SpawnsResult
	err = c.call(ctx, Request{
		Op: OpQuerySpawns, Kind: kind, Map: q.Map, Entry: q.Entry,
		MinX: q.MinX, MaxX: q.MaxX, MinY: q.MinY, MaxY: q.MaxY,
		SpawnMask: q.SpawnMask, PhaseMask: q.PhaseMask,
	}, &r)
	if err != nil {
		return nil, err
	}
	out := make([]fixture.Spawn, 0, len(r.Spawns))
	for _, s := range r.Spawns {
		out = append(out, DecodeSpawn(s))
	}
	return out, nil
}

// DeleteSpawn implements fixture.Spawns.
func (c *Client) DeleteSpawn(ctx context.Context, kind fixture.SpawnKind, id uint32) error {
	k, err := SpawnKindName(kind)
	if err != nil {
		return err
	}
	return c.call(ctx, Request{Op: OpDeleteSpawn, Kind: k, SpawnID: id}, nil)
}
