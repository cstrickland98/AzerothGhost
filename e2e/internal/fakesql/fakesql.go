// Package fakesql is a scripted database/sql driver for unit tests of the
// e2e fixture code. It needs no server: each test registers a Script under a
// unique DSN and opens it with sql.Open(fakesql.Driver, dsn).
//
// A Script is a queue of expected statements. Every query or exec consumes
// the next Step, checks that the statement contains Step.Match, and returns
// Step's rows, result or error. Unexpected statements fail with an error that
// names them, so the caller under test surfaces it.
package fakesql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Driver is the registered driver name.
const Driver = "fixture-fakesql"

// Step is one expected statement.
type Step struct {
	Match        string           // substring the statement must contain
	Cols         []string         // result columns (queries)
	Rows         [][]driver.Value // result rows (queries)
	Err          error            // returned instead of a result
	LastInsertID int64
	RowsAffected int64
}

// Call is one statement the script received.
type Call struct {
	Query string
	Args  []any
}

// Script is the expected statement sequence of one DSN.
type Script struct {
	mu      sync.Mutex
	steps   []Step
	calls   []Call
	PingErr error // returned by every Ping

	opens   int
	closes  int
	commits int
	rollbks int
}

// Expect appends steps.
func (s *Script) Expect(steps ...Step) *Script {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, steps...)
	return s
}

// Calls returns the statements received so far.
func (s *Script) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// Remaining returns the number of unconsumed steps.
func (s *Script) Remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.steps)
}

// Opens returns the number of driver connections opened.
func (s *Script) Opens() int { s.mu.Lock(); defer s.mu.Unlock(); return s.opens }

// Closes returns the number of driver connections closed.
func (s *Script) Closes() int { s.mu.Lock(); defer s.mu.Unlock(); return s.closes }

// Commits returns the number of committed transactions.
func (s *Script) Commits() int { s.mu.Lock(); defer s.mu.Unlock(); return s.commits }

// Rollbacks returns the number of rolled-back transactions.
func (s *Script) Rollbacks() int { s.mu.Lock(); defer s.mu.Unlock(); return s.rollbks }

func (s *Script) next(query string, args []driver.NamedValue) (Step, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := Call{Query: query}
	for _, a := range args {
		c.Args = append(c.Args, a.Value)
	}
	s.calls = append(s.calls, c)
	if len(s.steps) == 0 {
		return Step{}, fmt.Errorf("fakesql: unexpected statement %q", compact(query))
	}
	st := s.steps[0]
	if !strings.Contains(compact(query), compact(st.Match)) {
		return Step{}, fmt.Errorf("fakesql: statement %q does not match expected %q", compact(query), st.Match)
	}
	s.steps = s.steps[1:]
	return st, nil
}

func compact(q string) string { return strings.Join(strings.Fields(q), " ") }

var (
	regMu   sync.Mutex
	scripts = map[string]*Script{}
	seq     int
)

// New registers a fresh Script and returns it with its DSN.
func New() (*Script, string) {
	regMu.Lock()
	defer regMu.Unlock()
	seq++
	dsn := fmt.Sprintf("script-%d", seq)
	s := &Script{}
	scripts[dsn] = s
	return s, dsn
}

// Open registers a fresh Script and returns it with an open *sql.DB.
func Open() (*Script, *sql.DB) {
	s, dsn := New()
	db, err := sql.Open(Driver, dsn)
	if err != nil {
		panic(err)
	}
	return s, db
}

func init() { sql.Register(Driver, drv{}) }

type drv struct{}

func (drv) Open(dsn string) (driver.Conn, error) {
	regMu.Lock()
	s := scripts[dsn]
	regMu.Unlock()
	if s == nil {
		return nil, fmt.Errorf("fakesql: unknown dsn %q", dsn)
	}
	s.mu.Lock()
	s.opens++
	s.mu.Unlock()
	return &conn{s: s}, nil
}

type conn struct{ s *Script }

var (
	_ driver.QueryerContext = (*conn)(nil)
	_ driver.ExecerContext  = (*conn)(nil)
	_ driver.Pinger         = (*conn)(nil)
	_ driver.ConnBeginTx    = (*conn)(nil)
)

func (c *conn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("fakesql: Prepare not supported")
}

func (c *conn) Close() error {
	c.s.mu.Lock()
	c.s.closes++
	c.s.mu.Unlock()
	return nil
}

func (c *conn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }

func (c *conn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return tx{c.s}, nil }

func (c *conn) Ping(context.Context) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.s.PingErr
}

func (c *conn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	st, err := c.s.next(query, args)
	if err != nil {
		return nil, err
	}
	if st.Err != nil {
		return nil, st.Err
	}
	return &rows{cols: st.Cols, data: st.Rows}, nil
}

func (c *conn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	st, err := c.s.next(query, args)
	if err != nil {
		return nil, err
	}
	if st.Err != nil {
		return nil, st.Err
	}
	return result{st.LastInsertID, st.RowsAffected}, nil
}

type tx struct{ s *Script }

func (t tx) Commit() error {
	t.s.mu.Lock()
	t.s.commits++
	t.s.mu.Unlock()
	return nil
}

func (t tx) Rollback() error {
	t.s.mu.Lock()
	t.s.rollbks++
	t.s.mu.Unlock()
	return nil
}

type result struct{ id, n int64 }

func (r result) LastInsertId() (int64, error) { return r.id, nil }
func (r result) RowsAffected() (int64, error) { return r.n, nil }

type rows struct {
	cols []string
	data [][]driver.Value
	i    int
}

func (r *rows) Columns() []string {
	if r.cols == nil && len(r.data) > 0 {
		cols := make([]string, len(r.data[0]))
		for i := range cols {
			cols[i] = fmt.Sprintf("c%d", i)
		}
		r.cols = cols
	}
	return r.cols
}

func (r *rows) Close() error { return nil }

func (r *rows) Next(dest []driver.Value) error {
	if r.i >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.i])
	r.i++
	return nil
}

// Row is a convenience for one result row.
func Row(v ...driver.Value) []driver.Value { return v }
