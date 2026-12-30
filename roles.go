//go:build !stage1

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const membershipLockKey = "membership.lock"

// Role and standby writers share one lock. A failed create or readback may
// leave a lock in S3. Only the verified owner may try to remove it.
func (a *account) withMembershipLock(ctx context.Context, fn func() error) error {
	const key = membershipLockKey
	token := rand.Text()
	if err := a.put(ctx, key, []byte(token), &object{}); err != nil {
		return fmt.Errorf("cannot acquire %s, inspect it if it persists: %w", key, err)
	}
	lock, err := a.bucket.read(ctx, key)
	if err != nil {
		return fmt.Errorf("cannot verify %s, inspect it before retrying: %w", key, err)
	}
	if !lock.found || string(lock.data) != token || lock.etag == "" {
		return fmt.Errorf("cannot verify ownership of %s, inspect it before retrying", key)
	}
	clear(a.objects)
	err = fn()
	if unlock := a.deleteIfMatch(context.WithoutCancel(ctx), key, lock.etag); unlock != nil {
		return errors.Join(err, fmt.Errorf("cannot release %s, inspect it before retrying: %w", key, unlock))
	}
	return err
}

func (a *account) checkRoleDefinition(ctx context.Context, role, name string) error {
	if !validName.MatchString(name) {
		return mistakef("%s needs a shared DEFINITION name, got %q", roleFile(role), name)
	}
	key := definitionFile(name)
	if _, found, err := readFile(ctx, a, key); err != nil {
		return err
	} else if !found {
		return mistakef("%s names missing %s", roleFile(role), key)
	}
	return nil
}

func roleList(ctx context.Context, c *call) error {
	h, err := c.hierarchy(ctx)
	if err != nil {
		return err
	}
	ids := maps.Clone(h.roles)
	maps.Copy(ids, h.incomplete)
	var rows []record
	for _, role := range slices.Sorted(maps.Keys(ids)) {
		f, found, err := readFile(ctx, c.account, roleFile(role))
		_, incomplete := h.incomplete[role]
		if err == nil && !found && !incomplete {
			return fmt.Errorf("%s disappeared after listing", roleFile(role))
		}
		name := f.d["DEFINITION"]
		if err == nil && incomplete {
			err = mistake(incompleteProblem(role, ids[role]))
		} else if err == nil {
			err = c.checkRoleDefinition(ctx, role, name)
		}
		problem := ""
		if err != nil {
			if !errors.As(err, new(mistake)) {
				return err
			}
			problem = err.Error()
		}
		rows = append(rows, record{{"ROLE", role}, {"ROLE_ID", ids[role]}, {"DEFINITION", name}, {"PROBLEM", problem}})
	}
	return c.printTable(rows)
}

// A team is one path component and an application is two. Both exist through
// their .created_at. The checks and the writes are the same for both.
func parentKind(path string) string {
	if strings.Contains(path, "/") {
		return "application"
	}
	return "team"
}

func validParent(kind, path string) error {
	if !parentPattern.MatchString(path) || parentKind(path) != kind {
		return fmt.Errorf("%q is not a valid %s, expected %s in lowercase", path, kind,
			map[string]string{"team": "TEAM", "application": "TEAM/APPLICATION"}[kind])
	}
	return nil
}

// children are the paths directly below a team or an application, with or without
// their own marker or complete role.
func (h hierarchy) children(parent string) []string {
	found := map[string]bool{}
	add := func(path string) {
		if rest, ok := strings.CutPrefix(path, parent+"/"); ok {
			child, _, _ := strings.Cut(rest, "/")
			found[parent+"/"+child] = true
		}
	}
	for path := range h.markers {
		add(path)
	}
	for role := range h.roles {
		add(role)
	}
	for role := range h.incomplete {
		add(role)
	}
	return slices.Sorted(maps.Keys(found))
}

// requireParent never creates the parent. A path that roles already use still
// needs its own explicit create.
func (h hierarchy) requireParent(path string) error {
	parent := path[:strings.LastIndexByte(path, '/')]
	if h.markers[parent] {
		return nil
	}
	kind := parentKind(parent)
	return refusal{msg: fmt.Sprintf("%s %s has no %s. Create it first: ec2-install-boot %s create %s", kind, parent, createdAtFile(parent), kind, parent)}
}

// The marker's own time decides nothing. A path without one is listed with an empty time.
func (c *call) parentList(ctx context.Context, kind string) error {
	h, err := c.hierarchy(ctx)
	if err != nil {
		return err
	}
	paths := maps.Clone(h.markers)
	for _, set := range []map[string]string{h.roles, h.incomplete} {
		for role := range set {
			team, rest, _ := strings.Cut(role, "/")
			app, _, _ := strings.Cut(rest, "/")
			for _, path := range []string{team, team + "/" + app} {
				if !paths[path] {
					paths[path] = false
				}
			}
		}
	}
	for path := range h.markers {
		if team, _, app := strings.Cut(path, "/"); app && !paths[team] {
			paths[team] = false
		}
	}
	var rows []record
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if parentKind(path) != kind {
			continue
		}
		var created time.Time
		problem := ""
		if paths[path] {
			o, err := c.read(ctx, createdAtFile(path))
			if err != nil {
				return err
			}
			seconds, err := strconv.ParseInt(strings.TrimSpace(string(o.data)), 10, 64)
			if err != nil || seconds <= 0 {
				problem = createdAtFile(path) + " must hold the creation time in Unix epoch seconds"
			} else {
				created = time.Unix(seconds, 0).UTC()
			}
		}
		rows = append(rows, record{{strings.ToUpper(kind), path}, {"EXISTS", paths[path]}, {"CREATED_AT", created}, {"PROBLEM", problem}})
	}
	return c.printTable(rows)
}

func (c *call) parentCreate(ctx context.Context, kind string) error {
	path := c.args[0]
	if err := validParent(kind, path); err != nil {
		return err
	}
	return c.withMembershipLock(ctx, func() error {
		h, err := c.hierarchy(ctx)
		if err != nil {
			return err
		}
		if h.markers[path] {
			return fmt.Errorf("%s %s already exists", kind, path)
		}
		if kind == "application" {
			if err := h.requireParent(path); err != nil {
				return err
			}
		}
		key := createdAtFile(path)
		if err := c.put(ctx, key, fmt.Appendf(nil, "%d\n", time.Now().Unix()), &object{}); err != nil {
			return err
		}
		c.say("%s %s: created", kind, path)
		return nil
	})
}

func (c *call) parentDelete(ctx context.Context, kind string) error {
	path := c.args[0]
	if err := validParent(kind, path); err != nil {
		return err
	}
	if !c.yes {
		return refusal{yes: true, msg: fmt.Sprintf("to delete %s %s, repeat with --yes", kind, path)}
	}
	return c.withMembershipLock(ctx, func() error {
		h, err := c.hierarchy(ctx)
		if err != nil {
			return err
		}
		if !h.markers[path] {
			return fmt.Errorf("%s %s does not exist", kind, path)
		}
		if children := h.children(path); len(children) > 0 {
			return refusal{msg: fmt.Sprintf("cannot delete %s %s, it still has %s", kind, path, strings.Join(children, ", "))}
		}
		key := createdAtFile(path)
		o, err := c.read(ctx, key)
		if err != nil {
			return err
		}
		if !o.found || o.etag == "" {
			return changedError(key)
		}
		if err := c.deleteIfMatch(ctx, key, o.etag); err != nil {
			return err
		}
		delete(c.objects, key)
		c.say("%s %s: deleted", kind, path)
		return nil
	})
}

func teamList(ctx context.Context, c *call) error          { return c.parentList(ctx, "team") }
func teamCreate(ctx context.Context, c *call) error        { return c.parentCreate(ctx, "team") }
func teamDelete(ctx context.Context, c *call) error        { return c.parentDelete(ctx, "team") }
func applicationList(ctx context.Context, c *call) error   { return c.parentList(ctx, "application") }
func applicationCreate(ctx context.Context, c *call) error { return c.parentCreate(ctx, "application") }
func applicationDelete(ctx context.Context, c *call) error { return c.parentDelete(ctx, "application") }

// Check existing markers before creating a role too. Recreating a missing
// role must never silently give its old assignments a new ID.
func (a *account) checkRoleReferences(ctx context.Context, roles roleCatalog, removing string) error {
	entries, err := a.listObjects(ctx, "instances/", true)
	if err != nil {
		return err
	}
	remaining := maps.Clone(roles)
	delete(remaining, removing)
	for id, names := range folders(entries) {
		for name := range names {
			if !membershipName(name) {
				continue
			}
			key := instanceFile(id, name)
			if !validID.MatchString(id) {
				return mistakef("invalid instance ID in %s", key)
			}
			m, err := a.membership(ctx, id, roles)
			if err != nil {
				return err
			}
			if m.Problem != "" {
				return mistake(m.Problem)
			}
			if m.Marker != name {
				return changedError(key)
			}
			if removing != "" && (m.Role == removing || m.Role == "" && remaining.verifyPool(name) != nil) {
				return refusal{msg: fmt.Sprintf("cannot delete role %s, %s still needs it", removing, key)}
			}
		}
	}
	return nil
}

func roleCreate(ctx context.Context, c *call) error { return c.writeRole(ctx, true) }
func roleSet(ctx context.Context, c *call) error    { return c.writeRole(ctx, false) }

// writeRole publishes the role ID last. Until then the role is incomplete and nobody can
// use it. Another create finishes it, and keeps an ID that is already there.
func (c *call) writeRole(ctx context.Context, create bool) error {
	role := c.args[0]
	if !validRolePath(role) {
		return fmt.Errorf("invalid role %q, expected team/application/role", role)
	}
	return c.withMembershipLock(ctx, func() error {
		h, err := c.hierarchy(ctx)
		if err != nil {
			return err
		}
		id := h.roles[role]
		if create && id != "" {
			return fmt.Errorf("role %s already exists", role)
		}
		if create {
			if err := h.requireParent(role); err != nil {
				return err
			}
			id = h.incomplete[role]
		} else if id == "" {
			return fmt.Errorf("role %s does not exist", role)
		}
		if err := c.checkRoleDefinition(ctx, role, c.definition); err != nil {
			return err
		}
		key := roleFile(role)
		old, err := c.read(ctx, key)
		if err != nil {
			return err
		}
		if !create && !old.found || old.found && old.etag == "" {
			return changedError(key)
		}
		d := definition{}
		if old.found {
			d, err = parseDefinition(key, old.data, warnOnce)
			if err != nil {
				return err
			}
		}
		d["DEFINITION"] = c.definition
		known := maps.Clone(h.roles)
		if id != "" {
			known[role] = id
		}
		if err := c.checkRoleReferences(ctx, known, ""); err != nil {
			return err
		}
		needsID := create && id == ""
		if needsID {
			var nonce [16]byte
			rand.Read(nonce[:])
			id = fmt.Sprintf("role-%x", nonce)
		}
		if body := d.String(); !old.found || body != string(old.data) {
			if err := c.put(ctx, key, []byte(body), &old); err != nil {
				return err
			}
			delete(c.objects, key)
		}
		if needsID {
			marker := "teams/" + role + "/" + id + ".id"
			if err := c.put(ctx, marker, nil, &object{}); err != nil {
				return fmt.Errorf("creating role %s with ID %s: wrote %s but could not confirm %s. The role is not usable yet. Check role list, then run role create again: %w", role, id, key, marker, err)
			}
		}
		if err := c.verifyWrittenRole(ctx, role, id, d); err != nil {
			return err
		}
		c.say("%s (%s): DEFINITION=%s", role, id, c.definition)
		return nil
	})
}

func (c *call) verifyWrittenRole(ctx context.Context, role, id string, want definition) error {
	h, err := c.hierarchy(ctx)
	if err != nil {
		return fmt.Errorf("wrote role %s but could not verify it: %w", role, err)
	}
	o, err := c.bucket.read(ctx, roleFile(role))
	if err != nil {
		return fmt.Errorf("wrote role %s but could not verify it: %w", role, err)
	}
	if h.roles[role] != id || string(o.data) != want.String() {
		return fmt.Errorf("wrote role %s but S3 does not have the same role ID and definition. Stop other writers and check role list", role)
	}
	return nil
}

// roleDelete removes the ID first. An interrupted delete leaves an incomplete role
// that nobody can use, and another delete finishes it.
func roleDelete(ctx context.Context, c *call) error {
	role := c.args[0]
	if !validRolePath(role) {
		return fmt.Errorf("invalid role %q, expected team/application/role", role)
	}
	if !c.yes {
		return refusal{yes: true, msg: fmt.Sprintf("to delete role %s, repeat with --yes", role)}
	}
	return c.withMembershipLock(ctx, func() error {
		h, err := c.hierarchy(ctx)
		if err != nil {
			return err
		}
		id, incomplete := h.incomplete[role]
		known := maps.Clone(h.roles)
		if !incomplete {
			if id, err = h.roles.verifyRole(role); err != nil {
				return err
			}
		} else if id != "" {
			known[role] = id
		}
		if err := c.checkRoleReferences(ctx, known, role); err != nil {
			return err
		}
		var gone []string
		remove := func(key string) error {
			o, err := c.bucket.read(ctx, key)
			if err != nil {
				return err
			}
			if !o.found && incomplete {
				return nil
			}
			if !o.found || o.etag == "" {
				return fmt.Errorf("cannot verify %s before deletion", key)
			}
			if err := c.deleteIfMatch(ctx, key, o.etag); err != nil {
				if len(gone) > 0 {
					return fmt.Errorf("deleted %s but could not confirm deletion of %s. Run role delete again: %w", gone[0], key, err)
				}
				return err
			}
			delete(c.objects, key)
			gone = append(gone, key)
			return nil
		}
		if id != "" {
			if err := remove("teams/" + role + "/" + id + ".id"); err != nil {
				return err
			}
		}
		if err := remove(roleFile(role)); err != nil {
			return err
		}
		c.say("%s (%s): deleted", role, id)
		return nil
	})
}
