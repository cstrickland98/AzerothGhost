package e2eharness

import "github.com/azerothcore/AzerothGhost/e2e/fixture/sqlstore"

// ComputeSRP6 returns salt and verifier matching ToCloud9 authserver / AzerothCore:
// v = g^x mod N with x = SHA1(salt | SHA1(username:password)) as little-endian int.
// The implementation lives in fixture/sqlstore, which owns the account statements.
func ComputeSRP6(username, password string) (salt, verifier []byte) {
	return sqlstore.ComputeSRP6(username, password)
}
