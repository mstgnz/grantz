package sqlstore

import (
	"database/sql/driver"
	"testing"
	"uuid"

	"github.com/mstgnz/grantz"
)

// valuerID stands in for github.com/google/uuid: an id that converts itself.
type valuerID [16]byte

func (v valuerID) Value() (driver.Value, error) { return "valuer-id", nil }

// rawID is a [16]byte id with no Valuer. pgx binds it as a uuid; lib/pq and
// go-sql-driver/mysql refuse it, and the authorizer reads that error as a denial.
type rawID [16]byte

// TestUserIDArgConvertsOnlyTheStdlibUUID: the standard library's uuid.UUID goes out as its
// text, because go-sql-driver/mysql's checker has no case for it. Every other id reaches
// the driver unchanged, as before v0.5.0, so whether it binds stays the driver's decision.
func TestUserIDArgConvertsOnlyTheStdlibUUID(t *testing.T) {
	id := uuid.MustParse("46cd2740-6081-4289-a659-03b61ebb92f7")

	tests := []struct {
		name string
		got  any
		want any
	}{
		{name: "int64 stays int64", got: userIDArg(int64(7)), want: int64(7)},
		{name: "string stays string", got: userIDArg("u-7"), want: "u-7"},
		{name: "stdlib uuid becomes its text", got: userIDArg(id), want: id.String()},
		{name: "a Valuer reaches the driver unconverted", got: userIDArg(valuerID{1}), want: valuerID{1}},
		{name: "a [16]byte id reaches the driver unchanged", got: userIDArg(rawID{1}), want: rawID{1}},
		{name: "a uint64 with the high bit set reaches the driver unchanged", got: userIDArg(uint64(1 << 63)), want: uint64(1 << 63)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.got; got != tt.want {
				t.Fatalf("got %v (%T), want %v (%T)", got, got, tt.want, tt.want)
			}
		})
	}
}

// TestDecodeFields covers the parsing of the {"allow": [...]} column.
//
// The malformed case is the one that matters. A restriction that fails to parse must be
// an error, never an empty list read as "no restriction": that mistake turns a typo in a
// jsonb column into full field access, and nothing in the request looks wrong.
func TestDecodeFields(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr bool
	}{
		{name: "null column means unrestricted", raw: "", want: nil},
		{name: "allow list", raw: `{"allow":["id","total"]}`, want: []string{"id", "total"}},
		{name: "star marker is passed through", raw: `{"allow":["*"]}`, want: []string{grantz.AllFields}},
		{name: "empty object yields no fields", raw: `{}`, want: nil},
		{name: "malformed json errors", raw: `{"allow":`, wantErr: true},
		{name: "wrong type errors", raw: `{"allow":"id"}`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeFields([]byte(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("decodeFields(%q) = %v, want an error", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeFields(%q): %v", tt.raw, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// TestDecodeEffect: only the two spellings the schema's CHECK names pass. An older MySQL
// schema compared the CHECK without case or accents and took "DENY"; read back as an
// unknown effect, that deny was skipped and the role's allow won.
func TestDecodeEffect(t *testing.T) {
	for _, raw := range []string{"allow", "deny"} {
		if got, err := decodeEffect(raw); err != nil || string(got) != raw {
			t.Errorf("decodeEffect(%q) = %q, %v; want %q, nil", raw, got, err, raw)
		}
	}
	for _, raw := range []string{"DENY", "Allow", "dény", "deny ", ""} {
		if got, err := decodeEffect(raw); err == nil {
			t.Errorf("decodeEffect(%q) = %q, want an error", raw, got)
		}
	}
}

// TestDecodeScope: a scope is handed to the caller untouched, so the only job here is to
// parse it or fail loudly.
func TestDecodeScope(t *testing.T) {
	got, err := decodeScope([]byte(`{"company_id":12}`))
	if err != nil {
		t.Fatalf("decodeScope: %v", err)
	}
	if got["company_id"] != float64(12) {
		t.Fatalf("company_id = %v (%T), want 12", got["company_id"], got["company_id"])
	}

	if got, err := decodeScope(nil); err != nil || got != nil {
		t.Fatalf("nil column: got %v, %v; want nil, nil", got, err)
	}

	if _, err := decodeScope([]byte(`not json`)); err == nil {
		t.Fatal("malformed scope was accepted")
	}
}

// TestNewReturnsStore is a compile-time guarantee more than a test: it pins that Store
// satisfies grantz.Store, so a change to the interface breaks here rather than at the
// call site in someone else's project. Both engines return the same type; only the SQL
// behind it differs.
func TestNewReturnsStore(t *testing.T) {
	var _ grantz.Store = New(nil)
	var _ grantz.Store = NewMySQL(nil)
}
