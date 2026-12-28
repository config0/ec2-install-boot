package fakeaws

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func (s *Server) request(caller, method, key, body, condition string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/"+Bucket+"/"+key, strings.NewReader(body))
	r.Header.Set("Authorization", "Credential="+caller+"/test")
	r.Header.Set("X-Amz-Security-Token", "i-1")
	if condition == "*" {
		r.Header.Set("If-None-Match", "*")
	} else if condition != "" {
		r.Header.Set("If-Match", condition)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestMembershipPermissions(t *testing.T) {
	s := Server{Dir: t.TempDir(), Instances: map[string]*Instance{"i-1": New("")}}
	check := func(caller, method, key string, want int) {
		t.Helper()
		condition := ""
		if method == "PUT" {
			condition = "*"
		}
		if w := s.request(caller, method, key, "", condition); w.Code != want {
			t.Errorf("%s %s %s got %d, want %d", caller, method, key, w.Code, want)
		}
	}
	check(RoleKey, "GET", "", 200)
	check(OperatorKey, "GET", "", 200)
	if w := s.request(OperatorKey, "PUT", "membership.lock", "", ""); w.Code != 403 {
		t.Errorf("unconditional lock write got %d", w.Code)
	}
	for _, key := range []string{
		"instances/i-1/unassigned", "instances/i-1/unassigned/data",
		"instances/i-1/unassigned/data/db", "instances/i-1/unassigned/data/db/server",
		"instances/i-1/assigned/data/db/server", "teams/data/db/server/definition.env",
		"teams/data/db/server/role-abc.id", "used/i-1", "membership.lock",
	} {
		check(RoleKey, "PUT", key, 403)
		check(OperatorKey, "PUT", key, 200)
		check(OperatorKey, "GET", key, 200)
		if key == "membership.lock" {
			check(RoleKey, "GET", key, 403)
		} else {
			check(RoleKey, "GET", key, 200)
		}
		check(RoleKey, "DELETE", key, 403)
		check("other", "DELETE", key, 403)
		if key == "used/i-1" {
			check(OperatorKey, "DELETE", key, 403)
		} else {
			check(OperatorKey, "DELETE", key, 204)
		}
	}
	check(RoleKey, "GET", "used/i-2", 403)
	check(RoleKey, "GET", "instances/i-2/unassigned", 403)
	check("other", "PUT", "used/i-2", 403)
	check("other", "GET", "teams/data/db/server/definition.env", 403)
	check(OperatorKey, "DELETE", "instances/../unassigned/../used/i-1", 403)
	check(OperatorKey, "GET", "used/i-1", 200)
}

func TestReservationPrefix(t *testing.T) {
	s := Server{Dir: t.TempDir()}
	key := "instances/i-1/unassigned"
	for _, pair := range [][2]string{{key + "/data", key}, {key, key + "/data"}} {
		present, absent := pair[0], pair[1]
		if w := s.request(OperatorKey, "PUT", present, "", "*"); w.Code != 200 {
			t.Fatal(w.Code)
		}
		if w := s.request(OperatorKey, "GET", absent, "", ""); w.Code != 404 {
			t.Errorf("GET %s got %d", absent, w.Code)
		}
		s.request(OperatorKey, "DELETE", absent, "", "")
		if w := s.request(OperatorKey, "GET", present, "", ""); w.Code != 200 {
			t.Fatalf("lost %s", present)
		}
		s.request(OperatorKey, "DELETE", present, "", "")
	}
}

func TestConditionalMarkers(t *testing.T) {
	s := Server{Dir: t.TempDir()}
	for _, key := range []string{"used/i-1", "instances/i-1/hold", "membership.lock"} {
		results := make(chan int, 2)
		for range 2 {
			go func() { results <- s.request(OperatorKey, "PUT", key, "", "*").Code }()
		}
		a, b := <-results, <-results
		if !(a == 200 && b == 412 || a == 412 && b == 200) {
			t.Fatalf("create %s got %d and %d", key, a, b)
		}
		if key == "used/i-1" {
			continue
		}
		tag := s.request(OperatorKey, "GET", key, "", "").Header().Get("ETag")
		if tag == "" || s.request(OperatorKey, "DELETE", key, "", tag).Code != 204 {
			t.Fatalf("cannot release %s", key)
		}
		if s.request(OperatorKey, "PUT", key, "next owner", "*").Code != 200 ||
			s.request(OperatorKey, "DELETE", key, "", tag).Code != 412 ||
			s.request(OperatorKey, "GET", key, "", "").Body.String() != "next owner" {
			t.Fatalf("stale delete failed to protect %s", key)
		}
	}
}
