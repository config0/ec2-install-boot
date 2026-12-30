//go:build !stage1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

func (s *uiServer) membershipRoutes(mux *http.ServeMux) {
	route := func(method, path string, handler http.HandlerFunc) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method {
				w.Header().Set("Allow", method)
				writeAPIStatus(w, http.StatusMethodNotAllowed, fmt.Errorf("use %s for %s", method, path))
				return
			}
			handler(w, r)
		})
	}
	route(http.MethodGet, "/api/teams", func(w http.ResponseWriter, r *http.Request) {
		s.readJSON(w, r, teamList, nil)
	})
	route(http.MethodGet, "/api/applications", func(w http.ResponseWriter, r *http.Request) {
		s.readJSON(w, r, applicationList, nil)
	})
	route(http.MethodPost, "/api/teams/create", s.membershipWrite("team create", teamCreate, "team"))
	route(http.MethodPost, "/api/teams/delete", s.membershipWrite("team delete", teamDelete, "team", "yes"))
	route(http.MethodPost, "/api/applications/create", s.membershipWrite("application create", applicationCreate, "application"))
	route(http.MethodPost, "/api/applications/delete", s.membershipWrite("application delete", applicationDelete, "application", "yes"))
	route(http.MethodGet, "/api/roles", func(w http.ResponseWriter, r *http.Request) {
		s.readJSON(w, r, roleList, nil)
	})
	route(http.MethodGet, "/api/standby", func(w http.ResponseWriter, r *http.Request) {
		s.readJSON(w, r, standbyList, nil)
	})
	route(http.MethodPost, "/api/roles/create", s.membershipWrite("role create", roleCreate, "role", "definition"))
	route(http.MethodPost, "/api/roles/set", s.membershipWrite("role set", roleSet, "role", "definition"))
	route(http.MethodPost, "/api/roles/delete", s.membershipWrite("role delete", roleDelete, "role", "yes"))
	route(http.MethodPost, "/api/standby/enroll", s.membershipWrite("standby enroll", standbyEnroll, "id", "yes", "confirmation"))
	route(http.MethodPost, "/api/standby/reserve", s.membershipWrite("standby reserve", standbyReserve, "id", "pool", "yes", "confirmation"))
	route(http.MethodPost, "/api/standby/assign", s.membershipWrite("standby assign", standbyAssign, "role", "id", "yes", "confirmation"))
}

func (s *uiServer) membershipWrite(name string, fn func(context.Context, *call) error, fields ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var team, application, role, id, pool, definition, confirmation string
		var yes bool
		values := map[string]any{"team": &team, "application": &application, "role": &role, "id": &id, "pool": &pool, "definition": &definition, "yes": &yes, "confirmation": &confirmation}
		if err := decodeMembershipBody(r, fields, values); err != nil {
			writeAPIFail(w, err, "")
			return
		}
		if yes && slices.Contains(fields, "confirmation") && confirmation == "" {
			writeAPIFail(w, errors.New("yes requires confirmation from a standby preview"), "")
			return
		}
		args := []string{role}
		switch name {
		case "team create", "team delete":
			args = []string{team}
		case "application create", "application delete":
			args = []string{application}
		case "standby enroll":
			args = []string{id}
		case "standby reserve":
			args = []string{id, pool}
		case "standby assign":
			if id != "" {
				args = append(args, id)
			}
		}
		if err := validateMembershipArgs(name, args, definition); err != nil {
			writeAPIFail(w, err, "")
			return
		}
		s.writeCommand(w, r, fn, func(c *call) {
			c.args, c.definition, c.yes = args, definition, yes
			c.confirmation = confirmation
			c.typed = "ec2-install-boot " + name + " " + strings.Join(args, " ")
			if name == "standby assign" && id != "" {
				c.typed = "ec2-install-boot standby assign " + role + " --id " + id
			}
		})
	}
}

// Read each field once. In particular a second id or yes must never replace the
// instance or confirmation the operator supplied.
func decodeMembershipBody(r *http.Request, fields []string, values map[string]any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("bad JSON: expected an object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("bad JSON: %w", err)
		}
		key, _ := tok.(string)
		dst, ok := values[key]
		if !ok || !slices.Contains(fields, key) {
			return fmt.Errorf("bad JSON: unknown or repeated field %q", key)
		}
		delete(values, key)
		value, err := dec.Token()
		if err != nil {
			return fmt.Errorf("bad JSON: %w", err)
		}
		switch ptr := dst.(type) {
		case *string:
			v, ok := value.(string)
			if !ok || v == "" {
				return fmt.Errorf("%s must be a nonempty string", key)
			}
			*ptr = v
		case *bool:
			v, ok := value.(bool)
			if !ok {
				return fmt.Errorf("%s must be a boolean", key)
			}
			*ptr = v
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return errors.New("bad JSON: expected one complete object")
	}
	return nil
}
