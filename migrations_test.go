package grantz

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	fks     [][]string // one entry per foreign key: its referencing columns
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
						tbl.fks = append(tbl.fks, parenColumns(item[at:]))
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
						tbl.fks = append(tbl.fks, []string{col.name})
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

// multiWordTypes are the type names SQL spells in more than one word, read as the short name
// the column rules use. Read by its first word, "timestamp with time zone" is a timestamp.
var multiWordTypes = []struct{ spelling, short string }{
	{"timestamp with time zone", "timestamptz"},
	{"timestamp without time zone", "timestamp"},
	{"time with time zone", "timetz"},
	{"time without time zone", "time"},
	{"character varying", "varchar"},
	{"double precision", "double precision"},
}

// columnType is the type name of a column definition, in lower case and without its length
// or precision: varchar(150) reads as varchar, TIMESTAMP(3) WITH TIME ZONE as timestamptz.
func columnType(def string) string {
	words := strings.Fields(strings.ToLower(withoutParens(def)))
	for _, m := range multiWordTypes {
		spelled := strings.Fields(m.spelling)
		if len(words) >= len(spelled) && slices.Equal(words[:len(spelled)], spelled) {
			return m.short
		}
	}
	return words[0]
}

// withoutParens drops every parenthesised part of s, nested ones included.
func withoutParens(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// TestColumnTypeReadsEverySpelling: a type written in several words, or with a length or a
// precision, reads as the name the column rules check.
func TestColumnTypeReadsEverySpelling(t *testing.T) {
	for def, want := range map[string]string{
		"timestamptz NOT NULL DEFAULT now()":                   "timestamptz",
		"timestamp with time zone NOT NULL":                    "timestamptz",
		"TIMESTAMP(3) WITH TIME ZONE":                          "timestamptz",
		"timestamp without time zone":                          "timestamp",
		"timestamp NOT NULL":                                   "timestamp",
		"character varying(150) NOT NULL":                      "varchar",
		"varchar(150) NOT NULL":                                "varchar",
		"character(36) NOT NULL":                               "character",
		"double precision":                                     "double precision",
		"datetime NOT NULL DEFAULT (UTC_TIMESTAMP())":          "datetime",
		"integer GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY": "integer",
	} {
		if got := columnType(def); got != want {
			t.Errorf("columnType(%q) = %q, want %q", def, got, want)
		}
	}
}

// TestPermissionLimitsMatchTheMySQLSchema: Validate's limits are the varchar lengths of
// grantz_permissions in both MySQL files, and every varchar column there has one. A column
// resized without the check, or a new one Sync writes, would let a catalogue sync on
// Postgres and fail on MySQL again.
func TestPermissionLimitsMatchTheMySQLSchema(t *testing.T) {
	limits := map[string]int{
		"key":         maxKeyLength,
		"resource":    maxResourceLength,
		"action":      maxActionLength,
		"description": maxDescriptionLength,
	}
	for _, path := range []string{mysqlSchema, mysqlUUIDSchema} {
		checked := 0
		for _, tbl := range schemaShape(t, path) {
			if tbl.name != "grantz_permissions" {
				continue
			}
			for _, col := range tbl.columns {
				if columnType(col.def) != "varchar" {
					continue
				}
				limit, ok := limits[col.name]
				if !ok {
					t.Errorf("%s: grantz_permissions.%s is a varchar and Validate has no limit for it", path, col.name)
					continue
				}
				checked++
				if got := varcharLength(t, col.def); got != limit {
					t.Errorf("%s: grantz_permissions.%s is varchar(%d), Validate's limit is %d", path, col.name, got, limit)
				}
			}
		}
		if checked != len(limits) {
			t.Errorf("%s: checked %d varchar columns of grantz_permissions, want %d", path, checked, len(limits))
		}
	}
}

// varcharLength reads n from a column definition that starts with varchar(n).
func varcharLength(t *testing.T, def string) int {
	t.Helper()
	open, end := strings.Index(def, "("), strings.Index(def, ")")
	if open < 0 || end < open {
		t.Fatalf("no length in %q", def)
	}
	n, err := strconv.Atoi(def[open+1 : end])
	if err != nil {
		t.Fatalf("length in %q: %v", def, err)
	}
	return n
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

// serves reports whether the primary key or an index starts with exactly these columns, in
// any order, which is what a lookup or a cascade on them can use.
func (tbl tableShape) serves(cols []string) bool {
	want := slices.Sorted(slices.Values(cols))
	candidates := [][]string{tbl.pk}
	for _, idx := range tbl.indexes {
		candidates = append(candidates, idx.columns)
	}
	for _, c := range candidates {
		if len(c) >= len(cols) && slices.Equal(slices.Sorted(slices.Values(c[:len(cols)])), want) {
			return true
		}
	}
	return false
}

// TestEveryForeignKeyColumnIsIndexed (rules/database.md §3). Postgres indexes the
// referenced side and never the referencing one, so without an index every delete of a
// role or a permission scans the child table to cascade. A composite key needs one index
// that starts with all of its columns.
func TestEveryForeignKeyColumnIsIndexed(t *testing.T) {
	for _, path := range allSchemas {
		fks := 0
		for _, tbl := range schemaShape(t, path) {
			for _, fk := range tbl.fks {
				fks++
				if len(fk) == 0 {
					t.Errorf("%s: %s has a foreign key whose columns could not be read", path, tbl.name)
					continue
				}
				if !tbl.serves(fk) {
					t.Errorf("%s: foreign key %s(%s) leads no index", path, tbl.name, strings.Join(fk, ", "))
				}
			}
		}
		if fks < 4 {
			t.Errorf("%s: walked %d foreign keys, want at least 4", path, fks)
		}
	}
}

// TestCompositeForeignKeyNeedsAnIndexLedByAllItsColumns: no schema has a composite foreign
// key today, so the rule is pinned on a made-up table. The key's columns, in any order, have
// to be the leading columns of one index; each column leading an index of its own does not
// count, and neither does an index on the first column alone.
func TestCompositeForeignKeyNeedsAnIndexLedByAllItsColumns(t *testing.T) {
	tbl := tableShape{
		pk:      []string{"id"},
		indexes: []indexDef{{name: "t_b_c_d_idx", columns: []string{"b", "c", "d"}}, {name: "t_e_idx", columns: []string{"e"}}},
	}
	for _, tc := range []struct {
		fk   []string
		want bool
	}{
		{[]string{"id"}, true},
		{[]string{"b"}, true},
		{[]string{"b", "c"}, true},
		{[]string{"c", "b"}, true},
		{[]string{"c"}, false},
		{[]string{"b", "d"}, false},
		{[]string{"b", "e"}, false},
		{[]string{"b", "c", "d", "e"}, false},
	} {
		if got := tbl.serves(tc.fk); got != tc.want {
			t.Errorf("serves(%v) = %v, want %v", tc.fk, got, tc.want)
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
		walked, missing := indexesWithoutServes(t, path)
		for _, name := range missing {
			t.Errorf("%s: index %s has no \"Serves:\" comment naming its query", path, name)
		}
		if walked < 3 {
			t.Errorf("%s: walked %d secondary indexes, want at least 3", path, walked)
		}
	}
}

// TestAnUncommentedIndexLineIsFound: the walk takes its indexes from schemaShape, so a MySQL
// INDEX line is checked like a KEY line or a CREATE INDEX. Matching raw lines for two of the
// three spellings let the third through.
func TestAnUncommentedIndexLineIsFound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.sql")
	schema := `CREATE TABLE IF NOT EXISTS t (
    id int NOT NULL,
    a  int NOT NULL,
    b  int NOT NULL,
    PRIMARY KEY (id),
    -- Serves: WHERE a = ?
    KEY t_a_idx (a),
    INDEX t_b_idx (b)
) ENGINE=InnoDB;
`
	if err := os.WriteFile(path, []byte(schema), 0o600); err != nil {
		t.Fatalf("write schema: %v", err)
	}

	walked, missing := indexesWithoutServes(t, path)
	if walked != 2 || len(missing) != 1 || missing[0] != "t_b_idx" {
		t.Fatalf("walked %d, missing %v; want 2 walked and [t_b_idx] missing", walked, missing)
	}
}

// indexesWithoutServes walks the secondary indexes schemaShape reads from a schema file,
// however the file declares them, and returns how many it walked and the names of those
// with no "Serves:" in the comment block right above their declaration. A unique index is a
// uniqueness rule, not a lookup, and is not walked.
func indexesWithoutServes(t *testing.T, path string) (walked int, missing []string) {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := strings.Split(string(raw), "\n")

	for _, tbl := range schemaShape(t, path) {
		for _, idx := range tbl.indexes {
			if idx.unique {
				continue
			}
			walked++
			at := slices.IndexFunc(lines, func(line string) bool { return declaresIndex(line, idx.name) })
			if at < 0 {
				t.Fatalf("%s: index %s was parsed, but no line declares it", path, idx.name)
			}
			var comment []string
			for j := at - 1; j >= 0 && strings.HasPrefix(strings.TrimSpace(lines[j]), "--"); j-- {
				comment = append(comment, lines[j])
			}
			if !strings.Contains(strings.Join(comment, " "), "Serves:") {
				missing = append(missing, idx.name)
			}
		}
	}
	return walked, missing
}

// declaresIndex reports whether a schema line declares the named index: a CREATE INDEX
// statement, or a KEY or INDEX line inside a CREATE TABLE.
func declaresIndex(line, name string) bool {
	words := strings.Fields(line)
	if len(words) < 2 {
		return false
	}
	switch {
	case words[0] == "KEY" || words[0] == "INDEX":
		return words[1] == name
	case words[0] == "CREATE" && slices.Contains(words, "INDEX"):
		return slices.Contains(words, name)
	}
	return false
}

// TestMySQLTablesCompareStringsByteForByte: under MySQL's default utf8mb4_0900_ai_ci the
// CHECK on effect took "DENY" and the foreign keys took a key in another case or with
// another accent, all of which Postgres refuses. Every MySQL table declares
// utf8mb4_0900_bin, so both engines compare a key and an effect the way the Go code does.
// Not utf8mb4_bin: it pads, so "deny " passes a CHECK for "deny". No column names its own
// collation, except the uuid user_id columns, which must compare without case.
func TestMySQLTablesCompareStringsByteForByte(t *testing.T) {
	for _, path := range []string{mysqlSchema, mysqlUUIDSchema} {
		tables := 0
		for _, line := range ddlLines(t, path) {
			if !strings.HasPrefix(line, ")") {
				continue
			}
			tables++
			if !strings.Contains(line, " COLLATE=utf8mb4_0900_bin;") {
				t.Errorf("%s: a table does not declare COLLATE=utf8mb4_0900_bin:\n  %s", path, line)
			}
		}
		if tables != 5 {
			t.Errorf("%s: walked %d table endings, want 5", path, tables)
		}

		// A column-level collation takes that column out of the table's. The one exception
		// is a uuid user_id: its text compares without case, as Postgres compares a uuid,
		// because the store binds lower case and a deny written as "3F2A..." must still
		// name the same user.
		columns := 0
		for _, tbl := range schemaShape(t, path) {
			for _, col := range tbl.columns {
				columns++
				overrides := strings.Contains(col.def, "COLLATE") || strings.Contains(col.def, "CHARACTER SET")
				uuidUserID := path == mysqlUUIDSchema && col.name == "user_id"
				caseless := strings.HasPrefix(col.def, "char(36) COLLATE utf8mb4_0900_ai_ci ")
				switch {
				case uuidUserID && !caseless:
					t.Errorf("%s: %s.user_id must be char(36) COLLATE utf8mb4_0900_ai_ci, so a uuid matches in either case: %s",
						path, tbl.name, col.def)
				case !uuidUserID && overrides:
					t.Errorf("%s: %s.%s names its own collation or character set: %s", path, tbl.name, col.name, col.def)
				}
			}
		}
		if columns < 25 {
			t.Errorf("%s: walked %d columns, want at least 25", path, columns)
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
