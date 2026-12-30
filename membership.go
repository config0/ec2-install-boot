package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Marker is the complete name under instances/<id>/. Only an assignment has a Role.
// A Problem blocks use even when the marker or the claim is still visible.
type membership struct {
	Marker  string
	Role    string
	RoleID  string
	Used    bool
	Problem string
}

func roleFile(role string) string { return "teams/" + role + "/definition.env" }

// Component names follow the definition name convention in lowercase.
const roleComponent = `[a-z0-9][a-z0-9._-]*`

var (
	rolePathPattern   = regexp.MustCompile(`^` + roleComponent + `(/` + roleComponent + `){2}$`)
	poolPattern       = regexp.MustCompile(`^unassigned(/` + roleComponent + `){0,3}$`)
	roleIDFilePattern = regexp.MustCompile(`^role-[a-z0-9]+\.id$`)
)

func validRolePath(path string) bool { return rolePathPattern.MatchString(path) }
func validPool(pool string) bool     { return poolPattern.MatchString(pool) }

// Only recognition is case insensitive. Validate the original name, including any
// leading empty or dot segments, so a second malformed marker cannot hide as E7.
func membershipName(name string) bool {
	for {
		part, rest, more := strings.Cut(name, "/")
		if more && (part == "" || part == "." || part == "..") {
			name = rest
			continue
		}
		part = strings.ToLower(part)
		return strings.HasPrefix(part, "assigned") || strings.HasPrefix(part, "unassigned")
	}
}

// poolRank compares complete components. A caller must also verify the catalog.
func poolRank(pool, role string) int {
	if !validPool(pool) || !validRolePath(role) || !strings.HasPrefix("unassigned/"+role+"/", pool+"/") {
		return 0
	}
	return 4 - strings.Count(pool, "/")
}

// roleCatalog maps team/application/role to role ID. It holds only complete roles.
// Stage 1 checks the presence of definitions without reading them.
type roleCatalog map[string]string

// hierarchy is everything that a listing of teams/ says. A role without its ID or its
// definition is incomplete. It cannot be used, and it stops nobody who uses another role.
type hierarchy struct {
	roles      roleCatalog
	incomplete map[string]string // the role, and its ID when only the definition is missing
	markers    map[string]bool   // the team, or team/application, that has a .created_at
}

const createdAtName = ".created_at"

// parentPattern matches a team or a team/application.
var parentPattern = regexp.MustCompile(`^` + roleComponent + `(/` + roleComponent + `)?$`)

func createdAtFile(parent string) string { return "teams/" + parent + "/" + createdAtName }

func (b bucket) roleCatalog(ctx context.Context) (roleCatalog, error) {
	h, err := b.hierarchy(ctx)
	return h.roles, err
}

func (b bucket) hierarchy(ctx context.Context) (hierarchy, error) {
	entries, err := b.listObjects(ctx, "teams/", true)
	if err != nil {
		return hierarchy{}, err
	}
	h, err := hierarchyFromListing(entries)
	if err != nil {
		return hierarchy{}, err
	}
	// Some S3 fakes omit Size. Only read those IDs after validating all paths.
	for _, e := range entries {
		if e.size != nil || !strings.HasSuffix(e.key, ".id") {
			continue
		}
		o, err := b.read(ctx, e.key)
		if err != nil {
			return hierarchy{}, err
		}
		if err := checkEmptyMarker(e.key, o); err != nil {
			return hierarchy{}, err
		}
	}
	return h, nil
}

func hierarchyFromListing(entries []entry) (hierarchy, error) {
	h := hierarchy{roles: roleCatalog{}, incomplete: map[string]string{}, markers: map[string]bool{}}
	owners := map[string]string{}
	definitions := map[string]bool{}
	for _, e := range entries {
		name := strings.TrimPrefix(e.key, "teams/")
		// Ordinary console folders up to the role itself establish no scope.
		if name == "" || strings.HasSuffix(name, "/") && validPool("unassigned/"+strings.TrimSuffix(name, "/")) {
			continue
		}
		if parent, ok := strings.CutSuffix(name, "/"+createdAtName); ok && parentPattern.MatchString(parent) {
			h.markers[parent] = true
			continue
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 || !validRolePath(name[:i]) {
			return hierarchy{}, mistakef("invalid role path in %q", e.key)
		}
		role, file := name[:i], name[i+1:]
		if file == "definition.env" {
			definitions[role] = true
			continue
		}
		if !roleIDFilePattern.MatchString(file) {
			return hierarchy{}, mistakef("invalid role ID file %q", e.key)
		}
		if e.size != nil && *e.size != 0 {
			return hierarchy{}, mistakef("%s must be empty", e.key)
		}
		id := strings.TrimSuffix(file, ".id")
		if prior := h.roles[role]; prior != "" {
			return hierarchy{}, mistakef("multiple role IDs: teams/%s/%s.id and %s", role, prior, e.key)
		}
		if prior := owners[id]; prior != "" {
			return hierarchy{}, mistakef("duplicate role ID: %s and %s", prior, e.key)
		}
		owners[id] = e.key
		h.roles[role] = id
	}
	for role := range definitions {
		if h.roles[role] == "" {
			h.incomplete[role] = ""
		}
	}
	for role, id := range h.roles {
		if !definitions[role] {
			h.incomplete[role] = id
			delete(h.roles, role)
		}
	}
	return h, nil
}

// incompleteProblem says what a role lacks.
func incompleteProblem(role, id string) string {
	if id == "" {
		return fmt.Sprintf("incomplete role: %s has no role ID. Run role create again to finish it, or role delete", roleFile(role))
	}
	return fmt.Sprintf("incomplete role: teams/%s/%s.id is missing %s. Run role create again to finish it, or role delete", role, id, roleFile(role))
}

func (roles roleCatalog) resolve(id string) (string, error) {
	for role, got := range roles {
		if got == id {
			return role, nil
		}
	}
	return "", mistakef("no role in teams/ has ID %q", id)
}

func (roles roleCatalog) verifyRole(role string) (string, error) {
	if !validRolePath(role) || roles[role] == "" {
		return "", mistakef("unknown, incomplete or invalid role %q in teams/", role)
	}
	return roles[role], nil
}

func (roles roleCatalog) verifyPool(pool string) error {
	if !validPool(pool) {
		return mistakef("invalid pool %q", pool)
	}
	if pool == "unassigned" && roles != nil {
		return nil
	}
	for role := range roles {
		if poolRank(pool, role) > 0 {
			return nil
		}
	}
	return mistakef("no role in teams/ matches %q", pool)
}

func checkEmptyMarker(key string, o object) error {
	if !o.found {
		return mistakef("%s disappeared after listing", key)
	}
	if len(o.data) != 0 {
		return mistakef("%s must be empty", key)
	}
	return nil
}

// Always read the exact claim, including when there is no instance folder.
// Failed S3 calls are errors. Inconsistent objects are visible in Problem.
func (b bucket) membership(ctx context.Context, id string, roles roleCatalog) (membership, error) {
	entries, err := b.listObjects(ctx, instanceFile(id, ""), true)
	if err != nil {
		return membership{}, err
	}
	used, err := b.read(ctx, "used/"+id)
	if err != nil {
		return membership{}, err
	}
	m := classifyMembership(id, namesFromListing(id, entries), used, roles)
	if m.Problem != "" {
		return m, nil
	}
	key := instanceFile(id, m.Marker)
	o, err := b.read(ctx, key)
	if err != nil {
		return membership{}, err
	}
	if err := checkEmptyMarker(key, o); err != nil {
		m.Problem = err.Error()
	}
	return m, nil
}

func classifyMembership(id string, names []string, used object, roles roleCatalog) membership {
	m := membership{Used: used.found}
	var markers []string
	for _, name := range names {
		if membershipName(name) {
			markers = append(markers, name)
		}
	}
	claim := "used/" + id
	switch len(markers) {
	case 0:
		m.Problem = "missing membership under " + instanceFile(id, "")
	default:
		for i, name := range markers {
			markers[i] = instanceFile(id, name)
		}
		m.Problem = fmt.Sprintf("conflicting membership: %q", markers)
	case 1:
		m.Marker = markers[0]
		key := instanceFile(id, m.Marker)
		role, assigned := strings.CutPrefix(m.Marker, "assigned/")
		switch {
		case assigned && validRolePath(role):
			m.Role = role
			roleID, err := roles.verifyRole(role)
			m.RoleID = roleID
			if err != nil {
				m.Problem = fmt.Sprintf("%s: %v", key, err)
			} else if !m.Used {
				m.Problem = key + " is missing " + claim
			}
		case validPool(m.Marker):
			if m.Used {
				m.Problem = key + " conflicts with " + claim
			} else if err := roles.verifyPool(m.Marker); err != nil {
				m.Problem = fmt.Sprintf("%s: %v", key, err)
			}
		default:
			m.Problem = fmt.Sprintf("invalid membership marker %q", key)
		}
	}
	if m.Used && len(markers) != 1 {
		m.Problem += " with " + claim + " present"
	}
	if len(used.data) != 0 {
		if m.Problem != "" {
			m.Problem += ", "
		}
		m.Problem += claim + " must be empty"
	}
	return m
}
