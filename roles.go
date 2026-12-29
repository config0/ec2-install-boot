//go:build !stage1

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	roles, err := c.roleCatalog(ctx)
	if err != nil {
		return err
	}
	var rows []record
	for _, role := range slices.Sorted(maps.Keys(roles)) {
		f, found, err := readFile(ctx, c.account, roleFile(role))
		if err == nil && !found {
			return fmt.Errorf("%s disappeared after listing", roleFile(role))
		}
		name := f.d["DEFINITION"]
		if err == nil {
			err = c.checkRoleDefinition(ctx, role, name)
		}
		problem := ""
		if err != nil {
			if !errors.As(err, new(mistake)) {
				return err
			}
			problem = err.Error()
		}
		rows = append(rows, record{{"ROLE", role}, {"ROLE_ID", roles[role]}, {"DEFINITION", name}, {"PROBLEM", problem}})
	}
	return c.printTable(rows)
}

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

func (c *call) writeRole(ctx context.Context, create bool) error {
	role := c.args[0]
	if !validRolePath(role) {
		return fmt.Errorf("invalid role %q, expected team/application/role", role)
	}
	return c.withMembershipLock(ctx, func() error {
		roles, err := c.roleCatalog(ctx)
		if err != nil {
			return err
		}
		id := roles[role]
		if create && id != "" {
			return fmt.Errorf("role %s already exists", role)
		}
		if !create && id == "" {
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
		if old.found == create || old.found && old.etag == "" {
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
		if err := c.checkRoleReferences(ctx, roles, ""); err != nil {
			return err
		}
		if create {
			var nonce [16]byte
			rand.Read(nonce[:])
			id = fmt.Sprintf("role-%x", nonce)
			if _, err := roles.resolve(id); err == nil {
				return fmt.Errorf("duplicate role ID %s", id)
			}
		}
		if err := c.put(ctx, key, []byte(d.String()), &old); err != nil {
			return err
		}
		if create {
			marker := "teams/" + role + "/" + id + ".id"
			if err := c.put(ctx, marker, nil, &object{}); err != nil {
				return fmt.Errorf("creating role %s with ID %s: wrote %s but could not confirm %s. Stop other writers and inspect both files: %w", role, id, key, marker, err)
			}
		}
		c.say("%s (%s): DEFINITION=%s", role, id, c.definition)
		return nil
	})
}

func roleDelete(ctx context.Context, c *call) error {
	role := c.args[0]
	if !validRolePath(role) {
		return fmt.Errorf("invalid role %q, expected team/application/role", role)
	}
	if !c.yes {
		return refusal{yes: true, msg: fmt.Sprintf("to delete role %s, repeat with --yes", role)}
	}
	return c.withMembershipLock(ctx, func() error {
		roles, err := c.roleCatalog(ctx)
		if err != nil {
			return err
		}
		id, err := roles.verifyRole(role)
		if err != nil {
			return err
		}
		if err := c.checkRoleReferences(ctx, roles, role); err != nil {
			return err
		}
		key := roleFile(role)
		marker := "teams/" + role + "/" + id + ".id"
		def, err := c.read(ctx, key)
		if err != nil {
			return err
		}
		owner, err := c.read(ctx, marker)
		if err != nil {
			return err
		}
		if !def.found || def.etag == "" || owner.etag == "" || len(owner.data) != 0 {
			return fmt.Errorf("cannot verify %s and %s before deletion", key, marker)
		}
		if err := c.deleteIfMatch(ctx, key, def.etag); err != nil {
			return err
		}
		delete(c.objects, key)
		if err := c.deleteIfMatch(ctx, marker, owner.etag); err != nil {
			return fmt.Errorf("deleted %s but could not confirm deletion of %s: %w", key, marker, err)
		}
		delete(c.objects, marker)
		c.say("%s (%s): deleted", role, id)
		return nil
	})
}
