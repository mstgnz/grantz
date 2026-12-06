# grantz

[![CI](https://github.com/mstgnz/grantz/actions/workflows/ci.yml/badge.svg)](https://github.com/mstgnz/grantz/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/mstgnz/grantz.svg)](https://pkg.go.dev/github.com/mstgnz/grantz)
[![Go Report Card](https://goreportcard.com/badge/github.com/mstgnz/grantz)](https://goreportcard.com/report/github.com/mstgnz/grantz)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Role-based authorization (RBAC) for Go services, keyed on **business verbs** rather than
tables. Permissions, roles, per-user allow/deny, multi-tenant scopes and field-level
restrictions, on Postgres or MySQL, with zero dependencies.

```go
if err := authz.RequireCtx(ctx, "invoices.cancel"); err != nil {
    return forbidden(err)
}
```

**Zero dependencies.** `go.mod` requires nothing, which matters more than it sounds: a
require line in a library is forced onto every consumer through minimal version
selection, so even a test-only driver would silently upgrade the driver of a project that
already used one. The integration tests that need a database live in their own module for
exactly that reason.

Your database sits behind a two-method interface, so GORM, sqlx and raw `database/sql`
projects all fit without the library knowing which one you use. Postgres and MySQL stores
come with it; anything else is one file you write.

```bash
go get github.com/mstgnz/grantz
```

It needs Go 1.27 or later.

## Why verbs, not tables

A table-level grant cannot express a business rule. "May cancel an invoice" and "may
update the invoices table" are different permissions: the second also covers the
accounting integration writing a number back, a status correction, and a migration. Once
authorization is expressed in table terms you no longer know what you allowed.

The exception is a platform whose data model the customer defines (Salesforce, Airtable,
Hasura). Those have no choice but to grant per table and per column, because they cannot
know the verbs in advance. An application that knows its own domain can do better.

Field-level restrictions still exist here, as an **optional** narrowing of a verb you
already hold. The schema carries them from day one; use them when a permission needs them
and ignore them otherwise.

## grantz or Casbin

[Casbin](https://github.com/casbin/casbin) is the established authorization library in Go,
and for several needs it is the better fit. Both let a deny override an allow. Both
support multi-tenant role assignment: Casbin through domains, grantz through a scope on
the assignment that your code compares. Beyond that:

| You need                                                               | Use    |
| ---------------------------------------------------------------------- | ------ |
| A policy language: ABAC rules, rule priorities, a model file you edit  | Casbin |
| Role hierarchy, one role inheriting another                            | Casbin |
| One policy set enforced from Go, Java, Node and other languages        | Casbin |
| The permission catalogue declared in Go code and synced at startup     | grantz |
| Five plain SQL tables you can query and join, not generic rule rows    | grantz |
| A field allow-list returned with the decision                          | grantz |
| Nothing added to your `go.mod`                                         | grantz |

If your application knows its own verbs and wants RBAC with per-user exceptions, grantz is
the smaller thing to adopt. If a rule depends on attributes, conditions or priorities, use
Casbin.

## Model

RBAC, with the two additions that plain RBAC handles badly:

| Piece                      | What it solves                                           |
| -------------------------- | -------------------------------------------------------- |
| roles → permissions        | the base model                                           |
| per-user allow/deny        | role explosion: one person needing slightly more or less |
| scope on a role assignment | multi-tenancy, without a role per tenant                 |
| field allow-list           | "sees the invoice but not the amounts"                   |

Not ABAC: nothing is computed from attributes at decision time. A `conditions jsonb`
column sits unused in the schema so adding attribute rules later is a code change rather
than a migration.

Precedence is fixed and not configurable:

1. any **deny** wins, whatever granted it, and so does any effect other than `allow`
2. otherwise any **allow** grants
3. otherwise **denied**: absence of a grant is a denial, never a default-open

## Quick start

Run the migration for your engine: `migrations/001_init_postgres.sql` on Postgres,
`migrations/001_init_mysql.sql` on MySQL 8.0.19 or later. Every table is prefixed
`grantz_`, so it drops into a database that already has its own `users`, `roles` or
`permissions` without colliding.

The library does not own users: `user_id` carries no foreign key, because where users
live is your decision. It does not own the TYPE of a user id either. The default schema
declares it `bigint`; if your users are uuids, run the `_uuid` variant instead. The
variants differ only in those two columns, and a test fails if they ever drift apart in
anything else.

Declare the catalogue in code, not in the database. A typo then fails at startup instead
of becoming a permission nobody holds, and a new capability shows up in code review.

```go
var Permissions = []grantz.Permission{
    {Key: "invoices.select", Description: "List invoices", HasFields: true},
    {Key: "invoices.create", Description: "Issue an invoice"},
    {Key: "invoices.cancel", Description: "Cancel an issued invoice"},
}
```

`Sync` refuses a catalogue that would not fit MySQL's columns, on either engine, so a
catalogue that syncs on one engine syncs on the other. In characters: a key of at most 150,
its resource (before the dot) 100, its action 50, a description 500. A key with space
around it is refused too, by `Sync` and by `Can`: trimming it would match a key you did not
write.

Wire it once:

```go
sqlDB, _ := gormDB.DB() // or your *sql.DB directly

authz, err := grantz.New(grantz.Config{
    Store:    sqlstore.New(sqlDB), // sqlstore.NewMySQL(sqlDB) on MySQL
    UserID:   func(ctx context.Context) (int64, bool) {
        u, ok := ctx.Value(userKey).(*User)
        if !ok { return 0, false }
        return u.ID, true
    },
    CacheTTL: time.Minute,
    Superuser: func(ctx context.Context, id int64) bool { return isAdmin(ctx) },
})

orphans, err := authz.Sync(ctx, Permissions)
```

`orphans` are keys the database still carries but the code no longer declares. They are
reported, never deleted: a rollback to an older binary would otherwise cascade away the
role mappings an administrator configured.

Then ask, in a handler:

```go
if err := authz.RequireCtx(ctx, "invoices.cancel"); err != nil {
    // errors.Is(err, grantz.ErrDenied)  -> 403
    // errors.Is(err, grantz.ErrNoUser)  -> 401
    return respond(err)
}
```

Or as middleware. Plain `net/http`, so chi takes it directly:

```go
r.With(authz.Middleware("invoices.cancel", writeError)).
  Post("/invoices/{id}/cancel", handler)
```

Two runnable examples are in [`examples/`](examples): `basic` shows the decision rules
with no database, `httpserver` shows the middleware and the `/me/permissions` pattern.

```bash
go run ./examples/basic
go run ./examples/httpserver     # or: make demo, which runs it in a container on :8090
```

## Engines

`sqlstore` speaks Postgres and MySQL 8.0.19 or later. The unqualified constructors stay
Postgres, which is what they meant before there was a second engine, so an existing
project keeps compiling and keeps talking to the same database.

| Engine   | Store                                                 | Schema                             |
| -------- | ----------------------------------------------------- | ---------------------------------- |
| Postgres | `sqlstore.New(db)`, `sqlstore.NewOf[T](db)`           | `migrations/001_init_postgres.sql` |
| MySQL    | `sqlstore.NewMySQL(db)`, `sqlstore.NewMySQLOf[T](db)` | `migrations/001_init_mysql.sql`    |

Both return the same `Store`. What differs is four mechanical things, all in one file:
the placeholder syntax, the upsert, a cast on a NULL column, and quoting `key`, which
MySQL reserves. Everything else, including the fail-closed decoding of a malformed field
restriction, is the same code.

The MySQL floor is 8.0.19 because of the upsert. The older `VALUES(col)` form would reach
5.7 and MariaDB, and it is deprecated on its way out of MySQL; a permission catalogue is
the last place to want a statement that starts warning and then stops parsing.

MySQL's default collation compares strings without case or accents, so the MySQL schema
names `utf8mb4_0900_bin` on every table: a permission key and an effect compare byte for
byte, as Postgres compares text and as the Go code compares keys. The store also returns
each key as the catalogue spells it and refuses an effect other than `allow` or `deny`, so
on a database built before v0.6.0 a deny stored in another spelling still applies.

The integration suite is written once and run against both engines, Postgres through both
lib/pq and pgx, so a behaviour that holds on one and not the other fails here rather than
in your project.

## User ids that are not int64

The user id is a type parameter. `int64` is the default and reads with no parameter at
all: `grantz.Config`, `grantz.New`, `grantz.Authorizer`, `sqlstore.New`. Those names are
aliases for the `int64` instantiation, not wrappers around it, so a project written
before the kit was generic keeps compiling untouched.

Anything else uses the `Of` forms:

```go
authz, err := grantz.NewOf(grantz.ConfigOf[uuid.UUID]{
    Store:  sqlstore.NewOf[uuid.UUID](sqlDB), // sqlstore.NewMySQLOf[uuid.UUID] on MySQL
    UserID: func(ctx context.Context) (uuid.UUID, bool) { ... },
})

authz.Can(ctx, someUUID, "invoices.cancel")
```

Run `migrations/001_init_postgres_uuid.sql` for that, or `migrations/001_init_mysql_uuid.sql` on
MySQL, and pair it with the matching schema: the kit passes your id to the driver as a
query argument, so the Go type and the column type have to agree. The MySQL variant uses
`char(36)`, because a uuid reaches the driver in its text form, and compares it without
case: `3F2A...` and `3f2a...` are one user, as in a Postgres `uuid` column.

Both uuid types work. `github.com/google/uuid` hands the driver its text through
`driver.Valuer`. The standard library's `uuid.UUID` (Go 1.27) has no `Value` method, so
the store sends its `String()` itself. Any other id type goes to the driver unchanged and
the driver decides: pgx takes a `[16]byte` as a uuid, lib/pq and go-sql-driver/mysql
refuse it, and a refusal is a denial. Your own writes to `grantz_user_roles` on MySQL pass
`id.String()` for the standard library's type, because go-sql-driver/mysql refuses it as
an argument.

The constraint is `comparable`, because the cache keys on the id. `int64`, `string` and
either `uuid.UUID` (both are `[16]byte`) qualify. A `[]byte` id does not: wrap it in an
array type first, and give that type a `Value` method unless your driver is pgx.

## Field restrictions

```go
fields, err := authz.Fields(ctx, userID, "invoices.select")
// nil        → every field, no restriction
// ["id","x"] → only these
// ErrDenied  → the user does not hold the permission at all
```

`nil` and an empty list are not the same, and the difference matters: `nil` means
unrestricted, an empty list would mean "may act, on nothing". `Fields` returns
`ErrDenied` rather than an empty list for a permission the user lacks, so a denial can
never be mistaken for an unrestricted result.

Restrictions are **allow-lists**. A column added to the table later stays hidden until
someone exposes it deliberately; with a deny-list it would leak the moment it was added.
`{"allow": ["*"]}` is the explicit "all fields" form.

Two roles granting the same permission **union** their field lists, and an unrestricted
grant beats a restricted one. Adding a role should never take access away.

## Scopes

```go
scopes, err := authz.Scopes(ctx, userID, "invoices.select")
// [{"company_id": 12}]
```

Scopes come back untouched and are never interpreted. Whether a record falls inside a
scope is domain knowledge, and putting that comparison in the library is how a permission
kit turns into a query builder. Several scopes come back separately because whether they
union or intersect depends on what they mean.

**One role assignment carries one scope.** `grantz_user_roles` is keyed on
`(user_id, role_id)`, so the same role cannot be granted twice to the same person with
two different scopes. A user who is a `project_writer` on two projects is one row whose
scope names both:

```json
{ "project_ids": [1, 2] }
```

The kit does not read the map, so the shape is yours. The suggested convention is a
plural key holding a list, because a scope that starts as `{"company_id": 12}` is the one
that later has to describe two companies, and a singular key leaves nowhere to put the
second. Whatever you pick, the code that compares a record against the scope is the same
code that wrote it.

**An unscoped grant clears the scopes.** Hold a role over everything and a role over one
company, and `Scopes` returns `nil`, not `[{"company_id": 12}]`. The caller reads that
list as the whole of the user's access, so returning only the narrow scope would turn a
second role into a restriction. Same rule as field lists: adding a role never takes
access away. A scope written as `{}` narrows by no key and counts as unscoped too.

## Feeding a UI

```go
keys, err := authz.UserPermissionsCtx(ctx)  // ["invoices.create", "invoices.select"]
```

Expose this as `GET /me/permissions`, let the client fetch it once after login and draw
its menus and buttons from it. Because both sides read the same rows, a hidden button and
a refusing endpoint cannot drift apart.

It is a convenience, never an authority. Every endpoint still checks for itself; the list
only decides what gets drawn.

## What this does not do

- **Record-level checks.** "May cancel invoices" is answered here; "may cancel THIS
  invoice" needs the row, so it belongs in your service after the row is read. Middleware
  runs before that and cannot do it.
- **Own your users.** You pass a user id.
- **Talk to a specific database.** Everything goes through `Store`.
- **Menus and screens.** A menu row should point at a permission key; the navigation
  structure is your UI's business.
- **Cross-instance cache invalidation.** The default cache is per-process, so an
  invalidation on one instance does not reach the others. Put Redis behind the `Cache`
  interface, or keep the TTL short.

## Your own Store

Two methods:

```go
type StoreOf[T comparable] interface {
    LoadUserGrants(ctx context.Context, userID T) ([]Grant, error)
    SyncPermissions(ctx context.Context, perms []Permission) (orphans []string, err error)
}
```

`LoadUserGrants` must return denials as well as allowances. Filtering them out quietly
breaks deny precedence, and the symptom is that revoking one person's access does
nothing. Return each key as the catalogue spells it, because the authorizer compares keys
exactly, and an `Effect` of exactly `allow` or `deny`: any other value counts as a deny.

[`sqlstore`](sqlstore) implements both shipped engines and is about 250 lines, most of it
comments; a third engine is a file that size, not a fork.

## Failure modes it is built against

- A store error resolves to **denied**, never allowed. A database blip must not open
  every endpoint at once.
- A malformed key (`invoices`, `a.b.c`, `" invoices.cancel"`) is an **error**, not a
  permission nobody holds. The second kind of failure is indistinguishable from a missing
  grant and takes hours to find.
- An unparseable field restriction is an **error**, not "unrestricted". A malformed
  restriction that reads as no restriction is how data gets exposed.
- An effect other than `allow` is a **deny**, and from the SQL store an **error**: a deny
  spelled `DENY` must not be skipped as unknown while the role's allow stands.
- A catalogue value longer than its MySQL column fails `Sync` at startup on **both**
  engines, not at the first sync on MySQL.
- No user in context returns `ErrNoUser`, distinct from `ErrDenied`, so the caller can
  answer 401 rather than 403.
- Deny precedence does not depend on the order rows come back in, because SQL makes no
  such promise.

Each of those has a test named after it.

## Tests

```bash
make test              # unit tests, no database needed

make db-up             # Postgres and MySQL, on ports 5433 and 3307
make check             # CI's main gate: gofmt, vet, golangci-lint, dependency and DSN checks,
                       # and coverage over the unit tests plus the SQL suite, held to .coverage-floor
make vuln              # govulncheck, the SQL suite's drivers included
make test-integration  # the SQL suite alone, against both
make test-postgres     # or one engine: Postgres through lib/pq and pgx,
make test-mysql        # or MySQL
make db-down
```

golangci-lint and govulncheck run at the versions pinned in the Makefile, through
`go run`, so you need nothing installed and neither tool reaches `go.mod`. Coverage counts
every library package (the examples aside) with the unit and integration profiles merged;
the floor only ever rises, and CI fails a change that lowers it.

`make help` lists the rest. Nothing needs make; it is a thin wrapper so that what CI runs
and what you run cannot drift, and the pipeline calls the same targets. Without it:

```bash
go test ./...

docker compose up -d
cd sqlstore/integration
GRANTZ_TEST_DSN="postgres://grantz:grantz@localhost:5433/grantz?sslmode=disable" \
GRANTZ_TEST_MYSQL_DSN="grantz:grantz@tcp(localhost:3307)/grantz" \
  go test -tags=integration ./...
```

Each engine skips when its own DSN is unset, so running one container is fine. Point the
DSNs only at throwaway databases: the suite drops and recreates the grantz tables, and it
refuses a database that holds any other table. The Makefile takes them from its command
line only, never from your environment, and prints them in no command; `make dsn-check`
holds both.

The SQL suite is a separate module under `sqlstore/integration`, so the drivers it needs
never reach this module's `go.mod` and therefore never reach yours. CI enforces that with
a `go list -m all` check on every push.

## Schema

Five tables, all prefixed. Four schema files, one per engine and id type; run exactly
one, never two.

| File                                    | Engine   | `user_id`  |
| --------------------------------------- | -------- | ---------- |
| `migrations/001_init_postgres.sql`      | Postgres | `bigint`   |
| `migrations/001_init_postgres_uuid.sql` | Postgres | `uuid`     |
| `migrations/001_init_mysql.sql`         | MySQL    | `bigint`   |
| `migrations/001_init_mysql_uuid.sql`    | MySQL    | `char(36)` |

They define the same five tables with the same columns in the same order, and a test
fails if they drift apart in anything but the user id columns.

**Changed in v0.5.0.** On Postgres, time is `timestamptz`, strings are `text` and
`grantz_roles.id` is an identity column. On MySQL, `created_at` defaults to
`UTC_TIMESTAMP()`, because `CURRENT_TIMESTAMP` is the session's local time. Every foreign
key column has an index now. Three indexes are gone: one no query used, and two that
repeated the primary key's leading column. Column names and
order did not change, so the store reads a database built from an earlier file exactly as
before. Nothing here migrates that database: each file's header lists the changes and
what a re-run does, and a project that wants the new shape writes its own migration.

**Changed in v0.6.0.** Every MySQL table names `COLLATE=utf8mb4_0900_bin`. Under the
server default, `utf8mb4_0900_ai_ci`, the schema took a deny spelled `DENY` or keyed
`INVOICES.CANCEL`, and the store then ignored it, so the role's allow won on MySQL only.
The uuid `user_id` columns are the exception and compare without case. A database built
from an earlier file keeps its collation, and the store still applies such a deny there.
Before converting it, run the read-only checks in `001_init_mysql.sql`'s header: a
converted table no longer matches a row spelled another way.

| Table                     | Holds                                           |
| ------------------------- | ----------------------------------------------- |
| `grantz_permissions`      | the catalogue, written by `Sync` from your code |
| `grantz_roles`            | roles                                           |
| `grantz_role_permissions` | role → permission, with the optional field list |
| `grantz_user_roles`       | user → role, with the optional scope            |
| `grantz_user_permissions` | per-user allow/deny exception                   |

Do not expose these through a generic CRUD layer. A user who can edit their own
permissions is not authorized.

## License

MIT
