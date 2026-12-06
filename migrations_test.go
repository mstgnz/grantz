package grantz

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The four schema files. One engine, one id type each; a project runs exactly one of them.
const (
	pgSchema        = "migrations/001_init_postgres.sql"
	pgUUIDSchema    = "migrations/001_init_postgres_uuid.sql"
	mysqlSchema     = "migrations/001_init_mysql.sql"
	mysqlUUIDSchema = "migrations/001_init_mysql_uuid.sql"
)

// ddlLines strips comments and blank lines and collapses whitespace, leaving only the
// statements. Comparing those is the point: the schema files are allowed to explain
// themselves differently, they are not allowed to define different tables.
func ddlLines(t *testing.T, path string) []string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// assertOnlyTheUserIDColumnsDiffer compares two schema files line by line and allows
// exactly two differences: the columns that carry a user id.
//
// This guards the one real cost of shipping an id variant as a second file: the two
// drifting apart. A column added to one and forgotten in the other would only surface as
// a runtime SQL error in whichever project happened to use that variant, which is the
// worst place to find out.
func assertOnlyTheUserIDColumnsDiffer(t *testing.T, basePath, variantPath, baseType, variantType string) {
	t.Helper()

	base := ddlLines(t, basePath)
	variant := ddlLines(t, variantPath)

	if len(base) != len(variant) {
		t.Fatalf("%s and %s have %d and %d statement lines; they must differ only in the user_id columns",
			basePath, variantPath, len(base), len(variant))
	}

	differences := 0
	for i := range base {
		if base[i] == variant[i] {
			continue
		}
		differences++
		if !strings.HasPrefix(base[i], "user_id "+baseType) || !strings.HasPrefix(variant[i], "user_id "+variantType) {
			t.Errorf("line %d differs beyond the user id type:\n  %s: %s\n  %s: %s",
				i, baseType, base[i], variantType, variant[i])
		}
	}
	if differences != 2 {
		t.Fatalf("%s vs %s: expected exactly 2 differing lines (the two user_id columns), got %d",
			basePath, variantPath, differences)
	}
}

// TestUUIDSchemaMatchesTheDefaultOne: Postgres bigint against Postgres uuid.
func TestUUIDSchemaMatchesTheDefaultOne(t *testing.T) {
	assertOnlyTheUserIDColumnsDiffer(t, pgSchema, pgUUIDSchema, "bigint", "uuid")
}

// TestMySQLUUIDSchemaMatchesTheMySQLOne: MySQL bigint against MySQL char(36).
func TestMySQLUUIDSchemaMatchesTheMySQLOne(t *testing.T) {
	assertOnlyTheUserIDColumnsDiffer(t, mysqlSchema, mysqlUUIDSchema, "bigint", "char(36)")
}

type schemaTable struct {
	name    string
	columns []string
}

// tableColumns reads the CREATE TABLE blocks and returns each table with its columns, in
// declaration order. Constraint and index lines are skipped: those are where the engines
// legitimately differ, and this parser exists to compare the part where they must not.
func tableColumns(t *testing.T, path string) []schemaTable {
	t.Helper()

	// Matched case-sensitively, and that is load-bearing: MySQL's index line starts with
	// the keyword KEY, while the catalogue's primary key column is called key. Both files
	// write keywords in upper case and identifiers in lower case, so the case tells them
	// apart. A future lower-case "primary key (...)" would be read as a column and fail
	// this test loudly, which is the right way round.
	notAColumn := map[string]bool{
		"PRIMARY": true, "UNIQUE": true, "KEY": true, "INDEX": true,
		"CONSTRAINT": true, "FOREIGN": true, "CHECK": true,
	}

	var (
		tables  []schemaTable
		current *schemaTable
	)
	for _, line := range ddlLines(t, path) {
		if strings.HasPrefix(line, "CREATE TABLE") {
			// ... IF NOT EXISTS <name> (
			fields := strings.Fields(line)
			tables = append(tables, schemaTable{name: fields[len(fields)-2]})
			current = &tables[len(tables)-1]
			continue
		}
		if current == nil {
			continue
		}
		if strings.HasPrefix(line, ")") {
			current = nil
			continue
		}
		first := strings.Fields(line)[0]
		if notAColumn[first] {
			continue
		}
		current.columns = append(current.columns, strings.Trim(first, "`\""))
	}
	return tables
}

// TestEveryEngineDefinesTheSameTablesAndColumns is what keeps a second engine from
// becoming a second product.
//
// The store reads the same column names whatever it is talking to, so a column that
// exists in one schema and not another is not a portability wrinkle, it is a query that
// fails at runtime for the projects on that engine only. Types are allowed to differ
// (jsonb against json, serial against AUTO_INCREMENT); names and order are not.
func TestEveryEngineDefinesTheSameTablesAndColumns(t *testing.T) {
	reference := tableColumns(t, pgSchema)
	if len(reference) != 5 {
		t.Fatalf("parsed %d tables from %s, want 5", len(reference), pgSchema)
	}

	for _, path := range []string{pgUUIDSchema, mysqlSchema, mysqlUUIDSchema} {
		got := tableColumns(t, path)
		if len(got) != len(reference) {
			t.Errorf("%s defines %d tables, %s defines %d", path, len(got), pgSchema, len(reference))
			continue
		}
		for i, want := range reference {
			if got[i].name != want.name {
				t.Errorf("%s table %d is %q, want %q", path, i, got[i].name, want.name)
				continue
			}
			if strings.Join(got[i].columns, ",") != strings.Join(want.columns, ",") {
				t.Errorf("%s table %s has columns %v, want %v",
					path, want.name, got[i].columns, want.columns)
			}
		}
	}
}

var allSchemas = []string{pgSchema, pgUUIDSchema, mysqlSchema, mysqlUUIDSchema}

type columnDef struct {
	name string
	def  string // the type and everything after it
}

type indexDef struct {
	name    string
	columns []string
	unique  bool
}

// tableShape is one CREATE TABLE with the indexes that belong to it, whichever way the
// engine declares them: inline, at table level, or in a CREATE INDEX after the table.
type tableShape struct {
	name    string
	columns []columnDef
	pk      []string
	indexes []indexDef
	fks     []string // the referencing columns
}

// splitTopLevel splits s on sep where sep is outside parentheses and quotes, so a CHECK
// or a DEFAULT expression stays in one piece.
func splitTopLevel(s string, sep rune) []string {
	var (
		out   []string
		depth int
		quote rune
		start int
	)
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '`' || r == '"':
			quote = r
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == sep && depth == 0:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

// parenColumns returns the column names in the first parenthesised list of s.
func parenColumns(s string) []string {
	open := strings.Index(s, "(")
	end := strings.Index(s, ")")
	if open < 0 || end < open {
		return nil
	}
	var cols []string
	for _, c := range strings.Split(s[open+1:end], ",") {
		cols = append(cols, strings.Trim(strings.TrimSpace(c), "`\""))
	}
	return cols
}

// schemaShape parses a schema file into its tables, their keys, indexes and foreign keys.
// Keywords are matched case-sensitively, as in tableColumns, so the column called key is
// never read as MySQL's KEY.
func schemaShape(t *testing.T, path string) []tableShape {
	t.Helper()

	var (
		tables []tableShape
		byName = map[string]int{}
	)
	for _, stmt := range splitTopLevel(strings.Join(ddlLines(t, path), " "), ';') {
		fields := strings.Fields(stmt)
		switch {
		case strings.HasPrefix(stmt, "CREATE TABLE"):
			open := strings.Index(stmt, "(")
			end := strings.LastIndex(stmt, ")")
			name := strings.Fields(stmt[:open])
			tbl := tableShape{name: name[len(name)-1]}
			for _, item := range splitTopLevel(stmt[open+1:end], ',') {
				words := strings.Fields(item)
				switch words[0] {
				case "PRIMARY":
					tbl.pk = parenColumns(item)
				case "UNIQUE":
					tbl.indexes = append(tbl.indexes, indexDef{name: words[2], columns: parenColumns(item), unique: true})
				case "KEY", "INDEX":
					tbl.indexes = append(tbl.indexes, indexDef{name: words[1], columns: parenColumns(item)})
				case "CONSTRAINT", "FOREIGN":
					if at := strings.Index(item, "FOREIGN KEY"); at >= 0 {
						tbl.fks = append(tbl.fks, parenColumns(item[at:])...)
					}
				case "CHECK":
				default:
					col := columnDef{name: strings.Trim(words[0], "`\""), def: strings.Join(words[1:], " ")}
					tbl.columns = append(tbl.columns, col)
					if strings.Contains(col.def, "PRIMARY KEY") {
						tbl.pk = []string{col.name}
					}
					if strings.Contains(col.def, "UNIQUE") {
						tbl.indexes = append(tbl.indexes, indexDef{name: col.name + " UNIQUE", columns: []string{col.name}, unique: true})
					}
					if strings.Contains(col.def, "REFERENCES") {
						tbl.fks = append(tbl.fks, col.name)
					}
				}
			}
			byName[tbl.name] = len(tables)
			tables = append(tables, tbl)

		case strings.HasPrefix(stmt, "CREATE INDEX"), strings.HasPrefix(stmt, "CREATE UNIQUE INDEX"):
			// CREATE [UNIQUE] INDEX IF NOT EXISTS <name> ON <table> (<columns>)
			on := slices.Index(fields, "ON")
			if on < 1 || on+1 >= len(fields) {
				t.Fatalf("%s: cannot read index statement: %s", path, stmt)
			}
			at, ok := byName[fields[on+1]]
			if !ok {
				t.Fatalf("%s: index on a table the file does not create: %s", path, stmt)
			}
			tables[at].indexes = append(tables[at].indexes, indexDef{
				name:    fields[on-1],
				columns: parenColumns(strings.Join(fields[on:], " ")),
				unique:  fields[1] == "UNIQUE",
			})

		default:
			t.Fatalf("%s: unexpected statement: %s", path, stmt)
		}
	}
	return tables
}

// columnType is the type name of a column definition without its length: varchar(150)
// reads as varchar.
func columnType(def string) string {
	typ := strings.Fields(def)[0]
	if at := strings.Index(typ, "("); at >= 0 {
		typ = typ[:at]
	}
	return typ
}

// TestPostgresSchemasUseZonedTimeTextAndIdentity walks every column of both Postgres
// files against rules/database.md §2 and §4. A timestamp without a zone shifts with the
// session, varchar(n) is a length rule nobody decided, and serial is the legacy spelling
// of an identity column.
func TestPostgresSchemasUseZonedTimeTextAndIdentity(t *testing.T) {
	refused := map[string]string{
		"timestamp":   "timestamptz",
		"varchar":     "text",
		"char":        "text",
		"character":   "text",
		"serial":      "an identity column",
		"bigserial":   "an identity column",
		"smallserial": "an identity column",
	}

	for _, path := range []string{pgSchema, pgUUIDSchema} {
		walked := 0
		for _, tbl := range schemaShape(t, path) {
			for _, col := range tbl.columns {
				walked++
				if want, bad := refused[columnType(col.def)]; bad {
					t.Errorf("%s: %s.%s is %s, use %s", path, tbl.name, col.name, columnType(col.def), want)
				}
				if tbl.name == "grantz_roles" && col.name == "id" &&
					!strings.Contains(col.def, "GENERATED BY DEFAULT AS IDENTITY") {
					t.Errorf("%s: grantz_roles.id is %q, want GENERATED BY DEFAULT AS IDENTITY", path, col.def)
				}
			}
		}
		if walked < 27 {
			t.Errorf("%s: walked %d columns, want at least 27", path, walked)
		}
	}
}

// TestMySQLTimeColumnsWriteUTC: MySQL's datetime holds no zone, so whatever writes it
// decides what it means. CURRENT_TIMESTAMP and NOW() write the session's local time; the
// schema's defaults write UTC_TIMESTAMP() so every row means the same instant. MySQL's
// timestamp type is refused for its session conversion and its 2038 end.
func TestMySQLTimeColumnsWriteUTC(t *testing.T) {
	for _, path := range []string{mysqlSchema, mysqlUUIDSchema} {
		walked := 0
		for _, tbl := range schemaShape(t, path) {
			for _, col := range tbl.columns {
				switch columnType(col.def) {
				case "timestamp":
					t.Errorf("%s: %s.%s is timestamp, use datetime written as UTC", path, tbl.name, col.name)
				case "datetime":
				default:
					continue
				}
				walked++
				hasDefault := strings.Contains(col.def, "DEFAULT")
				if hasDefault && !strings.Contains(col.def, "DEFAULT (UTC_TIMESTAMP())") {
					t.Errorf("%s: %s.%s defaults to local time: %s", path, tbl.name, col.name, col.def)
				}
				if col.name == "created_at" && !hasDefault {
					t.Errorf("%s: %s.created_at has no UTC default", path, tbl.name)
				}
			}
		}
		if walked < 6 {
			t.Errorf("%s: walked %d time columns, want at least 6", path, walked)
		}
	}
}

// leads reports whether col is the first column of the primary key or of an index, which
// is what a lookup or a cascade on that column can use.
func (tbl tableShape) leads(col string) bool {
	if len(tbl.pk) > 0 && tbl.pk[0] == col {
		return true
	}
	for _, idx := range tbl.indexes {
		if len(idx.columns) > 0 && idx.columns[0] == col {
			return true
		}
	}
	return false
}

// TestEveryForeignKeyColumnIsIndexed (rules/database.md §3). Postgres indexes the
// referenced side and never the referencing one, so without an index every delete of a
// role or a permission scans the child table to cascade.
func TestEveryForeignKeyColumnIsIndexed(t *testing.T) {
	for _, path := range allSchemas {
		fks := 0
		for _, tbl := range schemaShape(t, path) {
			for _, col := range tbl.fks {
				fks++
				if !tbl.leads(col) {
					t.Errorf("%s: foreign key column %s.%s leads no index", path, tbl.name, col)
				}
			}
		}
		if fks < 4 {
			t.Errorf("%s: walked %d foreign keys, want at least 4", path, fks)
		}
	}
}

// TestNoIndexRepeatsTheLeadOfAnother: an index whose columns are a leading prefix of the
// primary key or of another index serves no query the longer one does not, and every
// write pays for it.
func TestNoIndexRepeatsTheLeadOfAnother(t *testing.T) {
	for _, path := range allSchemas {
		tables := schemaShape(t, path)
		if len(tables) != 5 {
			t.Fatalf("%s: parsed %d tables, want 5", path, len(tables))
		}
		for _, tbl := range tables {
			others := [][]string{tbl.pk}
			for _, idx := range tbl.indexes {
				others = append(others, idx.columns)
			}
			for i, idx := range tbl.indexes {
				if idx.unique {
					continue // a uniqueness rule, not a lookup
				}
				for j, other := range others {
					if j == i+1 || len(idx.columns) > len(other) {
						continue
					}
					if slices.Equal(idx.columns, other[:len(idx.columns)]) {
						t.Errorf("%s: %s repeats the leading columns %v of %s", path, idx.name, idx.columns, tbl.name)
					}
				}
			}
		}
	}
}

// TestEveryIndexNamesTheQueryItServes (rules/database.md §6): an index nobody can name a
// query for is never dropped, because nobody knows what would break. The comment block
// right above each secondary index says which query it serves, after "Serves:".
func TestEveryIndexNamesTheQueryItServes(t *testing.T) {
	for _, path := range allSchemas {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		lines := strings.Split(string(raw), "\n")

		indexes := 0
		for i, line := range lines {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "CREATE INDEX") && !strings.HasPrefix(line, "KEY ") {
				continue
			}
			indexes++
			var comment []string
			for j := i - 1; j >= 0 && strings.HasPrefix(strings.TrimSpace(lines[j]), "--"); j-- {
				comment = append(comment, lines[j])
			}
			if !strings.Contains(strings.Join(comment, " "), "Serves:") {
				t.Errorf("%s:%d: index has no \"Serves:\" comment naming its query:\n  %s", path, i+1, line)
			}
		}
		if indexes < 3 {
			t.Errorf("%s: found %d secondary indexes, want at least 3", path, indexes)
		}
	}
}

// TestMySQLSchemasDeclareConstraintsMySQLActuallyEnforces covers two ways a MySQL
// migration can succeed and leave nothing behind.
//
// A column-level REFERENCES clause is parsed by MySQL and then ignored, so the foreign
// key silently does not exist. MyISAM does the same with a table-level one. Both would
// pass every test in this repository and only show up the day a delete failed to cascade.
func TestMySQLSchemasDeclareConstraintsMySQLActuallyEnforces(t *testing.T) {
	for _, path := range []string{mysqlSchema, mysqlUUIDSchema} {
		var tables int
		for _, line := range ddlLines(t, path) {
			if strings.HasPrefix(line, "CREATE TABLE") {
				tables++
			}
			if strings.Contains(line, "REFERENCES") && !strings.HasPrefix(line, "FOREIGN KEY") {
				t.Errorf("%s: column-level REFERENCES is parsed and ignored by MySQL, "+
					"use a table-level FOREIGN KEY:\n  %s", path, line)
			}
			if strings.HasPrefix(line, ")") && !strings.Contains(line, "ENGINE=InnoDB") {
				t.Errorf("%s: a table is not declared ENGINE=InnoDB, so its foreign keys "+
					"may be accepted and ignored:\n  %s", path, line)
			}
		}
		if tables != 5 {
			t.Errorf("%s declares %d tables, want 5", path, tables)
		}
	}
}
