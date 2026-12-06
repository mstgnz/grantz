//go:build integration

package integration

import (
	"testing"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/mstgnz/grantz/sqlstore"
)

// postgresPgx is Postgres through pgx, the driver a new project of the stack opens
// database/sql with. Same database and DSN as postgres; only the driver differs, and the
// driver is what binds the user id and scans every row.
var postgresPgx = func() engine {
	e := postgres
	e.name = "postgres-pgx"
	e.driver = "pgx"
	return e
}()

// TestPostgresPgx runs the whole suite through pgx. The name starts with TestPostgres, so
// make test-postgres runs it too.
func TestPostgresPgx(t *testing.T) { runSuite(t, postgresPgx) }

// byteArrayID is a project's own uuid type: a named [16]byte with no Value method. The store
// passes it to the driver unchanged, because only the standard library's uuid.UUID is sent
// as text.
type byteArrayID [16]byte

func (id byteArrayID) String() string { return uuid.UUID(id).String() }

// TestPostgresPgxBindsANamedByteArrayUserID: pgx encodes a named [16]byte as a uuid, so a
// project with such an id type keeps working. That is the README's claim, and the reason
// v0.5.0 converts no id but the standard library's uuid.
func TestPostgresPgxBindsANamedByteArrayUserID(t *testing.T) {
	testUUIDUserID(t, postgresPgx, sqlstore.NewOf[byteArrayID],
		byteArrayID(uuid.MustParse("11111111-1111-1111-1111-111111111111")),
		byteArrayID(uuid.MustParse("22222222-2222-2222-2222-222222222222")))
}
