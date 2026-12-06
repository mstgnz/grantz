package grantz

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Permission is one thing the system can do, declared in code.
//
// The catalogue lives in source rather than in the database on purpose: a typo becomes a
// compile error instead of a silent 403, a new capability shows up in code review, and
// every key is greppable. What an administrator edits is the mapping from roles to these
// keys, which is data and belongs in the database.
type Permission struct {
	// Key is "<resource>.<action>", e.g. "invoices.cancel".
	Key string
	// Description is shown in the admin UI that lists permissions.
	Description string
	// HasFields marks a permission for which field-level restrictions make sense.
	// "select" and "update" do; "delete" and business verbs like "cancel" do not, because
	// there is no field to restrict, the whole action either happens or it does not.
	HasFields bool
}

// The longest catalogue values, in characters: the varchar lengths of grantz_permissions in
// the MySQL schema files (TestPermissionLimitsMatchTheMySQLSchema). Postgres stores text and
// would take more, but a catalogue held to these syncs on either engine.
const (
	maxKeyLength         = 150
	maxResourceLength    = 100
	maxActionLength      = 50
	maxDescriptionLength = 500
)

// Resource is the part before the dot: "invoices" in "invoices.cancel".
func (p Permission) Resource() string {
	resource, _, _ := splitKey(p.Key)
	return resource
}

// Action is the part after the dot: "cancel" in "invoices.cancel".
func (p Permission) Action() string {
	_, action, _ := splitKey(p.Key)
	return action
}

// Validate checks what the kit can know before a database sees the permission: the key has
// the "<resource>.<action>" shape with no space around it, and no value is longer than its
// MySQL column.
func (p Permission) Validate() error {
	resource, action, err := splitKey(p.Key)
	if err != nil {
		return err
	}
	for _, v := range []struct {
		field string
		value string
		limit int
	}{
		{"key", p.Key, maxKeyLength},
		{"resource", resource, maxResourceLength},
		{"action", action, maxActionLength},
		{"description", p.Description, maxDescriptionLength},
	} {
		if n := utf8.RuneCountInString(v.value); n > v.limit {
			return fmt.Errorf("grantz: permission %q: the %s is %d characters, the limit is %d", p.Key, v.field, n, v.limit)
		}
	}
	return nil
}

// splitKey refuses space around the key rather than trimming it: a trimmed key would match
// a stored key the caller did not write, and an untrimmed one would be stored as written
// and never match.
func splitKey(key string) (resource, action string, err error) {
	if strings.TrimSpace(key) == "" {
		return "", "", errors.New("grantz: permission key is empty")
	}
	if strings.TrimSpace(key) != key {
		return "", "", fmt.Errorf("grantz: permission key %q has space around it", key)
	}
	resource, action, found := strings.Cut(key, ".")
	if !found || resource == "" || action == "" {
		return "", "", fmt.Errorf("grantz: permission key %q must be \"<resource>.<action>\"", key)
	}
	if strings.Contains(action, ".") {
		return "", "", fmt.Errorf("grantz: permission key %q has more than one dot", key)
	}
	return resource, action, nil
}

// Effect is what a user-level exception does to a permission. Any value other than
// EffectAllow counts as a deny.
type Effect string

const (
	// EffectAllow grants the permission even when no role carries it.
	EffectAllow Effect = "allow"
	// EffectDeny removes the permission even when a role carries it. Deny always wins.
	EffectDeny Effect = "deny"
)

// AllFields is the explicit "no restriction" marker inside a field allow-list.
const AllFields = "*"

// Grant is one resolved row on the way to a decision: either a role's permission or a
// user-level exception. The store returns these and the authorizer folds them into a
// single answer per key.
type Grant struct {
	Key    string
	Effect Effect
	// Fields is the allow-list for this grant. Nil means unrestricted. A list containing
	// AllFields also means unrestricted, and is how an administrator says so explicitly.
	Fields []string
	// Scope is the role's optional narrowing, handed back to the caller untouched.
	// The kit never interprets it: whether a record falls inside a scope is domain
	// knowledge, and putting that comparison here is how an authorization kit turns
	// into a query builder.
	Scope map[string]any
	// FromRole is false for a user-level exception. Only used to keep deny precedence
	// readable in tests and debugging output.
	FromRole bool
}

// Decision is the folded result for one permission key.
type Decision struct {
	Allowed bool
	// Fields is nil when every field is allowed.
	Fields []string
	// Scopes carries every scope that granted this permission. More than one role can
	// grant the same key with different scopes, and the caller decides how to combine
	// them; collapsing them here would silently widen or narrow access.
	Scopes []map[string]any
}

// fold turns the grants for one key into a decision.
//
// Precedence, fixed and not configurable:
//  1. any deny wins, whatever granted it, and so does any effect other than allow: a
//     Store can hand back a spelling the kit does not know, and skipping it as unknown
//     would let the allow beside it through;
//  2. otherwise any allow grants;
//  3. otherwise denied. Absence of a grant is a denial, never a default-open.
//
// Field lists from several allowing grants are unioned: holding two roles gives you the
// wider view, which is what "roles add up" means everywhere else. Scopes follow the same
// direction: an unscoped grant wins over the scoped ones beside it.
func fold(grants []Grant) Decision {
	decision := Decision{}
	unrestricted := false
	unscoped := false
	fieldSet := map[string]struct{}{}

	for _, g := range grants {
		if g.Effect != EffectAllow {
			return Decision{Allowed: false}
		}
	}

	// Every grant left is an allow.
	for _, g := range grants {
		decision.Allowed = true
		// An empty map counts as unscoped for the same reason an empty field list counts
		// as unrestricted: a scope narrows by its keys, and a scope with none narrows
		// nothing.
		if len(g.Scope) == 0 {
			unscoped = true
		} else {
			decision.Scopes = append(decision.Scopes, g.Scope)
		}
		if len(g.Fields) == 0 {
			unrestricted = true
			continue
		}
		for _, f := range g.Fields {
			if f == AllFields {
				unrestricted = true
				break
			}
			fieldSet[f] = struct{}{}
		}
	}

	// One unscoped grant drops the narrower scopes beside it. Keeping them would report
	// "only company 12" for a user who also holds a role over everything, and the caller
	// reads that list as the whole of their access: adding a role must never take access
	// away. Nil here is what Scopes documents as unrestricted.
	if unscoped {
		decision.Scopes = nil
	}

	if !decision.Allowed || unrestricted {
		return decision
	}

	decision.Fields = make([]string, 0, len(fieldSet))
	for f := range fieldSet {
		decision.Fields = append(decision.Fields, f)
	}
	return decision
}
