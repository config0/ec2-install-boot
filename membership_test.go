package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestPoolRank(t *testing.T) {
	const role = "data/clickhouse/server"
	for pool, want := range map[string]int{
		"unassigned": 4, "unassigned/data": 3, "unassigned/data/clickhouse": 2,
		"unassigned/" + role: 1, "unassigned/data/clickhouse/keeper": 0,
		"unassigned/data/postgres": 0, "unassigned/database": 0, "unassigned/dat": 0,
		"unassigned/data/click": 0, "unassigned/data/clickhouse/serve": 0,
	} {
		if !validPool(pool) || poolRank(pool, role) != want {
			t.Errorf("%q: got %d, want %d", pool, poolRank(pool, role), want)
		}
	}
	for _, bad := range []string{"", "assigned", "Unassigned", "unassigned/", "unassigned/Data",
		"unassigned//data", "unassigned/.", "unassigned/..", "unassigned/" + role + "/extra"} {
		if validPool(bad) || poolRank(bad, role) != 0 {
			t.Errorf("accepted pool %q", bad)
		}
	}
	for _, bad := range []string{"data", "data/clickhouse", role + "/", role + "/extra",
		"data//server", "./clickhouse/server", "data/../server", "Data/clickhouse/server", "data/app/a b"} {
		if validRolePath(bad) || poolRank("unassigned", bad) != 0 {
			t.Errorf("accepted role %q", bad)
		}
	}
}

func TestRoleCatalog(t *testing.T) {
	const role = "data/clickhouse/server"
	const id = "teams/" + role + "/role-7b382c.id"
	def := roleFile(role)
	catalog := func(keys ...string) (hierarchy, error) {
		var entries []entry
		for _, key := range keys {
			entries = append(entries, entry{key: key})
		}
		return hierarchyFromListing(entries)
	}
	h, err := catalog("teams/", "teams/other/", "teams/data/other/", "teams/data/.created_at",
		"teams/data/clickhouse/.created_at", "teams/empty/.created_at", id, def)
	if err != nil {
		t.Fatal(err)
	}
	roles := h.roles
	if !h.markers["data"] || !h.markers["data/clickhouse"] || !h.markers["empty"] || len(h.markers) != 3 {
		t.Errorf("parent markers %v", h.markers)
	}
	if got, err := roles.resolve("role-7b382c"); got != role || err != nil {
		t.Errorf("resolve: %q, %v", got, err)
	}
	if _, err := roles.resolve("role-missing"); err == nil {
		t.Error("resolved unknown ID")
	}
	for _, pool := range []string{"unassigned/other", "unassigned/data/other", "unassigned/data/clickhouse/keeper"} {
		if err := roles.verifyPool(pool); err == nil {
			t.Errorf("verified %s without a role", pool)
		}
	}
	if err := (roleCatalog{}).verifyPool("unassigned"); err != nil {
		t.Error(err)
	}
	for _, bad := range [][]string{
		{def, id, "teams/" + role + "/role-other.id"},
		{def, id, "teams/data/clickhouse/keeper/role-7b382c.id"},
		{def, "teams/" + role + "/role-.id"}, {def, "teams/" + role + "/role-A.id"},
		{def, "teams/" + role + "/role-a-b.id"}, {def, id, id + "/"},
		{"teams/.created_at"}, {"teams/" + role + "/.created_at"}, {"teams/Data/.created_at"}, {"teams/data//.created_at"},
		{"teams/data/created_at"}, {"teams/data/.created_at/"}, {"teams/data/.created_at.bak"},
		{"teams/data//server/definition.env"}, {"teams/Data/app/server/role-1.id"},
	} {
		if got, err := catalog(bad...); got.roles != nil || err == nil || !strings.Contains(err.Error(), bad[len(bad)-1]) {
			t.Errorf("bad catalog %q: got %v, %v", bad, got, err)
		}
	}
}

func TestIncompleteRoleBlocksOnlyItself(t *testing.T) {
	const good, partial = "data/db/server", "data/db/client"
	for _, key := range []string{roleFile(partial), "teams/" + partial + "/role-2.id"} {
		h, err := hierarchyFromListing([]entry{{key: roleFile(good)}, {key: "teams/" + good + "/role-1.id"}, {key: key}})
		if err != nil {
			t.Fatal(err)
		}
		if _, incomplete := h.incomplete[partial]; !incomplete || len(h.incomplete) != 1 {
			t.Errorf("%s: incomplete %v", key, h.incomplete)
		}
		used := object{found: true}
		if m := classifyMembership("i-1", []string{"assigned/" + good}, used, h.roles); m.Problem != "" {
			t.Errorf("%s blocked an unrelated machine: %s", key, m.Problem)
		}
		if m := classifyMembership("i-1", []string{"assigned/" + partial}, used, h.roles); !strings.Contains(m.Problem, "incomplete") {
			t.Errorf("%s: used an incomplete role: %+v", key, m)
		}
		if _, err := h.roles.resolve("role-2"); err == nil {
			t.Errorf("%s: resolved an incomplete role", key)
		}
	}
}

func TestMembershipConflicts(t *testing.T) {
	const assigned = "assigned/t/a/r"
	roles := roleCatalog{"t/a/r": "role-1"}
	for _, other := range []string{"assigned", "assigned/t/a", "assigned/t/a/r/", "assigned/t//r",
		"assigned/t/a/s", "unassigned", "unassigned/t", "unassigned/", "unassigned-old",
		"ASSIGNED/t/a/r", "Unassigned/t", "/assigned/t/a/r", "./unassigned"} {
		names := []string{"status", assigned, other, "local"}
		m := classifyMembership("i-1", names, object{found: true}, roles)
		for _, part := range []string{"conflicting", assigned, other, "used/i-1"} {
			if !strings.Contains(m.Problem, part) {
				t.Errorf("%q: missing %q in %q", names, part, m.Problem)
			}
		}
		if _, _, warns := classifyRequest(names); len(warns) != 1 || !strings.Contains(warns[0], "local") {
			t.Errorf("%q: warnings %v", names, warns)
		}
	}
	for _, used := range []bool{false, true} {
		for _, names := range [][]string{nil, {"status"}, {"unassigned", "unassigned/t"}, {"assigned/t/a/r", "assigned/t/a/s", "unassigned/t", "unassigned/t/a"}} {
			if m := classifyMembership("i-1", names, object{found: used}, roles); m.Problem == "" || m.Used != used {
				t.Errorf("%q used=%t: %+v", names, used, m)
			}
		}
	}
}

func TestMembershipAcross160Requests(t *testing.T) {
	const role = "data/clickhouse/server"
	const assigned = "assigned/" + role
	roles := roleCatalog{role: "role-1"}
	var requests [][]string
	for _, hold := range []bool{false, true} {
		for boot := range classifyWantState {
			for install := range classifyWantState[boot] {
				for next := range classifyWantState[boot][install] {
					requests = append(requests, classifyNames(hold, boot, install, next))
				}
			}
		}
	}
	for _, tc := range []struct {
		markers []string
		used    bool
		problem string
	}{
		{[]string{"unassigned"}, false, ""},
		{[]string{"unassigned/data"}, false, ""},
		{[]string{"unassigned/data/clickhouse"}, false, ""},
		{[]string{"unassigned/" + role}, false, ""},
		{[]string{assigned}, true, ""},
		{nil, false, "missing membership"},
		{[]string{assigned, "unassigned"}, true, "conflicting"},
		{[]string{"assigned/data/"}, true, "invalid membership"},
		{[]string{"assigned/data/app/missing"}, true, "unknown"},
		{[]string{"unassigned/data/app"}, false, "no role"},
		{[]string{assigned}, false, "used/i-1"},
		{[]string{"unassigned"}, true, "used/i-1"},
		{nil, true, "used/i-1"},
	} {
		for _, req := range requests {
			want, wantErrs, _ := classifyRequest(req)
			names := append(req, tc.markers...)
			state, errs, warns := classifyRequest(names)
			if state != want || !slices.Equal(errs, wantErrs) || len(warns) != 0 {
				t.Fatalf("%q: got %d %v %v, want %d %v", names, state, errs, warns, want, wantErrs)
			}
			m := classifyMembership("i-1", names, object{found: tc.used}, roles)
			if m.Used != tc.used || (m.Problem == "") != (tc.problem == "") || !strings.Contains(m.Problem, tc.problem) {
				t.Fatalf("%q: got %+v, want %q", names, m, tc.problem)
			}
			if tc.problem == "" {
				expected := membership{Marker: tc.markers[0], Used: tc.used}
				if tc.used {
					expected.Role, expected.RoleID = role, "role-1"
				}
				if m != expected {
					t.Fatalf("%q: got %+v, want %+v", names, m, expected)
				}
			}
		}
	}
}

// The second list page can contain a key that a filesystem fake cannot represent.
func TestMembershipS3Reads(t *testing.T) {
	const marker = "instances/i-1/assigned/t/a/r"
	const roleID = "teams/t/a/r/role-1.id"
	const used = "used/i-1"
	for _, tc := range []struct {
		bad       string
		want      string
		readError bool
	}{
		{"", "", false},
		{marker, marker, false},
		{used, used, false},
		{roleID, roleID, true},
		{"folder", marker + "/", false},
		{"denied", used, true},
		{"page", "instances/i-1/", true},
	} {
		t.Run(tc.bad, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected %s", r.Method)
				}
				q := r.URL.Query()
				switch q.Get("prefix") {
				case "teams/":
					fmt.Fprintf(w, "<ListBucketResult><Contents><Key>%s</Key></Contents><Contents><Key>%s</Key></Contents></ListBucketResult>", roleID, roleFile("t/a/r"))
				case "instances/i-1/":
					if q.Get("continuation-token") == "" {
						fmt.Fprintf(w, "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>2</NextContinuationToken><Contents><Key>%s</Key></Contents></ListBucketResult>", marker)
					} else if tc.bad == "page" {
						w.WriteHeader(http.StatusForbidden)
					} else if tc.bad == "folder" {
						fmt.Fprintf(w, "<ListBucketResult><Contents><Key>%s/</Key></Contents></ListBucketResult>", marker)
					} else {
						fmt.Fprint(w, "<ListBucketResult/>")
					}
				default:
					key := strings.TrimPrefix(r.URL.Path, "/b/")
					switch key {
					case roleID, marker, used:
						if tc.bad == key {
							fmt.Fprint(w, "not empty")
						} else if tc.bad == "denied" && key == used {
							w.WriteHeader(http.StatusForbidden)
						}
					default:
						t.Errorf("unexpected read of %s", r.URL)
						w.WriteHeader(http.StatusForbidden)
					}
				}
			}))
			defer server.Close()
			b := newBucket(aws.Config{Region: "eu-west-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: &server.URL}, "b")
			roles, err := b.roleCatalog(t.Context())
			var m membership
			if err == nil {
				m, err = b.membership(t.Context(), "i-1", roles)
			}
			if tc.readError {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want error naming %q, got %v", tc.want, err)
				}
			} else if err != nil || (m.Problem == "") != (tc.want == "") || !strings.Contains(m.Problem, tc.want) || !m.Used {
				t.Fatalf("want problem %q, got %+v, %v", tc.want, m, err)
			}
		})
	}
}

func TestRoleCatalogListPages(t *testing.T) {
	for _, size := range []int{0, 1} {
		t.Run(fmt.Sprintf("last ID size %d", size), func(t *testing.T) {
			var pages atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("prefix") != "teams/" || q.Get("list-type") != "2" {
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				pages.Add(1)
				fmt.Fprint(w, "<ListBucketResult>")
				switch q.Get("continuation-token") {
				case "":
					fmt.Fprint(w, "<IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken>")
					for i := 1; i <= 3; i++ {
						fmt.Fprintf(w, "<Contents><Key>teams/t/a/r%d/definition.env</Key><Size>40</Size></Contents>", i)
						if i < 3 {
							fmt.Fprintf(w, "<Contents><Key>teams/t/a/r%d/role-%d.id</Key><Size>0</Size></Contents>", i, i)
						}
					}
				case "next":
					fmt.Fprintf(w, "<Contents><Key>teams/t/a/r3/role-3.id</Key><Size>%d</Size></Contents>", size)
				default:
					t.Errorf("unexpected page %s", r.URL)
				}
				fmt.Fprint(w, "</ListBucketResult>")
			}))
			defer server.Close()
			b := newBucket(aws.Config{Region: "eu-west-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: &server.URL}, "b")
			roles, err := b.roleCatalog(t.Context())
			if pages.Load() != 2 {
				t.Errorf("got %d list requests, want 2", pages.Load())
			}
			if size == 0 {
				if err != nil || len(roles) != 3 || roles["t/a/r3"] != "role-3" {
					t.Fatalf("got %v, %v", roles, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "teams/t/a/r3/role-3.id must be empty") {
				t.Fatalf("expected nonempty ID error, got %v", err)
			}
		})
	}
}
