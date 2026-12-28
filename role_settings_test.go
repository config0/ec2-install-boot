//go:build !stage1

package main

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

func TestRoleSettingsOrder(t *testing.T) {
	const role = "data/db/server"
	s := fakeS3{
		ownDisk1:                "DEFINITION=blue\nSTAGE1_IMAGE=disk:1",
		definitionFile("blue"):  "STAGE1_IMAGE=blue:1\nSTAGE2_IMAGE=blue:2",
		roleFile(role):          "DEFINITION=base\nSTAGE2_IMAGE=role:2\nKERNEL_OPTIONS=quiet",
		definitionFile("base"):  "STAGE1_IMAGE=base:1\nKERNEL_OPTIONS=debug\nTRANSITION=kexec",
		defaultFile:             "TRANSITION=switchroot\nSTAGE0_SCRIPTS=common.sh",
		scriptFile("common.sh"): "echo common",
	}
	want := map[string]setting{
		"STAGE1_IMAGE":   {"disk:1", ownDisk1},
		"STAGE2_IMAGE":   {"blue:2", definitionFile("blue")},
		"KERNEL_OPTIONS": {"quiet", roleFile(role)},
		"TRANSITION":     {"kexec", definitionFile("base")},
		"STAGE0_SCRIPTS": {"common.sh", defaultFile},
	}
	for disk, key := range []string{ownDisk1, ownDisk2} {
		if disk == 1 {
			want["STAGE1_IMAGE"] = setting{"base:1", definitionFile("base")}
			want["STAGE2_IMAGE"] = setting{"role:2", roleFile(role)}
		}
		guest, err := diskSettings(t.Context(), s, "i-1", role, disk+1)
		if err != nil || !maps.Equal(guest, want) {
			t.Errorf("%s guest got %v, %v, want %v", key, guest, err, want)
		}
		operator, err := lookupKeysAt(t.Context(), s, key, role)
		if err != nil || len(operator.mistakes()) != 0 || !maps.Equal(operator.found, want) {
			t.Errorf("%s operator got %+v, %v, want %v", key, operator, err, want)
		}
	}
}

func TestRoleSettingsRefuseBadReferences(t *testing.T) {
	const role = "data/db/server"
	if _, err := roleDefinitionName(t.Context(), fakeS3{}, role); !errors.As(err, new(mistake)) || !strings.Contains(err.Error(), roleFile(role)+" does not exist") {
		t.Errorf("missing role file got %v", err)
	}
	for _, bad := range []string{"data//server", "Data/db/server", "data/db/server/extra"} {
		s := fakeS3{roleFile(bad): "DEFINITION=base", definitionFile("base"): ""}
		if _, err := filesOf(t.Context(), s, ownDisk1, bad); !errors.As(err, new(mistake)) {
			t.Errorf("invalid role %q got %v", bad, err)
		}
	}
	for _, key := range []string{roleFile(role), ownDisk1} {
		for _, name := range []string{"other/app/worker", "..", "bad name", "missing"} {
			s := fakeS3{roleFile(role): "DEFINITION=base", definitionFile("base"): "", defaultFile: "TRANSITION=kexec"}
			s[key] = "DEFINITION=" + name
			if name != "missing" {
				s[definitionFile(name)] = ""
			}
			_, err := filesOf(t.Context(), s, ownDisk1, role)
			if !errors.As(err, new(mistake)) || !strings.Contains(err.Error(), key) {
				t.Errorf("%s DEFINITION=%q got %v", key, name, err)
			}
		}
	}
	for _, data := range []string{"", "STAGE1_IMAGE=repo:1", "S3 IS DOWN"} {
		s := fakeS3{roleFile(role): data, defaultFile: "TRANSITION=kexec"}
		_, err := filesOf(t.Context(), s, ownDisk1, role)
		if err == nil || errors.As(err, new(mistake)) != (data != "S3 IS DOWN") {
			t.Errorf("role file %q got %v", data, err)
		}
	}
}

func TestUnusedRoleProtectsSettings(t *testing.T) {
	w := newWorld(t)
	const role = "data/db/server"
	w.write("teams/"+role+"/role-abc123.id", "")
	w.write(roleFile(role), "DEFINITION=base\nSTAGE2_SCRIPTS=setup.sh")
	w.write(definitionFile("base"), "TRANSITION=kexec")
	w.write(scriptFile("setup.sh"), "echo setup")
	w.refused("definition delete base", role, "in use")
	w.refused("script delete setup.sh", roleFile(role), "STAGE2_SCRIPTS")
}

func TestPrepareDoesNotChangeRequest(t *testing.T) {
	state, errs, warns := classifyRequest([]string{"prepare", "disk1/install", "stray"})
	if state != 5 || len(errs) != 0 || len(warns) != 1 || !strings.Contains(warns[0], "stray") {
		t.Fatalf("state %d errors %v warnings %v", state, errs, warns)
	}
}
