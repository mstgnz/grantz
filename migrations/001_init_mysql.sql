-- grantz: authorization schema, MySQL, bigint user ids.
--
-- Four schema files ship with the kit, one per engine and user id type. Run exactly
-- ONE of them, never two: they define the same tables and would collide.
--
--   001_init_postgres.sql        Postgres,      bigint user ids
--   001_init_postgres_uuid.sql   Postgres,      uuid user ids
--   001_init_mysql.sql           MySQL 8.0.19+, bigint user ids   <- this file
--   001_init_mysql_uuid.sql      MySQL 8.0.19+, char(36) user ids
--
-- The four define the same five tables with the same columns in the same order. A
-- test in this repository fails if they drift apart in anything but the type of the
-- user id, because a column added to one and forgotten in another would only ever
-- surface as a runtime SQL error, in whichever project happened to run that file.
--
-- Pair it with sqlstore.NewMySQL(db) and grantz.New(...). MySQL 8.0.19 is the floor, for
-- the row-alias upsert the store's Sync uses.
--
-- Every table is prefixed so the kit can be dropped into a database that already has
-- its own users, roles or permissions tables without colliding.
--
-- The kit deliberately does NOT own users. grantz_user_roles.user_id is a plain bigint
-- with no foreign key, because the host application decides what a user is and where it
-- lives. Add the FK yourself if your users table can support it.
--
-- Changed in v0.5.0. Every table here is IF NOT EXISTS, so re-running this file changes
-- nothing in a database built from an earlier version. The store's queries are the same
-- on both shapes; a project that wants the new one writes its own migration:
--
--   * created_at defaults to UTC_TIMESTAMP() instead of CURRENT_TIMESTAMP, which is the
--     session's local time. Rows written before keep that local time.
--   * Dropped grantz_permissions_resource_idx, which no query used, and the user_id
--     indexes that repeated the primary key's leading column.
--
-- Changed in v0.6.0. Every table names COLLATE=utf8mb4_0900_bin, so a key and an effect
-- compare byte for byte, as on Postgres. A database built from an earlier file keeps the
-- server's default collation, and re-running this file does not change it. There the store
-- still applies a deny stored in another spelling: it returns the catalogue's spelling of
-- each key and refuses an effect other than 'allow' or 'deny'. Three things differ from
-- v0.5.0 on such a database:
--
--   * A stored effect such as 'Deny' fails every check for that user with an error.
--   * A role mapping or an allow stored as 'Invoices.Cancel' grants the catalogue key the
--     database matched it to. It used to grant nothing.
--   * A key whose case changes in code keeps its stored spelling. Sync reports that
--     spelling as an orphan, and the key is denied to everyone until the catalogue row is
--     fixed by hand.
--
-- These read-only checks find the first two. Run them before upgrading, and before
-- converting the tables: a converted table no longer matches a row spelled another way, so
-- a deny they would have found stops applying.
--
--   SELECT user_id, permission_key, effect FROM grantz_user_permissions
--    WHERE effect COLLATE utf8mb4_0900_bin NOT IN ('allow', 'deny');
--   SELECT up.user_id, up.permission_key, p.`key` FROM grantz_user_permissions up
--     JOIN grantz_permissions p ON p.`key` = up.permission_key
--    WHERE up.permission_key COLLATE utf8mb4_0900_bin <> p.`key` COLLATE utf8mb4_0900_bin;
--   SELECT rp.role_id, rp.permission_key, p.`key` FROM grantz_role_permissions rp
--     JOIN grantz_permissions p ON p.`key` = rp.permission_key
--    WHERE rp.permission_key COLLATE utf8mb4_0900_bin <> p.`key` COLLATE utf8mb4_0900_bin;
--
-- A conversion rewrites those rows first, then converts all five tables in one migration.
--
-- What differs from the Postgres file, and why:
--
--   * jsonb          -> json. Same storage decision, MySQL's spelling.
--   * identity       -> int AUTO_INCREMENT. Not MySQL's SERIAL, which is a bigint unsigned.
--   * timestamptz    -> datetime, written as UTC. MySQL has no zoned type: its timestamp
--                       converts through the session time zone and stops on 2038-01-19,
--                       and datetime stores the wall clock it is given. So the default is
--                       UTC_TIMESTAMP(), never CURRENT_TIMESTAMP or NOW(), which are the
--                       session's local time, and an application writing updated_at
--                       writes UTC too. An expression default needs 8.0.13, inside the
--                       floor; binlog_format=STATEMENT logs such an insert as unsafe,
--                       ROW (the 8.0 default) and MIXED do not.
--   * text           -> varchar. MySQL cannot index a TEXT column without a prefix
--                       length, and every key here is indexed; the other strings follow.
--   * `key`          is quoted, because KEY is reserved in MySQL. The column keeps its
--                       name so both schemas describe the same thing.
--   * inline REFERENCES -> table-level FOREIGN KEY. MySQL PARSES a column-level REFERENCES
--                       clause and then silently ignores it, which is the worst of both:
--                       the migration succeeds and the constraint does not exist.
--   * CREATE INDEX IF NOT EXISTS -> indexes declared inside the table. MySQL has no
--                       IF NOT EXISTS for indexes, and a re-run must not fail.
--   * ENGINE=InnoDB  is explicit, because MyISAM accepts foreign keys and ignores them.
--   * utf8mb4        is explicit, because a foreign key between varchar columns requires
--                       both sides to share a character set, and defaults vary by server.
--   * utf8mb4_0900_bin is explicit too. The server default, utf8mb4_0900_ai_ci, ignores
--                       case and accents: its CHECK took 'DENY' and its foreign keys took
--                       'INVOICES.CANCEL' for 'invoices.cancel', which Postgres and the Go
--                       code both tell apart. Not utf8mb4_bin, which pads: 'deny ' would
--                       equal 'deny'. utf8mb4_0900_bin needs 8.0.17, inside the floor.

-- ---------------------------------------------------------------------------
-- 1. Permission catalogue.
--
-- Rows here are written by the application at boot (grantz.Sync), not by hand: the list
-- of things the system can do belongs in source control, where a typo fails to compile
-- and a new capability shows up in code review. Only the ROLE MAPPING below is data an
-- administrator edits.
--
-- key is '<resource>.<action>', e.g. 'invoices.cancel'. resource usually matches a table
-- name because that makes keys predictable, but the permission is a business verb, not a
-- table grant: 'invoices.cancel' and 'invoices.update' can be held separately even though
-- both end up writing the same row.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS grantz_permissions (
    `key`       varchar(150) NOT NULL,
    resource    varchar(100) NOT NULL,
    action      varchar(50)  NOT NULL,
    description varchar(500),
    -- Whether field-level restrictions are meaningful for this permission. A 'delete'
    -- or a business verb like 'cancel' has no fields; a 'select' or 'update' does.
    has_fields  boolean      NOT NULL DEFAULT false,
    created_at  datetime     NOT NULL DEFAULT (UTC_TIMESTAMP()),
    PRIMARY KEY (`key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

-- ---------------------------------------------------------------------------
-- 2. Roles.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS grantz_roles (
    id          int          NOT NULL AUTO_INCREMENT,
    `key`       varchar(100) NOT NULL,
    name        varchar(150) NOT NULL,
    description varchar(500),
    active      boolean      NOT NULL DEFAULT true,
    created_at  datetime     NOT NULL DEFAULT (UTC_TIMESTAMP()),
    updated_at  datetime,
    PRIMARY KEY (id),
    UNIQUE KEY grantz_roles_key_uniq (`key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

-- ---------------------------------------------------------------------------
-- 3. Role to permission, with the optional field restriction.
--
-- fields NULL means "every field". A restriction is an allow-list on purpose:
-- {"allow": ["id", "name", "total"]}. With a deny-list, a column added to the table
-- later would leak automatically; with an allow-list it stays hidden until someone
-- decides to expose it. {"allow": ["*"]} is the explicit "all fields" form.
--
-- conditions is reserved and unused today. It is where an attribute rule would go if
-- this ever needs ABAC ("only invoices under 10.000", "not outside working hours").
-- The column exists now so adding that later is a code change, not a migration.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS grantz_role_permissions (
    role_id        int          NOT NULL,
    permission_key varchar(150) NOT NULL,
    fields         json,
    conditions     json,
    created_at     datetime     NOT NULL DEFAULT (UTC_TIMESTAMP()),
    PRIMARY KEY (role_id, permission_key),
    -- Serves: the ON DELETE CASCADE from grantz_permissions, and "which roles hold this
    -- permission" (WHERE permission_key = ?). The primary key leads with role_id.
    KEY grantz_role_permissions_permission_idx (permission_key),
    CONSTRAINT grantz_role_permissions_role_fk
        FOREIGN KEY (role_id) REFERENCES grantz_roles (id) ON DELETE CASCADE,
    CONSTRAINT grantz_role_permissions_permission_fk
        FOREIGN KEY (permission_key) REFERENCES grantz_permissions (`key`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

-- ---------------------------------------------------------------------------
-- 4. User to role, with an optional scope.
--
-- scope narrows a role to part of the data: {"company_id": 12}. The kit hands this map
-- back to the caller and does NOT interpret it, because "does this record belong to
-- that scope" is domain knowledge. Keeping the comparison out of the kit is what stops
-- it from growing a query builder.
--
-- The key is (user_id, role_id), so one assignment carries one scope. A role held over
-- two tenants is one row naming both, e.g. {"project_ids": [1, 2]}. An assignment with
-- no scope is unrestricted, and hides any narrower scope the same user holds for the
-- same permission.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS grantz_user_roles (
    user_id    bigint   NOT NULL,
    role_id    int      NOT NULL,
    scope      json,
    created_at datetime NOT NULL DEFAULT (UTC_TIMESTAMP()),
    PRIMARY KEY (user_id, role_id),
    -- Serves: the ON DELETE CASCADE from grantz_roles, and "who holds this role"
    -- (WHERE role_id = ?). LoadUserGrants reads by user_id, which the primary key leads.
    KEY grantz_user_roles_role_idx (role_id),
    CONSTRAINT grantz_user_roles_role_fk
        FOREIGN KEY (role_id) REFERENCES grantz_roles (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;

-- ---------------------------------------------------------------------------
-- 5. Per-user exception.
--
-- This is the answer to role explosion: when one person needs slightly more or less
-- than their role, you write one row here instead of cloning the role. effect 'deny'
-- always wins over any grant, including one from a role, and that precedence is fixed
-- so nobody has to reason about evaluation order.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS grantz_user_permissions (
    user_id        bigint       NOT NULL,
    permission_key varchar(150) NOT NULL,
    effect         varchar(10)  NOT NULL,
    fields         json,
    created_at     datetime     NOT NULL DEFAULT (UTC_TIMESTAMP()),
    PRIMARY KEY (user_id, permission_key),
    -- Serves: the ON DELETE CASCADE from grantz_permissions, and "who has an exception
    -- for this permission" (WHERE permission_key = ?). LoadUserGrants reads by user_id.
    KEY grantz_user_permissions_permission_idx (permission_key),
    CONSTRAINT grantz_user_permissions_effect_chk CHECK (effect IN ('allow', 'deny')),
    CONSTRAINT grantz_user_permissions_permission_fk
        FOREIGN KEY (permission_key) REFERENCES grantz_permissions (`key`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin;
