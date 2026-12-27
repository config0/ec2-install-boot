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

	const attached = "i-aa"
	w.Instances[attached] = fakeaws.New("web")
	w.Instances[attached].Volumes = append(w.Instances[attached].Volumes, "/dev/sdc")
	w.write("instances/"+attached+"/disk2/definition.env", "DEFINITION=web\nSTAGE2_IMAGE="+w.two+"\n")
	w.write("instances/"+attached+"/status", statusBody(starts, "disk2", "", w.two))

	const attachedBroken = "i-ab"
	w.Instances[attachedBroken] = fakeaws.New("web")
	w.Instances[attachedBroken].Volumes = append(w.Instances[attachedBroken].Volumes, "/dev/sdc")
	w.write("instances/"+attachedBroken+"/disk2/definition.env", "broken\n")
	w.write("instances/"+attachedBroken+"/status", statusBody(starts, "disk2", "", w.two))

	const detached = "i-dd"
	w.Instances[detached] = fakeaws.New("web")
	w.write("instances/"+detached+"/disk2/definition.env", "DEFINITION=web\nKERNEL_OPTIONS=on-detached\n")

	assertDisk2 := func(t *testing.T, row map[string]any, label string, wantAttached bool, wantDef any, wantImage any, wantKern string) {
		t.Helper()
		if row["DISK2_ATTACHED"] != wantAttached {
			t.Errorf("%s: DISK2_ATTACHED = %v", label, row["DISK2_ATTACHED"])
		}
		if row["DISK2_DEFINITION"] != wantDef {
			t.Errorf("%s: DISK2_DEFINITION = %v", label, row["DISK2_DEFINITION"])
		}
		if wantImage != nil && row["DISK2"] != wantImage {
			t.Errorf("%s: DISK2 = %v", label, row["DISK2"])
		}
		if wantKern != "" && row["DISK2_KERNEL_OPTIONS"] != wantKern {
			t.Errorf("%s: DISK2_KERNEL_OPTIONS = %v", label, row["DISK2_KERNEL_OPTIONS"])
		}
	}

	assertDisk2(t, w.show(attached), "show attached", true, "web", w.two, "")
	assertDisk2(t, w.show(attachedBroken), "show attached broken file", true, nil, w.two, "")
	detachedRow := w.show(detached)
	assertDisk2(t, detachedRow, "show detached", false, "web", nil, "on-detached")

	var list []map[string]any
	w.json("instance list", &list)
	byID := map[string]map[string]any{}
	for _, row := range list {
		byID[row["INSTANCE_ID"].(string)] = row
	}
	assertDisk2(t, byID[attached], "list attached", true, "web", w.two, "")
	assertDisk2(t, byID[attachedBroken], "list attached broken file", true, nil, w.two, "")
	assertDisk2(t, byID[detached], "list detached", false, "web", nil, "on-detached")
	assertDisk2(t, byID["i-1"], "list default machine", false, nil, nil, "")
}
