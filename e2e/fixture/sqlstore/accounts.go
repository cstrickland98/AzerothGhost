package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/azerothcore/AzerothGhost/e2e/fixture"
)

// Accounts is the acore_auth store.
type Accounts struct{ c *Conn }

var _ fixture.Accounts = (*Accounts)(nil)

// NewAccounts returns the Accounts store over c.
func NewAccounts(c *Conn) *Accounts { return &Accounts{c: c} }

// Close closes the store's Conn (a no-op for a borrowed handle).
func (a *Accounts) Close() error { return a.c.Close() }

// EnsureAccount implements fixture.Accounts.
func (a *Accounts) EnsureAccount(ctx context.Context, name, password string) (fixture.AccountID, error) {
	db, err := open(ctx, a.c, fixture.StoreAccounts)
	if err != nil {
		return 0, err
	}
	id, err := EnsureAccount(ctx, db, name, password)
	return id, Unavailable(err)
}

// CreateAccount implements fixture.Accounts.
func (a *Accounts) CreateAccount(ctx context.Context, name, password string) (fixture.AccountID, error) {
	db, err := open(ctx, a.c, fixture.StoreAccounts)
	if err != nil {
		return 0, err
	}
	id, err := CreateAccount(ctx, db, name, password)
	if isDuplicate(err) {
		return 0, fmt.Errorf("%w: account %s", fixture.ErrExists, strings.ToUpper(name))
	}
	return id, Unavailable(err)
}

// SetGMLevel implements fixture.Accounts. Level 0 removes every
// account_access row of the account; other levels upsert the all-realms row
// (RealmID -1), as SetGM does.
func (a *Accounts) SetGMLevel(ctx context.Context, name string, level uint8) error {
	db, err := open(ctx, a.c, fixture.StoreAccounts)
	if err != nil {
		return err
	}
	if level != 0 {
		err = SetGM(ctx, db, name, int(level))
	} else {
		var id uint32
		id, err = accountID(ctx, db, name)
		if err == nil {
			_, err = db.ExecContext(ctx, `DELETE FROM account_access WHERE id = ?`, id)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: account %s", fixture.ErrNotFound, strings.ToUpper(name))
	}
	return Unavailable(err)
}

// QuarantineTimeout bounds the ban written when DeleteAccount fails midway.
var QuarantineTimeout = 5 * time.Second

// DeleteAccount implements fixture.Accounts.
func (a *Accounts) DeleteAccount(ctx context.Context, id fixture.AccountID, name string) (err error) {
	db, err := open(ctx, a.c, fixture.StoreAccounts)
	if err != nil {
		return err
	}
	u := strings.ToUpper(name)
	var actual string
	switch err := db.QueryRowContext(ctx, `SELECT username FROM account WHERE id = ?`, id).Scan(&actual); {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: account id %d", fixture.ErrNotFound, id)
	case err != nil:
		return Unavailable(err)
	}
	if actual != u {
		return fmt.Errorf("%w: account id %d is %s, not %s", fixture.ErrMismatch, id, actual, u)
	}
	var online int
	if err := db.QueryRowContext(ctx, `SELECT online FROM account WHERE id = ?`, id).Scan(&online); err != nil {
		return Unavailable(err)
	}
	if online != 0 {
		return fmt.Errorf("%w: account %s", fixture.ErrOnline, u)
	}

	// From here on a failure leaves residue: ban it so it cannot log in.
	defer func() {
		if err == nil {
			return
		}
		qctx, cancel := context.WithTimeout(context.Background(), QuarantineTimeout)
		defer cancel()
		if _, qerr := db.ExecContext(qctx, `INSERT INTO account_banned (id, bandate, unbandate, bannedby, banreason, active) SELECT id, UNIX_TIMESTAMP(), UNIX_TIMESTAMP(), 'E2E cleanup', 'Incomplete e2e account cleanup', 1 FROM account WHERE id = ? AND username = ?`, id, u); qerr != nil {
			err = errors.Join(err, fmt.Errorf("quarantine failed: %w", qerr))
		}
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Unavailable(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		`DELETE FROM account_access WHERE id = ?`,
		`DELETE FROM realmcharacters WHERE acctid = ?`,
		`DELETE FROM account_banned WHERE id = ?`,
		`DELETE FROM account_muted WHERE guid = ?`,
		`DELETE FROM account WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return Unavailable(err)
		}
	}
	return Unavailable(tx.Commit())
}

// --- statements (raw database/sql errors) ---

// EnsureAccount creates the account (expansion 2) or resets its SRP6 salt and
// verifier. Name and password are upper-cased. Returns the account id.
func EnsureAccount(ctx context.Context, q Querier, username, password string) (fixture.AccountID, error) {
	u := strings.ToUpper(username)
	p := strings.ToUpper(password)
	salt, verifier := ComputeSRP6(u, p)
	var id uint32
	err := q.QueryRowContext(ctx, `SELECT id FROM account WHERE username=?`, u).Scan(&id)
	if err == sql.ErrNoRows {
		res, err := q.ExecContext(ctx, `INSERT INTO account (username, salt, verifier, expansion) VALUES (?,?,?,2)`, u, salt, verifier)
		if err != nil {
			return 0, err
		}
		newID, err := res.LastInsertId()
		return fixture.AccountID(newID), err
	}
	if err != nil {
		return 0, err
	}
	_, err = q.ExecContext(ctx, `UPDATE account SET salt=?, verifier=? WHERE username=?`, salt, verifier, u)
	return fixture.AccountID(id), err
}

// CreateAccount inserts a new account (expansion 2) and never upserts; a name
// collision is a duplicate-key error. Name and password are upper-cased.
func CreateAccount(ctx context.Context, q Querier, username, password string) (fixture.AccountID, error) {
	u := strings.ToUpper(username)
	salt, verifier := ComputeSRP6(u, strings.ToUpper(password))
	res, err := q.ExecContext(ctx, `INSERT INTO account (username, salt, verifier, expansion) VALUES (?, ?, ?, 2)`, u, salt, verifier)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	return fixture.AccountID(id), err
}

// SetGM upserts the all-realms (RealmID -1) GM level of an account.
// sql.ErrNoRows for an unknown name.
func SetGM(ctx context.Context, q Querier, username string, level int) error {
	id, err := accountID(ctx, q, username)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO account_access (id, gmlevel, RealmID) VALUES (?,?, -1)
		 ON DUPLICATE KEY UPDATE gmlevel=VALUES(gmlevel)`,
		id, level,
	)
	return err
}

func accountID(ctx context.Context, q Querier, username string) (uint32, error) {
	var id uint32
	err := q.QueryRowContext(ctx, `SELECT id FROM account WHERE username=?`, strings.ToUpper(username)).Scan(&id)
	return id, err
}
