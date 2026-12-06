# grantz

A permission kit for Go services, published as `github.com/mstgnz/grantz`. The unit of
authorization is a business verb (`invoices.cancel`); roles hold verbs, users hold roles, and
a per-user allow or deny adjusts one verb without cloning a role. Projects import it, so a
change here ships into every service that pins the next tag. It must never grant what it
cannot prove: no grant, or an error while resolving grants, is a denial.

The global rules (`~/.claude/CLAUDE.md`) apply on top of this file; a conflict goes to the
owner, and the global rule holds until then (global CLAUDE.md §8). This file follows the
project kit (`~/.claude/project-kit/`); its version is in `.claude/project-kit`. As a library
it is exempt from the documentation standard: `README.md` is the user documentation.

## Where things are

- The agent index: [.claude/AGENT_REGISTRY.md](.claude/AGENT_REGISTRY.md).
- The package is the module root: `grantz.go`, `permission.go`, `cache.go`, `middleware.go`,
  `store.go`. The `database/sql` store is `sqlstore/`, its per-engine SQL in
  `sqlstore/dialect.go`.
- Schemas: `migrations/001_init_<engine>[_uuid].sql`, four files, one per engine and user id
  type. A project copies one into its own migrations.
- The SQL suite: `sqlstore/integration/`, its own module, run against real Postgres (through
  lib/pq and pgx) and MySQL.

## Invariants

- The published module requires nothing. Drivers live only in `sqlstore/integration`;
  `make deps-check` fails on any `require` in the root `go.mod`, and on a `go.mod` the
  `Makefile` does not name.
- Fail closed: absence of a grant and a store error are denials (`TestAbsenceIsDenial`,
  `TestStoreErrorIsNotAnAllow`); a malformed field restriction is an error, never
  "unrestricted" (`TestDecodeFields`); an effect other than `allow` is a deny
  (`TestUnknownEffectIsADeny`), and the SQL store refuses one (`TestDecodeEffect`).
- A deny beats any allow, whatever granted it (`TestDenyBeatsAllow`), in whatever spelling
  the database matched: the store returns the catalogue's key
  (`TestGrantKeysComeFromTheCatalogue`), and every MySQL table compares strings byte for
  byte except the uuid `user_id` columns, which compare without case as a Postgres uuid
  does (`TestMySQLTablesCompareStringsByteForByte`; suite `KeysAndEffectsCompareByteForByte`,
  `CaseInsensitiveOlderSchemaStillDenies`, `UUIDUserIDMatchesInEitherCase`).
- `Validate`, run by `Sync`, holds every catalogue value to its MySQL column length on both
  engines (`TestPermissionLimitsMatchTheMySQLSchema`) and refuses a key with space around
  it, as `Can` does (`TestMalformedKeyIsRejected`).
- `Sync` reports orphaned permission keys and never deletes them.
- The int64 names (`Authorizer`, `Config`, `Store`, `New`, `sqlstore.New`, ...) are aliases
  of the `int64` instantiation and stay aliases (`TestInt64APIIsTheAliasNotAFork`).
- The unqualified constructors stay Postgres (`TestConstructorsPickTheirDialect`).
- The four schema files define the same tables and columns in the same order; only the
  user id columns differ (`migrations_test.go`). Column names and order are the store's
  contract.
- Engines: Postgres and MySQL 8.0.19 or later. Another engine waits for a project that runs
  it.
- The `go` line in both `go.mod` files, CI's `setup-go` and the compose demo image carry the
  same Go release and move together.
- Coverage over every non-main package of the root module (the `Makefile` derives the
  list), unit tests and the SQL suite merged, never falls under `.coverage-floor`, and the
  floor never lowers (CI checks both).
- golangci-lint and govulncheck run at the versions pinned in the `Makefile`, through
  `go run`, so neither enters `go.mod`: `make deps-check` fails on a tool directive or a
  tool require in either `go.mod`. govulncheck scans the SQL suite as its test binary
  (`-mode binary`): source mode does not see the drivers its test files import.
- The SQL suite refuses a database that holds any table not named `grantz_*`
  (`RefusesADatabaseWithOtherTables`). The Makefile DSNs take no value from the environment
  and are never echoed, because the suite drops tables and a DSN can carry a password
  (`make dsn-check`, part of `make check`).

## Commands

- Check before every commit: `make db-up`, then `make check` (gofmt, vet, golangci-lint, the
  dependency and DSN checks, and the coverage floor over the unit tests plus the SQL suite
  on both engines). `make vuln` runs govulncheck; `make ci` starts the databases and runs both, in
  that order.
- The SQL suite alone: `make test-integration`; one engine with `make test-postgres` or
  `make test-mysql`. DSNs are overridable on the make command line, see `Makefile`.
- Unit coverage in a browser, no database: `make cover-html`. The demo server: `make demo`.

## Status

Pre-1.0; each release is a git tag. After a tag, `sqlstore/integration/go.mod` is pointed at
it in its own commit.
