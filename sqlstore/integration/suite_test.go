//go:build integration

// Package integration exercises sqlstore against real databases, because what these tests
// check is the SQL itself: the union of role grants with user exceptions, the active-role
// filter, and the upsert. A mock would only prove that the strings in this file match the
// strings in the other one.
//
// The suite is written once and run against every engine the store speaks. That is the
// point of the engine table below: a behaviour that holds on Postgres and not on MySQL is
// exactly the kind of difference a second dialect introduces, and it has to fail here
// rather than in whichever project happens to be on the other engine.
//
// This is a SEPARATE MODULE, and that is deliberate. The tests need database drivers, and
// a test dependency in the library's own go.mod is not free: Go's minimal version
// selection would push those driver versions onto every consumer. A project already on
// lib/pq would find its driver upgraded by importing an authorization library. Keeping
// the drivers here means the published grantz module requires nothing.
//
// Run it with databases:
//
//	docker compose up -d
//	GRANTZ_TEST_DSN="postgres://grantz:grantz@localhost:5433/grantz?sslmode=disable" \
//	GRANTZ_TEST_MYSQL_DSN="grantz:grantz@tcp(localhost:3307)/grantz" \
//	  go test -tags=integration ./sqlstore/integration/
//
// Each engine skips when its own DSN is unset, so running one of them is fine. Both DSNs
// must name throwaway databases: the suite drops and recreates the grantz tables, and it
// refuses a database that holds any other table.
package integration

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	stduuid "uuid"

	"github.com/google/uuid"
	"github.com/mstgnz/grantz"
	"github.com/mstgnz/grantz/sqlstore"
)

// engine is everything the suite needs to know about a database it is running against.
//
// The list is short on purpose: if it grew to hold per-engine assertions, the suite would
// have stopped testing that the two behave the same.
type engine struct {
	name       string
	driver     string
	dsnEnv     string
	schema     string
	uuidSchema string

	// keyColumn is the only identifier the seeds have to spell differently. KEY is
	// reserved in MySQL and needs backticks; Postgres takes it bare and would reject the
	// backticks. There is no spelling both accept.
	keyColumn string

	// placeholder is how the nth bind parameter is written, for the seeds that take one.
	placeholder func(n int) string

	// setSessionZone moves one connection off UTC. Neither engine accepts the other's
	// spelling.
	setSessionZone string

	// listTables names every table in the database the DSN points at. Postgres reads
	// pg_tables: information_schema hides the tables the user holds no grant on.
	listTables string

	// timeText reads a time column as text in SQL; %s names the column. Read through the
	// driver, a MySQL datetime becomes whatever parseTime and loc in the DSN make of it.
	timeText string

	// collation is the clause each table in the schema files ends with, "" where the files
	// name none. Postgres compares text byte for byte, as Go does; a MySQL table takes the
	// server's default collation unless it names one.
	collation string

	newStore        func(*sql.DB) *sqlstore.Store
	newUUIDStore    func(*sql.DB) *sqlstore.StoreOf[uuid.UUID]
	newStdUUIDStore func(*sql.DB) *sqlstore.StoreOf[stduuid.UUID]
}

var postgres = engine{
	name:            "postgres",
	driver:          "postgres",
	dsnEnv:          "GRANTZ_TEST_DSN",
	schema:          "../../migrations/001_init_postgres.sql",
	uuidSchema:      "../../migrations/001_init_postgres_uuid.sql",
	keyColumn:       "key",
	placeholder:     func(n int) string { return fmt.Sprintf("$%d", n) },
	setSessionZone:  "SET TIME ZONE INTERVAL '+05:00' HOUR TO MINUTE",
	listTables:      `SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')`,
	timeText:        "%s::text",
	newStore:        sqlstore.New,
	newUUIDStore:    sqlstore.NewOf[uuid.UUID],
	newStdUUIDStore: sqlstore.NewOf[stduuid.UUID],
}

var mysql = engine{
	name:            "mysql",
	driver:          "mysql",
	dsnEnv:          "GRANTZ_TEST_MYSQL_DSN",
	schema:          "../../migrations/001_init_mysql.sql",
	uuidSchema:      "../../migrations/001_init_mysql_uuid.sql",
	keyColumn:       "`key`",
	placeholder:     func(int) string { return "?" },
	setSessionZone:  "SET time_zone = '+05:00'",
	listTables:      `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()`,
	timeText:        "CAST(%s AS CHAR)",
	collation:       " COLLATE=utf8mb4_0900_bin",
	newStore:        sqlstore.NewMySQL,
	newUUIDStore:    sqlstore.NewMySQLOf[uuid.UUID],
	newStdUUIDStore: sqlstore.NewMySQLOf[stduuid.UUID],
}

// runSuite is the whole contract, run against one engine.
func runSuite(t *testing.T, e engine) {
	t.Run("LoadUserGrantsUnionsRolesAndExceptions", func(t *testing.T) { testUnionsRolesAndExceptions(t, e) })
	t.Run("InactiveRoleIsIgnored", func(t *testing.T) { testInactiveRoleIsIgnored(t, e) })
	t.Run("FieldsAndScopeRoundTrip", func(t *testing.T) { testFieldsAndScopeRoundTrip(t, e) })
	t.Run("SyncPermissionsUpsertsAndReportsOrphans", func(t *testing.T) { testSyncUpsertsAndReportsOrphans(t, e) })
	t.Run("KeysAndEffectsCompareByteForByte", func(t *testing.T) { testKeysAndEffectsCompareByteForByte(t, e) })
	t.Run("CaseInsensitiveOlderSchemaStillDenies", func(t *testing.T) { testCaseInsensitiveOlderSchemaStillDenies(t, e) })
	t.Run("UUIDUserIDAgainstTheUUIDSchema", func(t *testing.T) {
		testUUIDUserID(t, e, e.newUUIDStore,
			uuid.MustParse("11111111-1111-1111-1111-111111111111"),
			uuid.MustParse("22222222-2222-2222-2222-222222222222"))
	})
	t.Run("StdlibUUIDUserIDAgainstTheUUIDSchema", func(t *testing.T) {
		testUUIDUserID(t, e, e.newStdUUIDStore,
			stduuid.MustParse("11111111-1111-1111-1111-111111111111"),
			stduuid.MustParse("22222222-2222-2222-2222-222222222222"))
	})
	t.Run("UUIDUserIDMatchesInEitherCase", func(t *testing.T) { testUUIDUserIDMatchesInEitherCase(t, e) })
	t.Run("RoleIDIsGenerated", func(t *testing.T) { testRoleIDIsGenerated(t, e) })
	t.Run("GeneratedRoleIDAfterAFixedIDSeed", func(t *testing.T) { testGeneratedRoleIDAfterAFixedIDSeed(t, e) })
	t.Run("CreatedAtIsUTCWhateverTheSessionZone", func(t *testing.T) { testCreatedAtIsUTC(t, e) })
	t.Run("RefusesADatabaseWithOtherTables", func(t *testing.T) { testRefusesADatabaseWithOtherTables(t, e) })
}

func testDB(t *testing.T, e engine) *sql.DB { return schemaDB(t, e, e.schema) }

// uuidTestDB is testDB against the uuid variant of the schema.
func uuidTestDB(t *testing.T, e engine) *sql.DB { return schemaDB(t, e, e.uuidSchema) }

func schemaDB(t *testing.T, e engine, migration string) *sql.DB {
	t.Helper()
	return schemaTextDB(t, e, migration, readSchema(t, migration))
}

// schemaTextDB is schemaDB for schema text that is not a shipped file as it stands; name
// says what it is in a failure.
func schemaTextDB(t *testing.T, e engine, name, schema string) *sql.DB {
	t.Helper()

	dsn := os.Getenv(e.dsnEnv)
	if dsn == "" {
		t.Skipf("%s not set", e.dsnEnv)
	}

	db, err := sql.Open(e.driver, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatalf("ping: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// The DSN is not printed: it may carry a password.
	foreign, err := foreignTables(t.Context(), db, e)
	if err != nil {
		t.Fatalf("check for a throwaway database: %v", err)
	}
	if len(foreign) > 0 {
		t.Fatalf("%s points at a database with tables the suite did not create (%s); the suite drops and recreates the grantz tables, so give it a throwaway database",
			e.dsnEnv, strings.Join(foreign, ", "))
	}

	applySchema(t, db, name, schema)
	return db
}

func readSchema(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	return string(raw)
}

// suiteTablePrefix names the only tables the suite expects to find, because applySchema
// drops and recreates them. Anything else means the DSN points at a database that is not
// a throwaway one.
const suiteTablePrefix = "grantz_"

// foreignTables lists the tables in db that the suite did not create.
func foreignTables(ctx context.Context, db *sql.DB, e engine) ([]string, error) {
	rows, err := db.QueryContext(ctx, e.listTables)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()

	var foreign []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan table name: %w", err)
		}
		if !strings.HasPrefix(name, suiteTablePrefix) {
			foreign = append(foreign, name)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	return foreign, nil
}

// applySchema drops the tables before creating them, rather than truncating.
//
// The schema files define the SAME tables with a different user_id type, and
// CREATE TABLE IF NOT EXISTS would quietly keep whichever suite ran first: the uuid tests
// would then insert into a bigint column and fail in a way that reads like a driver bug.
// Dropping makes the file under test the one actually in effect, whatever ran before it.
func applySchema(t *testing.T, db *sql.DB, name, schema string) {
	t.Helper()

	// Order matters: the child tables reference the parents. Dropping child-first also
	// avoids CASCADE, which Postgres accepts and MySQL does not.
	for _, table := range []string{
		"grantz_user_permissions",
		"grantz_user_roles",
		"grantz_role_permissions",
		"grantz_roles",
		"grantz_permissions",
	} {
		if _, err := db.ExecContext(t.Context(), "DROP TABLE IF EXISTS "+table); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}

	for _, stmt := range statements(schema) {
		if _, err := db.ExecContext(t.Context(), stmt); err != nil {
			t.Fatalf("apply schema %s: %v\n%s", name, err, stmt)
		}
	}
}

// statements splits a migration into single statements.
//
// One Exec per statement rather than handing the whole file over: the MySQL driver refuses
// multiple statements in one call unless the DSN opts in, and a DSN flag is a worse thing
// to require of whoever runs these than a split on semicolons. The schema files carry no
// semicolon inside a string or a body, which is what makes the naive split safe.
func statements(schema string) []string {
	var stripped strings.Builder
	for _, line := range strings.Split(schema, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		stripped.WriteString(line)
		stripped.WriteString("\n")
	}

	var out []string
	for _, stmt := range strings.Split(stripped.String(), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		out = append(out, stmt)
	}
	return out
}

func seed(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.ExecContext(t.Context(), s); err != nil {
			t.Fatalf("seed %q: %v", s, err)
		}
	}
}

// testUnionsRolesAndExceptions is the query's whole job: role grants and user-level
// exceptions have to come back together, denials included. Returning only the allowances
// would leave the authorizer unable to honour deny precedence, and the symptom would be
// that revoking one person's access silently does nothing.
func testUnionsRolesAndExceptions(t *testing.T, e engine) {
	db := testDB(t, e)
	store := e.newStore(db)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action) VALUES
		   ('invoices.create', 'invoices', 'create'),
		   ('invoices.cancel', 'invoices', 'cancel')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'clerk', 'Clerk')`, e.keyColumn),
		`INSERT INTO grantz_role_permissions (role_id, permission_key) VALUES
		   (1, 'invoices.create'),
		   (1, 'invoices.cancel')`,
		`INSERT INTO grantz_user_roles (user_id, role_id) VALUES (7, 1)`,
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES
		   (7, 'invoices.cancel', 'deny')`,
	)

	grants, err := store.LoadUserGrants(context.Background(), 7)
	if err != nil {
		t.Fatalf("LoadUserGrants: %v", err)
	}
	if len(grants) != 3 {
		t.Fatalf("got %d grants, want 3 (2 from the role, 1 exception)", len(grants))
	}

	var sawDeny, sawRoleGrant bool
	for _, g := range grants {
		if g.Key == "invoices.create" && g.FromRole {
			sawRoleGrant = true
		}
		if g.Key == "invoices.cancel" && g.Effect == grantz.EffectDeny {
			sawDeny = true
			if g.FromRole {
				t.Error("the exception was reported as coming from a role")
			}
		}
	}
	if !sawDeny {
		t.Fatal("the user-level deny did not come back")
	}
	// from_role is a boolean literal in the query, and MySQL returns it as 1 and 0 rather
	// than as a boolean. If that ever stopped converting, every grant would look like an
	// exception and deny precedence would still work, so nothing else here would notice.
	if !sawRoleGrant {
		t.Error("no grant came back marked as coming from a role")
	}
}

// testInactiveRoleIsIgnored: deactivating a role is how access gets suspended, and it has
// to take effect in the query rather than relying on every caller to remember.
func testInactiveRoleIsIgnored(t *testing.T, e engine) {
	db := testDB(t, e)
	store := e.newStore(db)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action) VALUES ('invoices.create', 'invoices', 'create')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name, active) VALUES (1, 'suspended', 'Suspended', false)`, e.keyColumn),
		`INSERT INTO grantz_role_permissions (role_id, permission_key) VALUES (1, 'invoices.create')`,
		`INSERT INTO grantz_user_roles (user_id, role_id) VALUES (7, 1)`,
	)

	grants, err := store.LoadUserGrants(context.Background(), 7)
	if err != nil {
		t.Fatalf("LoadUserGrants: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("got %d grants from an inactive role, want 0", len(grants))
	}
}

// testFieldsAndScopeRoundTrip through the json columns and back.
func testFieldsAndScopeRoundTrip(t *testing.T, e engine) {
	db := testDB(t, e)
	store := e.newStore(db)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action, has_fields) VALUES
		   ('invoices.select', 'invoices', 'select', true)`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'viewer', 'Viewer')`, e.keyColumn),
		`INSERT INTO grantz_role_permissions (role_id, permission_key, fields) VALUES
		   (1, 'invoices.select', '{"allow":["id","total"]}')`,
		`INSERT INTO grantz_user_roles (user_id, role_id, scope) VALUES
		   (7, 1, '{"company_id":12}')`,
	)

	grants, err := store.LoadUserGrants(context.Background(), 7)
	if err != nil {
		t.Fatalf("LoadUserGrants: %v", err)
	}
	if len(grants) != 1 {
		t.Fatalf("got %d grants, want 1", len(grants))
	}

	g := grants[0]
	if len(g.Fields) != 2 || g.Fields[0] != "id" || g.Fields[1] != "total" {
		t.Errorf("fields = %v, want [id total]", g.Fields)
	}
	if g.Scope["company_id"] != float64(12) {
		t.Errorf("scope = %v, want company_id 12", g.Scope)
	}
}

// testSyncUpsertsAndReportsOrphans.
//
// The orphan half is the important one: a key the code no longer declares is REPORTED,
// never deleted. Deleting would cascade to grantz_role_permissions, so a rollback to an
// older binary would silently wipe an administrator's configuration.
func testSyncUpsertsAndReportsOrphans(t *testing.T, e engine) {
	db := testDB(t, e)
	store := e.newStore(db)
	ctx := context.Background()

	if _, err := store.SyncPermissions(ctx, []grantz.Permission{
		{Key: "invoices.create", Description: "first"},
		{Key: "invoices.cancel", Description: "cancel"},
	}); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	// Second run drops one key from the declaration and changes a description.
	orphans, err := store.SyncPermissions(ctx, []grantz.Permission{
		{Key: "invoices.create", Description: "updated"},
	})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if len(orphans) != 1 || orphans[0] != "invoices.cancel" {
		t.Fatalf("orphans = %v, want [invoices.cancel]", orphans)
	}

	var description string
	if err := db.QueryRowContext(t.Context(),
		fmt.Sprintf(`SELECT description FROM grantz_permissions WHERE %s = 'invoices.create'`, e.keyColumn),
	).Scan(&description); err != nil {
		t.Fatalf("read description: %v", err)
	}
	if description != "updated" {
		t.Errorf("description = %q, want updated", description)
	}

	var stillThere int
	if err := db.QueryRowContext(t.Context(),
		fmt.Sprintf(`SELECT count(*) FROM grantz_permissions WHERE %s = 'invoices.cancel'`, e.keyColumn),
	).Scan(&stillThere); err != nil {
		t.Fatalf("count orphan: %v", err)
	}
	if stillThere != 1 {
		t.Error("the orphaned permission was deleted; it must only be reported")
	}
}

// testKeysAndEffectsCompareByteForByte: the schema compares a key and an effect the way Go
// does, on every engine. Before v0.6.0 the MySQL tables took the server's default collation,
// which ignores case and accents: the rows refused here went in on MySQL and not on
// Postgres, and read back, a deny keyed "INVOICES.CANCEL" or spelled "DENY" lost to the
// role's allow. The trailing spaces are what utf8mb4_bin, which pads, would have let in.
func testKeysAndEffectsCompareByteForByte(t *testing.T, e engine) {
	db := testDB(t, e)
	store := e.newStore(db)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action) VALUES ('invoices.cancel', 'invoices', 'cancel')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'clerk', 'Clerk')`, e.keyColumn),
	)

	// One user per row, so a row is refused for its own spelling and never as a duplicate of
	// one accepted before it.
	for _, stmt := range []string{
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES (7, 'INVOICES.CANCEL', 'deny')`,
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES (8, 'invoices.cancél', 'deny')`,
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES (9, 'invoices.cancel ', 'deny')`,
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES (10, 'invoices.cancel', 'DENY')`,
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES (11, 'invoices.cancel', 'deny ')`,
		`INSERT INTO grantz_role_permissions (role_id, permission_key) VALUES (1, 'Invoices.Cancel')`,
	} {
		if _, err := db.ExecContext(t.Context(), stmt); err == nil {
			t.Errorf("the schema accepted a spelling Go would not match:\n%s", stmt)
		}
	}

	// A key that differs only in case is another key, as it is in Go: Sync stores both, and
	// a role key in another case is another role.
	if _, err := store.SyncPermissions(t.Context(), []grantz.Permission{
		{Key: "invoices.cancel"},
		{Key: "Invoices.cancel"},
	}); err != nil {
		t.Fatalf("sync two keys that differ in case: %v", err)
	}
	var keys int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM grantz_permissions`).Scan(&keys); err != nil {
		t.Fatalf("count permissions: %v", err)
	}
	if keys != 2 {
		t.Errorf("the catalogue holds %d keys after syncing two that differ in case, want 2", keys)
	}
	if _, err := db.ExecContext(t.Context(),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (2, 'CLERK', 'Clerk again')`, e.keyColumn),
	); err != nil {
		t.Errorf("a role key that differs only in case was refused as a duplicate: %v", err)
	}
}

// testCaseInsensitiveOlderSchemaStillDenies: a MySQL database built from an earlier schema
// file keeps the server's default collation, utf8mb4_0900_ai_ci on MySQL 8.0, and re-running
// the new file does not change it. The store must still deny there: it returns the
// catalogue's key, so a deny keyed in another case is found, and it refuses an effect other
// than allow or deny, so a deny spelled "DENY" is an error instead of a skipped row.
func testCaseInsensitiveOlderSchemaStillDenies(t *testing.T, e engine) {
	if e.collation == "" {
		t.Skip("the schema files name no collation for this engine: it compares text byte for byte")
	}

	shipped := readSchema(t, e.schema)
	older := strings.ReplaceAll(shipped, e.collation, " COLLATE=utf8mb4_0900_ai_ci")
	if older == shipped {
		t.Fatalf("%s does not declare%s", e.schema, e.collation)
	}
	db := schemaTextDB(t, e, e.schema+" with the server's default collation", older)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action) VALUES ('invoices.cancel', 'invoices', 'cancel')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'clerk', 'Clerk')`, e.keyColumn),
		`INSERT INTO grantz_role_permissions (role_id, permission_key) VALUES (1, 'invoices.cancel')`,
		`INSERT INTO grantz_user_roles (user_id, role_id) VALUES (7, 1), (8, 1)`,
		`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES
		   (7, 'INVOICES.CANCEL', 'deny'),
		   (8, 'invoices.cancel', 'DENY')`,
	)

	authz, err := grantz.New(grantz.Config{Store: e.newStore(db)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if allowed, err := authz.Can(t.Context(), 7, "invoices.cancel"); err != nil || allowed {
		t.Errorf("a deny keyed INVOICES.CANCEL: allowed=%v err=%v; want denied, no error", allowed, err)
	}
	if allowed, err := authz.Can(t.Context(), 8, "invoices.cancel"); err == nil || allowed {
		t.Errorf("a deny spelled DENY: allowed=%v err=%v; want denied with an error", allowed, err)
	}
}

// testUUIDUserID is the reason the kit's user id is a type parameter.
//
// It runs the same query as every other test here, against the uuid schema, once with
// github.com/google/uuid (a driver.Valuer) and once with the standard library's uuid.UUID
// (Go 1.27, no Valuer). The id is matched against a uuid column on Postgres and a char(36)
// one on MySQL, and the grants resolve exactly as they do for a bigint project. Without
// this, "uuid works" would be a claim in the README rather than a fact.
//
// The seeds bind the text form, so what is under test is the store's own binding.
func testUUIDUserID[T interface {
	comparable
	String() string
}](t *testing.T, e engine, newStore func(*sql.DB) *sqlstore.StoreOf[T], clerk, stranger T) {
	db := uuidTestDB(t, e)
	store := newStore(db)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action) VALUES
		   ('invoices.create', 'invoices', 'create'),
		   ('invoices.cancel', 'invoices', 'cancel')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'clerk', 'Clerk')`, e.keyColumn),
		`INSERT INTO grantz_role_permissions (role_id, permission_key) VALUES
		   (1, 'invoices.create'),
		   (1, 'invoices.cancel')`,
	)
	if _, err := db.ExecContext(t.Context(),
		fmt.Sprintf(`INSERT INTO grantz_user_roles (user_id, role_id) VALUES (%s, 1)`, e.placeholder(1)),
		clerk.String(),
	); err != nil {
		t.Fatalf("seed user role: %v", err)
	}
	if _, err := db.ExecContext(t.Context(),
		fmt.Sprintf(`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES (%s, 'invoices.cancel', 'deny')`, e.placeholder(1)),
		clerk.String(),
	); err != nil {
		t.Fatalf("seed exception: %v", err)
	}

	grants, err := store.LoadUserGrants(context.Background(), clerk)
	if err != nil {
		t.Fatalf("LoadUserGrants: %v", err)
	}
	if len(grants) != 3 {
		t.Fatalf("got %d grants, want 3 (2 from the role, 1 exception)", len(grants))
	}

	// And the whole way through the authorizer, so the deny still wins for a uuid user.
	authz, err := grantz.NewOf(grantz.ConfigOf[T]{Store: store})
	if err != nil {
		t.Fatalf("NewOf: %v", err)
	}
	ctx := context.Background()
	if allowed, err := authz.Can(ctx, clerk, "invoices.create"); err != nil || !allowed {
		t.Fatalf("invoices.create: allowed=%v err=%v", allowed, err)
	}
	if allowed, err := authz.Can(ctx, clerk, "invoices.cancel"); err != nil || allowed {
		t.Fatalf("the user-level deny did not win: allowed=%v err=%v", allowed, err)
	}
	if allowed, err := authz.Can(ctx, stranger, "invoices.create"); err != nil || allowed {
		t.Fatalf("an unrelated uuid was allowed: allowed=%v err=%v", allowed, err)
	}
}

// testUUIDUserIDMatchesInEitherCase: a uuid is one user however its hex digits are cased.
// Postgres compares the uuid type; MySQL holds char(36) under a collation that ignores case.
// The store binds lower case, so a deny written by hand with an upper-case uuid (uuidgen
// prints one) must still beat the role the application wrote. The role's other key is the
// control: it proves the lower-case row was found at all.
func testUUIDUserIDMatchesInEitherCase(t *testing.T, e engine) {
	db := uuidTestDB(t, e)
	id := uuid.MustParse("3f2a9c10-0000-4000-8000-000000000001")

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_permissions (%s, resource, action) VALUES
		   ('invoices.create', 'invoices', 'create'),
		   ('invoices.cancel', 'invoices', 'cancel')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'clerk', 'Clerk')`, e.keyColumn),
		`INSERT INTO grantz_role_permissions (role_id, permission_key) VALUES
		   (1, 'invoices.create'),
		   (1, 'invoices.cancel')`,
		fmt.Sprintf(`INSERT INTO grantz_user_roles (user_id, role_id) VALUES ('%s', 1)`, strings.ToLower(id.String())),
		fmt.Sprintf(`INSERT INTO grantz_user_permissions (user_id, permission_key, effect) VALUES ('%s', 'invoices.cancel', 'deny')`,
			strings.ToUpper(id.String())),
	)

	authz, err := grantz.NewOf(grantz.ConfigOf[uuid.UUID]{Store: e.newUUIDStore(db)})
	if err != nil {
		t.Fatalf("NewOf: %v", err)
	}
	if allowed, err := authz.Can(t.Context(), id, "invoices.create"); err != nil || !allowed {
		t.Fatalf("the role written in lower case: allowed=%v err=%v; want allowed", allowed, err)
	}
	if allowed, err := authz.Can(t.Context(), id, "invoices.cancel"); err != nil || allowed {
		t.Errorf("a deny written with the upper-case uuid: allowed=%v err=%v; want denied", allowed, err)
	}
}

// testRoleIDIsGenerated: a role inserted without an id gets one. The other tests insert
// fixed ids, which the identity column must also accept, as the serial it replaced did.
func testRoleIDIsGenerated(t *testing.T, e engine) {
	db := testDB(t, e)

	seed(t, db,
		fmt.Sprintf(`INSERT INTO grantz_roles (%s, name) VALUES ('first', 'First')`, e.keyColumn),
		fmt.Sprintf(`INSERT INTO grantz_roles (%s, name) VALUES ('second', 'Second')`, e.keyColumn),
	)

	var first, second int64
	for key, id := range map[string]*int64{"first": &first, "second": &second} {
		if err := db.QueryRowContext(t.Context(),
			fmt.Sprintf(`SELECT id FROM grantz_roles WHERE %s = %s`, e.keyColumn, e.placeholder(1)), key,
		).Scan(id); err != nil {
			t.Fatalf("read id of %s: %v", key, err)
		}
	}
	if first <= 0 || second <= 0 || first == second {
		t.Fatalf("generated ids are %d and %d, want two distinct positive ids", first, second)
	}
}

// testGeneratedRoleIDAfterAFixedIDSeed: a seed that fixes role ids runs what the roles
// comment in the schema file says to run after it, and the next role created without an id
// gets a new one. On Postgres that is the setval line, without which the identity hands out
// the seeded id again. The MySQL file names nothing, because AUTO_INCREMENT moves past an
// explicit id by itself. The statement is read from the file, so the comment is under test.
func testGeneratedRoleIDAfterAFixedIDSeed(t *testing.T, e engine) {
	db := testDB(t, e)

	seed(t, db, fmt.Sprintf(`INSERT INTO grantz_roles (id, %s, name) VALUES (1, 'seeded', 'Seeded')`, e.keyColumn))
	if stmt := documentedSetval(t, e.schema); stmt != "" {
		seed(t, db, stmt)
	}
	seed(t, db, fmt.Sprintf(`INSERT INTO grantz_roles (%s, name) VALUES ('created', 'Created')`, e.keyColumn))

	var id int64
	if err := db.QueryRowContext(t.Context(),
		fmt.Sprintf(`SELECT id FROM grantz_roles WHERE %s = 'created'`, e.keyColumn),
	).Scan(&id); err != nil {
		t.Fatalf("read the generated id: %v", err)
	}
	if id <= 1 {
		t.Fatalf("the role created after the seed got id %d, want one past the seeded 1", id)
	}
}

// documentedSetval returns the setval statement a schema file's comments give for a seed
// that fixes role ids, or "" when the file gives none.
func documentedSetval(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "--"))
		if strings.HasPrefix(text, "SELECT setval(") {
			return strings.TrimSuffix(text, ";")
		}
	}
	return ""
}

// testCreatedAtIsUTC writes a row from a session whose time zone is not UTC and reads the
// default back. The column must hold the instant, not the session's wall clock: a
// timestamp without a zone (Postgres) or a CURRENT_TIMESTAMP default (MySQL) is five
// hours off here, and in production it is off by whatever the server is configured to.
func testCreatedAtIsUTC(t *testing.T, e engine) {
	db := testDB(t, e)
	ctx := context.Background()

	// One connection, because the session zone belongs to it and the pool would hand the
	// insert to another.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, e.setSessionZone); err != nil {
		t.Fatalf("set session zone: %v", err)
	}
	if _, err := conn.ExecContext(ctx,
		fmt.Sprintf(`INSERT INTO grantz_roles (%s, name) VALUES ('zoned', 'Zoned')`, e.keyColumn),
	); err != nil {
		t.Fatalf("insert: %v", err)
	}

	var text string
	if err := conn.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM grantz_roles WHERE %s = 'zoned'`, fmt.Sprintf(e.timeText, "created_at"), e.keyColumn),
	).Scan(&text); err != nil {
		t.Fatalf("read created_at: %v", err)
	}

	created := parseUTC(t, text)
	if drift := time.Since(created); drift < -2*time.Minute || drift > 2*time.Minute {
		t.Fatalf("created_at is %s, %s away from now; the default is not UTC", created, drift.Round(time.Minute))
	}
}

// testRefusesADatabaseWithOtherTables: schemaDB is all that stands between applySchema's
// DROP TABLE and a real database. A table the suite did not create has to be named, and the
// suite's own tables never are.
func testRefusesADatabaseWithOtherTables(t *testing.T, e engine) {
	db := testDB(t, e)
	const probe = "suite_guard_probe"

	// Registered after schemaDB's Close, so it runs first. t.Context is done by then.
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+probe); err != nil {
			t.Errorf("drop %s: %v", probe, err)
		}
	})

	seed(t, db, "CREATE TABLE "+probe+" (id int)")
	foreign, err := foreignTables(t.Context(), db, e)
	if err != nil {
		t.Fatalf("foreignTables: %v", err)
	}
	if len(foreign) != 1 || foreign[0] != probe {
		t.Fatalf("foreign tables = %v, want [%s]", foreign, probe)
	}

	seed(t, db, "DROP TABLE "+probe)
	foreign, err = foreignTables(t.Context(), db, e)
	if err != nil {
		t.Fatalf("foreignTables after the drop: %v", err)
	}
	if len(foreign) != 0 {
		t.Fatalf("foreign tables = %v with only the grantz tables left, want none", foreign)
	}
}

// parseUTC reads the text of a time column. Postgres prints a timestamptz with its offset
// in the session's zone. MySQL prints a datetime with none, and the schema writes it as UTC,
// so text without an offset is read as UTC. That also exposes a Postgres timestamp without
// a zone: its text is the session's wall clock.
func parseUTC(t *testing.T, text string) time.Time {
	t.Helper()

	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02 15:04:05.999999999",
	} {
		if parsed, err := time.ParseInLocation(layout, text, time.UTC); err == nil {
			return parsed
		}
	}
	t.Fatalf("created_at reads %q, a time this suite cannot parse", text)
	return time.Time{}
}
