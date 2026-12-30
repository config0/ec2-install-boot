//go:build !stage1

package main

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func roleTestCall(t *testing.T) (*world, *call) {
	t.Helper()
	w := newWorld(t)
	a, err := openAccount(t.Context(), fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	return w, &call{account: a, args: []string{"data/db/server"}, definition: "default", out: io.Discard}
}

func TestMembershipLock(t *testing.T) {
	w, c := roleTestCall(t)
	ctx := t.Context()
	var first string
	err := c.withMembershipLock(ctx, func() error {
		first = w.bucket()["membership.lock"]
		err := c.fresh().withMembershipLock(ctx, func() error {
			t.Fatal("second writer entered")
			return nil
		})
		if !errors.As(err, new(changedError)) || first == "" || w.bucket()["membership.lock"] != first {
			t.Fatalf("second writer changed lock or missed conflict: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("assignment failed")
	err = c.withMembershipLock(ctx, func() error {
		if w.bucket()["membership.lock"] == first {
			t.Error("reused token")
		}
		w.write("membership.lock", "another operator")
		return failed
	})
	if !errors.Is(err, failed) || !errors.As(err, new(changedError)) || w.bucket()["membership.lock"] != "another operator" {
		t.Fatalf("lost error or removed replacement lock: %v", err)
	}
}

func TestMembershipLockDenied(t *testing.T) {
	for _, op := range []string{"s3:PutObject", "s3:GetObject"} {
		t.Run(op, func(t *testing.T) {
			w, c := roleTestCall(t)
			w.Fail = func(call string) (int, string) {
				if call == op+" membership.lock" {
					return http.StatusForbidden, "AccessDenied"
				}
				return 0, ""
			}
			err := c.withMembershipLock(t.Context(), func() error {
				t.Fatal("unverified writer entered")
				return nil
			})
			_, locked := w.bucket()["membership.lock"]
			if err == nil || !strings.Contains(err.Error(), "membership.lock") || locked != (op == "s3:GetObject") {
				t.Fatalf("lock present %t, err %v", locked, err)
			}
		})
	}
}

func TestRoleCommands(t *testing.T) {
	w, c := roleTestCall(t)
	ctx := t.Context()
	role := c.args[0]
	before := w.bucket()
	if err := roleCreate(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := w.bucket()[roleFile(role)]; got != "DEFINITION=default\n" {
		t.Fatalf("created definition %q", got)
	}
	roles, err := c.roleCatalog(ctx)
	if err != nil || !regexp.MustCompile("^role-[0-9a-f]+$").MatchString(roles[role]) {
		t.Fatalf("created roles %v, %v", roles, err)
	}
	if err := roleCreate(ctx, c); err == nil {
		t.Fatal("created duplicate role")
	}
	// Cache the original before another operator sets a direct key.
	if _, err := c.read(ctx, roleFile(role)); err != nil {
		t.Fatal(err)
	}
	w.write(roleFile(role), "DEFINITION=default\nTRANSITION=kexec\n")
	w.write(definitionFile("base"), "")
	c.definition = "base"
	if err := roleSet(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := w.bucket()[roleFile(role)]; got != "DEFINITION=base\nTRANSITION=kexec\n" {
		t.Fatalf("updated definition %q", got)
	}
	out, err := jsonCommand(ctx, c.fresh(), roleList, nil)
	var rows []map[string]string
	if err != nil || json.Unmarshal(out, &rows) != nil || len(rows) != 2 {
		t.Fatalf("list %s, %v", out, err)
	}
	byRole := map[string]map[string]string{}
	for _, row := range rows {
		byRole[row["ROLE"]] = row
	}
	for _, want := range []map[string]string{
		{"ROLE": role, "ROLE_ID": roles[role], "DEFINITION": "base", "PROBLEM": ""},
		{"ROLE": webRole, "ROLE_ID": "role-web", "DEFINITION": "default", "PROBLEM": ""},
	} {
		if got := byRole[want["ROLE"]]; !maps.Equal(got, want) {
			t.Errorf("listed %v, want %v", got, want)
		}
	}
	var r refusal
	if err := roleDelete(ctx, c); !errors.As(err, &r) || !r.yes {
		t.Fatalf("missing confirmation: %v", err)
	}
	c.yes = true
	if err := roleDelete(ctx, c); err != nil {
		t.Fatal(err)
	}
	before[definitionFile("base")] = ""
	if got := w.bucket(); !maps.Equal(got, before) {
		t.Fatalf("after role delete got %v, want %v", got, before)
	}
}

func TestRoleSetInvalidSettings(t *testing.T) {
	w, c := roleTestCall(t)
	key := roleFile(c.args[0])
	w.write("teams/data/db/server/role-abc.id", "")
	for _, body := range []string{"TRANSITION=kexec\n", "DEFINITION=default\nTRANSITION=invalid\n"} {
		w.write(key, body)
		before := w.bucket()
		if err := roleSet(t.Context(), c); err == nil || !strings.Contains(err.Error(), key) || !maps.Equal(before, w.bucket()) {
			t.Fatalf("set over %q: %v, %v", body, err, w.bucket())
		}
	}
}

func TestRoleWritesRespectMembershipLock(t *testing.T) {
	w := newWorld(t)
	w.write("membership.lock", "another operator")
	w.refused("role create data/db/server --definition default", "membership.lock")
	w.write("teams/data/db/server/role-abc.id", "")
	w.write(roleFile("data/db/server"), "DEFINITION=default\n")
	w.refused("role set data/db/server --definition default", "membership.lock")
	w.refused("role delete data/db/server --yes", "membership.lock")
}

func TestRoleCreateInvalid(t *testing.T) {
	w, c := roleTestCall(t)
	w.write(definitionFile("broken"), "invalid")
	for _, pair := range [][2]string{{"Data/db/server", "default"}, {"data/db/server", "missing"}, {"data/db/server", "other/db/role"}, {"data/db/server", "broken"}} {
		c.args[0], c.definition = pair[0], pair[1]
		before := w.bucket()
		if err := roleCreate(t.Context(), c); err == nil || !maps.Equal(before, w.bucket()) {
			t.Fatalf("create %v: %v, %v", pair, err, w.bucket())
		}
	}
}

func TestRoleReferences(t *testing.T) {
	for _, marker := range []string{"assigned/data/db/server", "unassigned/data/db/server", "unassigned/data/db", "unassigned/data"} {
		t.Run(marker, func(t *testing.T) {
			w, c := roleTestCall(t)
			ctx := t.Context()
			c.yes = true
			w.PageSize = 1
			w.write("instances/i-1/status", "")
			key := instanceFile("i-2", marker)
			w.write(key, "")
			if strings.HasPrefix(marker, "assigned/") {
				w.write("used/i-2", "")
			}
			before := w.bucket()
			if err := roleCreate(ctx, c); err == nil || !strings.Contains(err.Error(), key) || !maps.Equal(before, w.bucket()) {
				t.Fatalf("attached orphan: %v, %v", err, w.bucket())
			}
			w.write(roleFile(c.args[0]), "DEFINITION=default\n")
			w.write("teams/data/db/server/role-abc.id", "")
			before = w.bucket()
			if err := roleDelete(ctx, c); err == nil || !strings.Contains(err.Error(), key) || !maps.Equal(before, w.bucket()) {
				t.Fatalf("orphaned reference: %v, %v", err, w.bucket())
			}
			if marker == "unassigned/data/db" {
				w.write(roleFile("data/db/client"), "DEFINITION=default\n")
				w.write("teams/data/db/client/role-def.id", "")
				if err := roleDelete(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRoleDeleteDeniedClaimRead(t *testing.T) {
	w, c := roleTestCall(t)
	if err := roleCreate(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	c.yes = true
	w.write("instances/i-1/unassigned", "")
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject used/i-1" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	before := w.bucket()
	if err := roleDelete(t.Context(), c); err == nil || !strings.Contains(err.Error(), "used/i-1") || !maps.Equal(before, w.bucket()) {
		t.Fatalf("unverified deletion: %v, %v", err, w.bucket())
	}
}

// A failed write leaves a role that nobody can use and that blocks no other machine.
// The same command again finishes the work.
func TestRolePartialWrite(t *testing.T) {
	for _, tc := range []struct{ op, suffix string }{
		{"s3:PutObject", ".id"}, {"s3:DeleteObject", "definition.env"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			w, c := roleTestCall(t)
			ctx := t.Context()
			w.write(definitionFile("base"), "TRANSITION=kexec")
			c.definition = "base"
			write := roleCreate
			if tc.op == "s3:DeleteObject" {
				if err := roleCreate(ctx, c); err != nil {
					t.Fatal(err)
				}
				c.yes = true
				write = roleDelete
			}
			w.Fail = func(call string) (int, string) {
				if strings.HasPrefix(call, tc.op+" teams/") && strings.HasSuffix(call, tc.suffix) {
					return http.StatusForbidden, "AccessDenied"
				}
				return 0, ""
			}
			err := write(ctx, c)
			for _, want := range []string{roleFile(c.args[0]), ".id", "AccessDenied"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("partial write: missing %q in %v", want, err)
				}
			}
			if _, locked := w.bucket()["membership.lock"]; locked {
				t.Fatal("kept verified lock after failed write")
			}
			roles, err := c.roleCatalog(ctx)
			if err != nil || roles[c.args[0]] != "" || roles[webRole] == "" {
				t.Fatalf("incomplete role: %v, %v", roles, err)
			}
			if out := w.ok("role list"); !strings.Contains(out, "incomplete role") {
				t.Errorf("role list hides the incomplete role:\n%s", out)
			}
			w.fails("check", "incomplete role")
			w.ok("instance install i-1 --disk 1 --yes")
			w.Fail = nil
			w.refused("definition delete base", roleFile(c.args[0]))
			if err := write(ctx, c); err != nil {
				t.Fatalf("retry: %v", err)
			}
			roles, err = c.roleCatalog(ctx)
			if err != nil || (roles[c.args[0]] != "") != (tc.op == "s3:PutObject") {
				t.Fatalf("after retry: %v, %v", roles, err)
			}
			w.has(roleFile(c.args[0]), tc.op == "s3:PutObject")
		})
	}
}

// A role that lost its definition keeps its ID when create finishes it.
func TestRoleCreateKeepsExistingID(t *testing.T) {
	w := newWorld(t)
	w.write("teams/data/db/server/role-abc.id", "")
	w.write("instances/i-2/assigned/data/db/server", "")
	w.write("used/i-2", "")
	w.ok("role create data/db/server --definition default")
	if out := w.ok("role list --json"); !strings.Contains(out, `"role-abc"`) {
		t.Fatalf("lost the role ID: %s", out)
	}
}

func TestHierarchyCommands(t *testing.T) {
	w := newWorld(t)
	const team, app, role = "ops", "ops/web", "ops/web/server"
	w.refused("application create "+app, "team ops has no teams/ops/.created_at")
	w.refused("role create "+role+" --definition default", "application ops/web has no teams/ops/web/.created_at")
	for _, bad := range []string{"team create Ops", "team create ops/web", "application create ops", "application create ops/web/x", "team create .created_at"} {
		w.refused(bad, "not a valid")
	}
	w.ok("team create " + team)
	created := w.bucket()[createdAtFile(team)]
	if seconds, err := strconv.ParseInt(strings.TrimSpace(created), 10, 64); err != nil || time.Since(time.Unix(seconds, 0)).Abs() > time.Minute {
		t.Fatalf("%s is %q", createdAtFile(team), created)
	}
	w.refused("team create "+team, "already exists")
	w.ok("application create " + app)
	w.ok("role create " + role + " --definition default")
	w.refused("team delete ops --yes", app)
	w.refused("application delete ops/web --yes", role)
	w.ok("role delete " + role + " --yes")
	w.has(createdAtFile(app), true)
	w.refused("application delete ops/web", "--yes")
	w.ok("application delete ops/web --yes")
	if got := w.bucket()[createdAtFile(team)]; got != created {
		t.Fatalf("the creation time changed from %q to %q", created, got)
	}
	w.ok("team delete ops --yes")

	// Existing roles work without markers. A read adds none, and only an explicit create does.
	before := w.bucket()
	for _, kind := range []string{"team", "application"} {
		var rows []map[string]any
		if err := json.Unmarshal([]byte(w.ok(kind+" list --json")), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[1]["EXISTS"] != false || rows[1]["CREATED_AT"] != "" || rows[0]["EXISTS"] != true {
			t.Fatalf("%s list: %v", kind, rows)
		}
	}
	if !maps.Equal(before, w.bucket()) {
		t.Fatal("a list changed the bucket")
	}
	w.ok("team create test")
	w.ok("application create test/app")
	w.refused("team delete test --yes", "test/app")
	w.refused("application delete test/app --yes", webRole)
}

func TestHierarchyAPI(t *testing.T) {
	u := newUI(t)
	u.refuses("/api/applications/create", `{"application":"ops/web"}`, "teams/ops/.created_at")
	u.want(u.call("POST", "/api/teams/create", `{"team":"ops"}`), http.StatusOK)
	u.want(u.call("POST", "/api/applications/create", `{"application":"ops/web"}`), http.StatusOK)
	u.refuses("/api/teams/delete", `{"team":"ops","yes":true}`, "ops/web")
	u.needsYes("/api/applications/delete", `{"application":"ops/web"}`)
	u.want(u.call("POST", "/api/applications/delete", `{"application":"ops/web","yes":true}`), http.StatusOK)
	if rows := u.jsonList("/api/teams"); len(rows) != 3 || rows[1]["TEAM"] != "ops" || rows[1]["EXISTS"] != true {
		t.Fatalf("teams: %v", rows)
	}
	u.badRequestNoSideEffects("POST", "/api/teams/create", `{"team":"ops/web"}`, "not a valid team")
}
