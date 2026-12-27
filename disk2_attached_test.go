//go:build !stage1

package main

import (
	"testing"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

// DISK2_ATTACHED is EC2 only. DISK2_DEFINITION and disk 2 settings still follow disk2Counts.
func TestInstanceDisk2AttachedVsDefinition(t *testing.T) {
	w := newWorld(t)
	w.write("definitions/web/definition.env", "TRANSITION=switchroot\n")

	w.Instances["i-att"] = fakeaws.New("web")
	w.Instances["i-att"].Volumes = append(w.Instances["i-att"].Volumes, "/dev/sdc")
	w.write("instances/i-att/disk2/definition.env", "DEFINITION=web\nTRANSITION=fly\nSTAGE2_IMAGE="+w.two+"\n")
	w.write("instances/i-att/status", "2026-06-01T12:00:00Z abc starts\nBOOT=disk2\nDISK1=\nDISK2="+w.two+"\n")

	attached := w.show("i-att")
	if attached["DISK2_ATTACHED"] != true {
		t.Errorf("attached: DISK2_ATTACHED = %v", attached["DISK2_ATTACHED"])
	}
	if attached["DISK2_DEFINITION"] != "web" {
		t.Errorf("attached: DISK2_DEFINITION = %v", attached["DISK2_DEFINITION"])
	}
	if attached["DISK2"] != w.two {
		t.Errorf("attached: installed DISK2 = %v", attached["DISK2"])
	}
	if attached["DISK2_TRANSITION"] != "fly" {
		t.Errorf("attached: TRANSITION from own file = %v", attached["DISK2_TRANSITION"])
	}
	if attached["DISK2_TRANSITION_FROM"] != "instances/i-att/disk2/definition.env" {
		t.Errorf("attached: TRANSITION provenance = %v", attached["DISK2_TRANSITION_FROM"])
	}

	w.Instances["i-det"] = fakeaws.New("web")
	w.write("instances/i-det/disk2/definition.env", "DEFINITION=web\nKERNEL_OPTIONS=on-detached\n")

	detached := w.show("i-det")
	if detached["DISK2_ATTACHED"] != false {
		t.Errorf("detached: DISK2_ATTACHED = %v", detached["DISK2_ATTACHED"])
	}
	if detached["DISK2_DEFINITION"] != "web" {
		t.Errorf("detached: DISK2_DEFINITION = %v", detached["DISK2_DEFINITION"])
	}
	if detached["DISK2_KERNEL_OPTIONS"] != "on-detached" {
		t.Errorf("detached: settings still from disk2 file = %v", detached["DISK2_KERNEL_OPTIONS"])
	}

	var list []map[string]any
	w.json("instance list", &list)
	byID := map[string]map[string]any{}
	for _, row := range list {
		byID[row["INSTANCE_ID"].(string)] = row
	}
	if byID["i-att"]["DISK2_ATTACHED"] != true || byID["i-att"]["DISK2_DEFINITION"] != "web" {
		t.Errorf("list attached row: %v", byID["i-att"])
	}
	if byID["i-det"]["DISK2_ATTACHED"] != false || byID["i-det"]["DISK2_DEFINITION"] != "web" {
		t.Errorf("list detached row: %v", byID["i-det"])
	}
	if byID["i-1"]["DISK2_ATTACHED"] != false || byID["i-1"]["DISK2_DEFINITION"] != nil {
		t.Errorf("list default machine without disk 2: DISK2_ATTACHED=%v DISK2_DEFINITION=%v",
			byID["i-1"]["DISK2_ATTACHED"], byID["i-1"]["DISK2_DEFINITION"])
	}
}
