//go:build !stage1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

// world is one bucket, EC2, SSM and a registry, and the CLI of an operator with the rights of the README.
type world struct {
	*fakeaws.Server
	t        *testing.T
	one, two string // a stage 1 image and a stage 2 image that are in the registry
}

const defaultFile = "definitions/default/definition.env"

func strJSON(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

const ownDisk1 = "instances/i-1/disk1/definition.env"
const ownDisk2 = "instances/i-1/disk2/definition.env"
const ownRoot = "instances/i-1/definition.env"

// listRequestNames lists instances/<id>/ request file names in S3. Tests only.
func listRequestNames(ctx context.Context, self thisInstance) ([]string, error) {
	entries, err := self.listRequestEntries(ctx)
	if err != nil {
		return nil, err
	}
	return namesFromListing(self.id, entries), nil
}

const webRole = "test/app/web"

// newWorld starts i-1 already assigned. The role uses default until a test selects web.
func newWorld(t *testing.T) *world {
	w := &world{Server: &fakeaws.Server{Dir: t.TempDir(), Instances: map[string]*fakeaws.Instance{}}, t: t}
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL": "http://" + serve(t, w.ServeHTTP), "AWS_REGION": "eu-west-1", "AWS_PROFILE": "",
		"AWS_ACCESS_KEY_ID": fakeaws.OperatorKey, "AWS_SECRET_ACCESS_KEY": "s", "AWS_SESSION_TOKEN": "",
		"AWS_CONFIG_FILE": "/none", "AWS_SHARED_CREDENTIALS_FILE": "/none", "EC2_INSTALL_BOOT_BUCKET": fakeaws.Bucket,
	} {
		t.Setenv(name, value)
	}
	registry := serve(t, newRegistry().ServeHTTP)
	w.one, w.two = push(t, registry+"/os:1-stage1"), push(t, registry+"/os:1")
	w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.write("teams/"+webRole+"/role-web.id", "")
	w.write(roleFile(webRole), "DEFINITION=default\n")
	for _, parent := range []string{"data", "data/db"} {
		w.write(createdAtFile(parent), "1790000000\n")
	}
	w.addAssigned("i-1")
	return w
}

func (w *world) addAssigned(id string) {
	w.Instances[id] = fakeaws.New("")
	w.write("instances/"+id+"/assigned/"+webRole, "")
	w.write("used/"+id, "")
}

func (w *world) webTemplate(body string) {
	w.write(definitionFile("web"), body)
	w.write(roleFile(webRole), "DEFINITION=web\n")
}

// testInstall is an install request for the images one and two.
func testInstall(one, two string) string {
	i := installation{ID: "11111111-2222-4333-8444-555555555555", Stage1Image: one, Stage2Image: two}
	for _, f := range []struct {
		image  string
		digest *string
	}{{one, &i.Stage1Digest}, {two, &i.Stage2Digest}} {
		*f.digest = "sha256:" + strings.Repeat("0", 64)
		if strings.HasPrefix(f.image, "127.0.0.1:") {
			if digest, err := lookup(context.Background(), f.image); err == nil {
				*f.digest = digest
			}
		}
	}
	return string(i.bytes())
}

// write writes an object by hand, as an operator without the CLI does. An install request without
// content gets an identity with the default images. Use a line break for an empty one.
func (w *world) write(key, content string) {
	w.t.Helper()
	if content == "" && (strings.HasSuffix(key, "/disk1/install") || strings.HasSuffix(key, "/disk2/install")) {
		content = testInstall(w.one, w.two)
	}
	name := filepath.Join(w.Dir, key)
	if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, []byte(content), 0o644)); err != nil {
		w.t.Fatal(err)
	}
}

// aged is write, some time ago.
func (w *world) aged(key, content string, ago time.Duration) {
	w.t.Helper()
	w.write(key, content)
	at := time.Now().Add(-ago)
	if err := os.Chtimes(filepath.Join(w.Dir, key), at, at); err != nil {
		w.t.Fatal(err)
	}
}

// bucket is every object with its content.
func (w *world) bucket() map[string]string {
	all := map[string]string{}
	err := filepath.WalkDir(w.Dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(name)
		key, _ := filepath.Rel(w.Dir, name)
		all[key] = string(data)
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return all
}

func (w *world) run(line string, want []string) (string, error) {
	w.t.Helper()
	var out strings.Builder
	err := run(strings.Fields(line), &out)
	for _, s := range want {
		if text := fmt.Sprint(out.String(), err); !strings.Contains(text, s) {
			w.t.Errorf("%s: the output has no %q:\n%s", line, s, text)
		}
	}
	return out.String(), err
}

// ok runs a command line that must work. Its output must have each of want.
func (w *world) ok(line string, want ...string) string {
	w.t.Helper()
	out, err := w.run(line, want)
	if err != nil {
		w.t.Fatalf("%s: %v\n%s", line, err, out)
	}
	return out
}

// fails runs a command line that must fail. Its output or its error must have each of want.
func (w *world) fails(line string, want ...string) {
	w.t.Helper()
	if out, err := w.run(line, want); err == nil {
		w.t.Errorf("%s: no error, want %q\n%s", line, want, out)
	} else if errors.As(err, new(unreachableError)) {
		w.t.Errorf("%s: a command of the operator must never end with status 75", line)
	}
}

// refused is fails, with the bucket as it was and no reboot.
func (w *world) refused(line string, want ...string) {
	w.t.Helper()
	before := w.bucket()
	w.Calls()
	w.fails(line, want...)
	if after := w.bucket(); !maps.Equal(before, after) {
		w.t.Errorf("%s changed the bucket:\n%v\n%v", line, before, after)
	}
	w.rebooted(line)
}

// rebooted checks which instances were rebooted since the last look at the calls.
func (w *world) rebooted(line string, want ...string) {
	w.t.Helper()
	var got []string
	for _, call := range w.Calls() {
		if id, ok := strings.CutPrefix(call, "ec2:RebootInstances "); ok {
			got = append(got, id)
		}
	}
	if !slices.Equal(got, want) {
		w.t.Errorf("%s rebooted %v, want %v", line, got, want)
	}
}

// json runs a command line with --json.
func (w *world) json(line string, to any) {
	w.t.Helper()
	if out := w.ok(line + " --json"); json.Unmarshal([]byte(out), to) != nil {
		w.t.Fatalf("%s: not the JSON it should be:\n%s", line, out)
	}
}

func (w *world) show(id string) map[string]any {
	w.t.Helper()
	var r map[string]any
	w.json("instance show "+id, &r)
	return r
}

func (w *world) has(key string, want bool) {
	w.t.Helper()
	if _, ok := w.bucket()[key]; ok != want {
		w.t.Errorf("%s is in the bucket: %v, want %v", key, ok, want)
	}
}

func TestHelp(t *testing.T) {
	w := newWorld(t)
	if got := w.ok("--help"); got != usagePage() {
		t.Errorf("--help is not the usage page:\n%s", got)
	}
	for _, c := range commands {
		w.ok(c.name+" --help", "\n  "+c.name)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "```\n"+usagePage()+"```\n") {
		t.Errorf("the usage block of the README is not the output of --help, which is:\n%s", usagePage())
	}
	w.ok("version", "unknown")
}

func TestWrongCommandLines(t *testing.T) {
	w := newWorld(t)
	for line, want := range map[string]string{
		"":                                       "usage:",
		"instance":                               `unknown command "instance"`,
		"instance stop i-1":                      `unknown command "instance stop"`,
		"instance show":                          "wrong number of arguments",
		"instance show i-1 i-2":                  "wrong number of arguments",
		"instance show web":                      `"web" is not a valid instance name`,
		"instance hold i-1 i-2/../x":             "is not a valid instance name",
		"instance show i-1 --yes":                "flag provided but not defined",
		"definition set default":                 "needs a key to set",
		"definition create a/b --stage1-image x": `"a/b" is not a valid definition name`,
		"definition set default --transition boot":        "it must be switchroot or kexec",
		"definition set default --stage2-image UPPER/x":   "--stage2-image",
		"definition set default --stage0-script fix.sh":   "flag provided but not defined",
		"definition set default --stage0-scripts a.sh":    "--stage0-scripts: scripts/a.sh does not exist",
		"instance set i-1 --stage2-scripts a.sh":          "--stage2-scripts: scripts/a.sh does not exist",
		"instance set i-1 --definition db":                "definitions/db/definition.env does not exist",
		"instance boot i-1 --disk 1 --disk 2":             "give --disk only once",
		"instance boot i-1":                               "needs --disk",
		"instance boot i-1 --disk 9":                      "--disk must be 0, 1 or 2",
		"instance boot i-1 --disk 1 --boot 2":             "flag provided but not defined",
		"instance set i-1 --disk 0 --definition db":       "--disk must be 1 or 2",
		"instance install i-1":                            "needs --disk",
		"instance install i-1 --disk 1,1":                 "--disk must be 1, 2 or 1,2",
		"instance install i-1 --disk 2,1":                 "--disk must be 1, 2 or 1,2",
		"instance install i-1 --disk 9":                   "--disk must be 1, 2 or 1,2",
		"instance install i-1 --disk 1 --disk 2":          "give --disk only once",
		"instance install i-1 --boot 0":                   "--boot must be 1 or 2",
		"instance install i-1 --disk 1 --boot 1 --boot 2": "give --boot only once",
		"instance local i-1":                              `unknown command "instance local"`,
		"instance clear-local i-1":                        `unknown command "instance clear-local"`,
		"instance clear-install i-1":                      `unknown command "instance clear-install"`,
		"self status done":                                "the status is runs, stays or starts",
	} {
		w.refused(line, want)
	}
	t.Setenv("EC2_INSTALL_BOOT_BUCKET", "")
	w.refused("instance list", "no bucket")
	w.ok("instance list --bucket "+fakeaws.Bucket, "i-1")
	w.refused("instance list --bucket other", "NoSuchBucket", "Check --bucket")
	t.Setenv("AWS_REGION", "")
	w.refused("instance list --bucket "+fakeaws.Bucket, "no AWS region")
}

func TestDefinition(t *testing.T) {
	w := newWorld(t)
	const web = "definitions/web/definition.env"
	w.refused("definition set web --transition kexec", "definition create web")
	w.ok("definition create web --stage2-image "+w.two+" --transition kexec", "web: STAGE2_IMAGE (not set) -> "+w.two, "the next install")
	w.refused("definition create web --transition kexec", "definition set web")
	w.webTemplate(w.bucket()[web] + "# by hand\n")
	w.ok("definition set web --stage1-image "+w.one, "STAGE1_IMAGE (not set) -> "+w.one)
	w.ok("definition set web --transition=", "TRANSITION kexec -> (not set)", "the next install")
	if got, want := w.bucket()[web], "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n"; got != want {
		t.Errorf("%s is\n%s, want\n%s", web, got, want)
	}
	w.ok("definition set web --stage1-image=", "warning: STAGE1_IMAGE comes from "+defaultFile+" and STAGE2_IMAGE from "+web)
	w.ok("definition show web", "STAGE1_IMAGE="+w.one+"\nSTAGE1_IMAGE_FROM="+defaultFile, "STAGE2_IMAGE_FROM="+web, "TRANSITION=switchroot\n")
	var names []string
	if w.json("definition list", &names); !slices.Equal(names, []string{"default", "web"}) {
		t.Errorf("definition list is %v", names)
	}
	w.refused("definition show db", "does not exist")

	// The role still needs web after the disk selects db.
	w.refused("definition delete web", "in use by i-1 (disk 1)", "instance set i-1 --disk 1 --definition OTHER")
	w.write("definitions/db/definition.env", "TRANSITION=kexec\n")
	w.ok("instance set i-1 --definition db")
	w.refused("definition delete web", roleFile(webRole), "role set "+webRole)
	w.write(roleFile(webRole), "DEFINITION=db\n")
	w.ok("definition delete web", "web: deleted")
	w.has(web, false)
	w.refused("definition delete web", "does not exist")
	w.refused("definition delete default", "in use by i-1", "definitions/default/definition.env is read for keys", "It cannot be deleted")

	// Two operators at the same time: the second one is told, and the first change stays.
	first := "TRANSITION=switchroot\n"
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject definitions/db/definition.env" {
			w.write("definitions/db/definition.env", first)
		}
		return 0, ""
	}
	w.fails("definition set db --stage2-image "+w.two, "somebody else changed definitions/db/definition.env")
	if got := w.bucket()["definitions/db/definition.env"]; got != first {
		t.Errorf("the change of the first operator is lost: %s", got)
	}
	for status, code := range map[int]string{409: "ConditionalRequestConflict", 412: "PreconditionFailed", 404: "NoSuchKey"} {
		w.Fail = func(call string) (int, string) {
			if strings.HasPrefix(call, "s3:PutObject") {
				return status, code
			}
			return 0, ""
		}
		w.refused("definition set db --stage2-image "+w.two, "somebody else changed")
	}
}

func TestKernelOptions(t *testing.T) {
	w := newWorld(t)
	const web = "definitions/web/definition.env"
	const own = ownDisk1
	opts := "isolcpus=2-7 nohz_full=2-7"
	runArgv := func(want string, args ...string) string {
		w.t.Helper()
		all := args
		var out strings.Builder
		if err := run(all, &out); err != nil {
			w.t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		if want != "" && !strings.Contains(out.String(), want) {
			w.t.Fatalf("%v: output has no %q:\n%s", args, want, out.String())
		}
		return out.String()
	}
	w.ok("definition create web --stage2-image "+w.two, "web:")
	w.write(roleFile(webRole), "DEFINITION=web\n")
	setOut := runArgv("KERNEL_OPTIONS (not set) -> "+opts, "definition", "set", "web", "--kernel-options", opts)
	if !strings.Contains(setOut, "when the memory OS next selects the disk") {
		t.Fatalf("definition set --kernel-options: no timing line:\n%s", setOut)
	}
	if got := w.bucket()[web]; got != "STAGE2_IMAGE="+w.two+"\nKERNEL_OPTIONS="+opts+"\n" {
		t.Errorf("%s is\n%s", web, got)
	}
	w.ok("definition set web --kernel-options=", "KERNEL_OPTIONS "+opts+" -> (not set)", "when the memory OS next selects the disk")
	if strings.Contains(w.bucket()[web], "KERNEL_OPTIONS") {
		t.Errorf("empty --kernel-options should remove the key: %s", w.bucket()[web])
	}
	for _, bad := range []string{`a"b`, `a$b`, `a\b`} {
		before := w.bucket()
		w.refused("definition set web --kernel-options="+bad, "KERNEL_OPTIONS must not")
		if !maps.Equal(before, w.bucket()) {
			t.Errorf("--kernel-options %q wrote to the bucket", bad)
		}
	}
	before := w.bucket()
	var out strings.Builder
	if err := run([]string{"definition", "set", "web", "--kernel-options", "a\nb"}, &out); err == nil || !strings.Contains(fmt.Sprint(out.String(), err), "KERNEL_OPTIONS must not") {
		t.Errorf("newline in kernel options: %v\n%s", err, out.String())
	}
	if !maps.Equal(before, w.bucket()) {
		t.Errorf("newline in --kernel-options wrote to the bucket")
	}

	runArgv("", "definition", "set", "web", "--kernel-options", opts)
	w.refused("instance set i-1 --kernel-options=x\"y", "KERNEL_OPTIONS must not")
	runArgv("KERNEL_OPTIONS (not set) -> "+opts, "instance", "set", "i-1", "--kernel-options", opts)
	show := w.ok("instance show i-1", "DISK1_KERNEL_OPTIONS="+opts+"\nDISK1_KERNEL_OPTIONS_FROM="+ownDisk1)
	if !strings.Contains(show, opts) {
		t.Errorf("instance show:\n%s", show)
	}
	w.ok("instance set i-1 --kernel-options=", "KERNEL_OPTIONS "+opts+" -> (not set)")
	if strings.Contains(w.bucket()[own], "KERNEL_OPTIONS") {
		t.Errorf("instance file still has KERNEL_OPTIONS: %s", w.bucket()[own])
	}
}

func TestScriptsOf(t *testing.T) {
	for list, want := range map[string][]string{
		"":                       nil,
		"50-install.sh":          {"50-install.sh"},
		"50-b.sh,10-a.sh,9-c.sh": {"10-a.sh", "50-b.sh", "9-c.sh"}, // bytes, not numbers
		"10-a,10-B,10_c,10-a":    {"10-B", "10-a", "10_c"},         // "B" comes before "a", and each script runs once
	} {
		if got, err := scriptsOf(list); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q gives %q, %v, want %q", list, got, err, want)
		}
	}
	for _, bad := range []string{" ", ",", "a.sh,", ",a.sh", "a.sh,,b.sh", "a.sh, b.sh", "a.sh b.sh", "a.sh;b.sh", "../a.sh", "x/a.sh", ".a.sh", "-a.sh", "*", "ä.sh"} {
		if got, err := scriptsOf(bad); err == nil {
			t.Errorf("%q gives %q, want an error", bad, got)
		}
	}
}

func TestScript(t *testing.T) {
	w := newWorld(t)
	local := func(content string) string {
		name := filepath.Join(t.TempDir(), "x")
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	const v1, v2 = "#!/bin/sh\necho 1\n", "#!/bin/sh\necho 2\n"
	w.refused("script set fix.sh "+local(" \n"), "is empty")
	w.refused("script set fix.sh "+local("#!/bin/sh\r\necho\r\n"), "Windows line ends")
	w.ok("script set fix.sh "+local(v1), "written to scripts/fix.sh. It is named by: no file", "at the next install of each disk that names it")
	w.ok("script set fix.sh "+local(v1), "has this content already")
	w.write("scripts/10-disk.sh", v1)
	w.ok("definition set default --stage0-scripts fix.sh,10-disk.sh", "the next install")
	w.refused("definition set default --stage0-scripts fix.sh,", `--stage0-scripts: "" is not the name of a script`)
	w.refused("definition set default --stage0-scripts fix.sh,gone.sh", "scripts/gone.sh does not exist")
	w.refused("script set fix.sh "+local(v2), "has other content, and is named by: "+defaultFile+" (STAGE0_SCRIPTS)", "--yes")
	w.ok("script set fix.sh " + local(v2) + " --yes")
	if got := w.ok("script show fix.sh"); got != v2 {
		t.Errorf("script show is %q", got)
	}
	w.ok("script list", "10-disk.sh\nfix.sh\n")
	w.refused("script show other.sh", "does not exist")
	w.refused("script delete fix.sh", "is named by "+defaultFile+" (STAGE0_SCRIPTS)")

	// An instance's list takes the place of the definition's list.
	const own = ownDisk1
	w.ok("definition set default --stage2-scripts fix.sh,10-disk.sh", "the next install")
	w.ok("instance set i-1 --stage2-scripts 10-disk.sh", "Next boot: stays in the memory OS")
	show := w.ok("instance show i-1",
		"DISK1_STAGE0_SCRIPTS=fix.sh,10-disk.sh\nDISK1_STAGE0_SCRIPTS_FROM="+defaultFile+"\nDISK1_STAGE0_SCRIPTS_ORDER=10-disk.sh,fix.sh\n",
		"DISK1_STAGE2_SCRIPTS=10-disk.sh\nDISK1_STAGE2_SCRIPTS_FROM="+own+"\nDISK1_STAGE2_SCRIPTS_ORDER=10-disk.sh\n", "STATE=2\n")
	if !strings.Contains(show, "\nERRORS=\n") {
		t.Errorf("there is no problem:\n%s", show)
	}
	w.ok("definition show default", "STAGE2_SCRIPTS_ORDER=10-disk.sh,fix.sh\n")

	w.ok("instance install i-1 --disk 1")
	w.refused("instance reboot i-1", "a pending install", "would wipe disk 1", "instance boot i-1 --disk 0")
	w.ok("instance reboot i-1 --yes")
	w.rebooted("reboot with pending wipe", "i-1")
	w.ok("instance boot i-1 --disk 0")

	w.ok("definition set default --stage0-scripts=")
	w.refused("script delete fix.sh", "is named by "+defaultFile+" (STAGE2_SCRIPTS)")
	w.ok("definition set default --stage2-scripts=")
	w.refused("script delete 10-disk.sh", "is named by "+own+" (STAGE2_SCRIPTS)")
	// Also a list with a mistake names the script, and a file with a mistake may name any.
	w.write(own, "STAGE2_SCRIPTS=10-disk.sh; fix.sh\n")
	w.refused("script delete fix.sh", "is named by "+own+" (STAGE2_SCRIPTS)")
	w.write(own, "what\n")
	w.refused("script delete fix.sh", "cannot be read, and may name fix.sh")
	w.Instances["i-1"].State = "terminated"
	w.ok("instance forget i-1")
	w.ok("script delete fix.sh", "deleted")
	w.has("scripts/fix.sh", false)
}

// instance hold writes hold before EC2. hold --reboot never asks for --yes.
func TestInstanceHold(t *testing.T) {
	w := newWorld(t)
	w.addAssigned("i-2")
	w.Instances["i-2"].Tags["Name"] = "db-1"
	w.ok("instance hold i-1 i-2", "i-1: hold is set", "i-2 (db-1): hold is set", "touches no disk")
	w.rebooted("instance hold")
	w.ok("instance clear-hold i-1 i-2", "hold is removed")

	w.write("instances/i-1/disk1/install", "")
	w.ok("instance hold i-1 --reboot", "Next boot: stage 0 stays in memory", "i-1: rebooted")
	w.rebooted("instance hold --reboot pending install", "i-1")
	w.has("instances/i-1/disk1/install", true)
	w.ok("instance hold i-1 --reboot", "i-1: rebooted") // already on hold: still reboots, no --yes
	w.rebooted("hold again", "i-1")
	w.ok("instance hold i-1 i-2 --reboot")
	w.rebooted("hold fleet reboot", "i-1", "i-2")
	w.ok("instance clear-hold i-1 i-2 --yes")
	w.ok("instance boot i-1 --disk 0")

	// A bucket that does not exist: no file is there, so the command must not say that the instance is held.
	w.refused("instance hold i-1 --bucket other", "NoSuchBucket", "Check --bucket")

	// A typing mistake, and an instance that reads another bucket: the file is there, and does nothing.
	w.fails("instance hold i-99", "EC2 does not know it", "no effect")
	w.Instances["i-2"].Tags["ec2-install-boot-bucket"] = "other"
	w.fails("instance hold i-2 --reboot", "names another bucket, other", "no effect")
	w.Instances["i-1"].State = "terminated"
	w.refused("instance install i-1 --disk 1 --yes", "i-1: it is terminated")
	w.Instances["i-1"].State = "stopped"
	w.addAssigned("i-3")
	w.Instances["i-3"].State = "stopped"
	w.fails("instance hold i-3 --reboot", "i-3 is stopped", "nothing was rebooted")
	w.rebooted("reboots without effect")

	// EC2 does not answer the operator: the machine must still be safe.
	w.Instances["i-1"].State = "running"
	w.ok("instance clear-hold i-1")
	w.Fail = func(call string) (int, string) {
		if call == "ec2:DescribeInstances" {
			return 403, "UnauthorizedOperation"
		}
		return 0, ""
	}
	w.ok("instance hold i-1", "hold is set", "Next boot: not read")
	w.has("instances/i-1/hold", true)
	w.fails("instance hold i-1 --reboot", "the files are written, but nothing was rebooted", "ec2:DescribeInstances")
	w.refused("instance clear-hold i-1", "nothing was written", "ec2:DescribeInstances")

	w.Fail = nil
	w.ok("instance clear-hold i-1")
	w.write("instances/i-1/hold", "")
	w.Fail = func(call string) (int, string) {
		if call == "ec2:RebootInstances(dry run) i-1" {
			os.Remove(filepath.Join(w.Dir, "instances/i-1/hold"))
		}
		return 0, ""
	}
	w.fails("instance hold i-1 --reboot", "hold is missing after write", "do not reboot")
	w.rebooted("hold readback refusal")

	w2 := newWorld(t)
	w2.write("instances/i-1/boot/disk1", "")
	w2.write("instances/i-1/boot/disk2", "")
	w2.ok("instance hold i-1", "hold is set", "boot/ has more than one file")
	w2.ok("instance hold i-1 --reboot", "i-1: rebooted", "boot/ has more than one file")
	w2.rebooted("hold broken request", "i-1")
	w2.write(ownDisk1, "what\n")
	w2.ok("instance hold i-1 --yes", "hold is set")
	w2.has("instances/i-1/hold", true)
	w2.Fail = func(call string) (int, string) {
		if call == "s3:GetObject "+ownDisk1 {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	w2.ok("instance hold i-1 --reboot", "AccessDenied", "i-1: rebooted")
	w2.rebooted("held despite unreadable settings", "i-1")
	w2.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-1/hold" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	w2.fails("instance hold i-1 --reboot", "could not verify hold", "AccessDenied")
	w2.rebooted("unverified hold")
}

// install, clear-hold and reboot check every instance before the first write.
func TestRiskierCommands(t *testing.T) {
	w := newWorld(t)
	w.ok("instance install i-1 --disk 1", "disk 1 install is set", "disk 1 installs stage 1 "+w.one)
	w.has("instances/i-1/disk1/install", true)
	w.rebooted("instance install")
	w.ok("instance boot i-1 --disk 0")
	w.write("instances/i-1/status", statusBody(starts, "disk1", w.two, ""))
	w.ok("instance install i-1 --disk 1 --yes")
	for _, c := range []string{"instance reboot i-1", "instance clear-hold i-1 --reboot"} {
		w.refused(c, "pending install", "instance boot i-1 --disk 0", "--yes")
	}
	w.ok("instance reboot i-1 --yes")
	w.rebooted("pending wipe with yes", "i-1")
	w.ok("instance hold i-1")
	w.ok("instance clear-hold i-1 --reboot --yes")
	w.rebooted("clear-hold reboot pending wipe", "i-1")
	w.ok("instance boot i-1 --disk 0")
	w.write("instances/i-1/disk1/install", "")
	w.ok("instance install i-1 --disk 1 --yes")
	w.ok("instance hold i-1")
	w.ok("instance hold i-1 --reboot", "i-1: rebooted")
	w.rebooted("hold with pending install", "i-1")
	w.has("instances/i-1/disk1/install", true)
	w.refused("instance clear-hold i-1", "a pending install")
	w.ok("instance boot i-1 --disk 0")
	w.ok("instance install i-1 --disk 1 --yes", "disk 1 install is set")
	w.ok("instance boot i-1 --disk 0")
	w.aged("instances/i-1/status", statusBody(runs, "disk0", w.two, ""), 10*time.Minute)
	w.aged("instances/i-1/boot/disk0", w.bucket()["instances/i-1/boot/disk0"], 15*time.Minute)
	w.ok("instance install i-1 --disk 1")
	w.refused("instance reboot i-1", "a pending install", "--yes")
	w.ok("instance reboot i-1 --yes")
	w.rebooted("reboot with install waiting", "i-1")
	w.ok("instance install i-1 --disk 1 --reboot --yes", "i-1: rebooted")
	w.rebooted("instance install --reboot", "i-1")
	w.ok("instance boot i-1 --disk 0")
	w.aged("instances/i-1/hold", "", 3*time.Hour)
	w.refused("instance reboot i-1", "it is on hold since", "somebody may be at work on it")
	w.ok("instance clear-hold i-1 --reboot")
	w.rebooted("instance clear-hold --reboot", "i-1")

	for id, change := range map[string]func(*fakeaws.Instance){
		"i-a1": func(i *fakeaws.Instance) { i.State = "stopped" },
		"i-a2": func(i *fakeaws.Instance) { i.NoMetaTags = true },
		"i-a3": func(i *fakeaws.Instance) { i.NoProfile = true },
		"i-a4": func(i *fakeaws.Instance) { delete(i.Tags, "ec2-install-boot-bucket") },
		"i-a5": func(*fakeaws.Instance) {},
	} {
		w.addAssigned(id)
		change(w.Instances[id])
	}
	w.refused("instance install i-1 i-a1 --disk 1 --reboot --yes", "i-a1: it is stopped, so it cannot be rebooted")
	w.refused("instance install i-1 i-a2 --disk 1 --yes", "i-a2: tags are not allowed in its metadata")
	w.refused("instance install i-1 i-a3 --disk 1 --yes", "i-a3: it has no instance profile")
	w.refused("instance install i-1 i-a4 --disk 1 --yes", "i-a4: it has no tag ec2-install-boot-bucket")
	w.refused("instance install i-1 i-99 --disk 1 --yes", "EC2 does not know i-99")
	w.refused("instance install i-a5 --disk 2", "/dev/sdc", "nothing was written")
	w.refused("instance install i-1 i-a1 --disk 1", "this is for 2 instances", "INSTANCE_ID", "--yes")
	w.write("instances/i-1/status", statusBody(runs, "disk0", w.two, ""))
	w.ok("instance boot i-1 --disk 0")
	w.refused("instance install i-1 i-1 --disk 1", "may run now", "--yes")
	w.ok("instance install i-1 i-1 --disk 1 --yes") // the same instance twice
	w.ok("instance boot i-1 --disk 0")

	// An instance that reads another bucket: an install may be pending there, and nobody can see it from here.
	w.Instances["i-a6"] = fakeaws.New("")
	w.Instances["i-a6"].Tags["ec2-install-boot-bucket"] = "other"
	for _, c := range []string{"reboot i-a6", "clear-hold i-a6", "clear-hold i-a6 --reboot"} {
		w.refused("instance "+c+" --yes", "i-a6: its tag ec2-install-boot-bucket names another bucket, other")
	}
	// A hold that was written here by mistake does not hold it, so forget may delete it once EC2 no longer shows the instance live.
	w.fails("instance hold i-a6", "no effect")
	w.refused("instance forget i-a6", "running in EC2")
	w.Instances["i-a6"].State = "terminated"
	w.ok("instance forget i-a6", "deleted 1 files: hold")

	// The images. What nobody can tell does not stop an install, what is missing does.
	w.ok("instance set i-1 --stage2-image " + w.two + "x")
	w.refused("instance install i-1 --disk 1", "the registry does not give the image "+w.two+"x")
	w.ok("instance set i-1 --stage2-image " + always(t, 429) + "/x:1")
	w.refused("instance install i-1 --disk 1 --yes", "cannot read the digest of ", "429")
	w.write(ownDisk1, "STAGE2_IMAGE=\"quoted\"\n")
	w.refused("instance install i-1 --disk 1", "could not parse reference")
	w.write(defaultFile, "STAGE2_IMAGE="+w.two+"\n")
	w.write(ownDisk1, "")
	w.refused("instance install i-1 --disk 1 --yes", "no STAGE1_IMAGE in "+ownDisk1+", "+roleFile(webRole)+", "+defaultFile)
	for _, list := range []string{"STAGE0_SCRIPTS=gone.sh", "STAGE2_SCRIPTS=gone.sh"} {
		w.write(ownDisk1, "STAGE1_IMAGE="+w.one+"\n"+list+"\n")
		w.refused("instance install i-1 --disk 1 --yes", ownDisk1+" has "+list+", but scripts/gone.sh does not exist")
	}
	w.write(ownDisk1, "STAGE1_IMAGE="+w.one+"\nSTAGE2_SCRIPTS=a.sh b.sh\n")
	w.refused("instance install i-1 --disk 1 --yes", `STAGE2_SCRIPTS is "a.sh b.sh": "a.sh b.sh" is not the name of a script`)
	w.write(ownDisk1, "STAGE1_IMAGE="+w.one+"\n")
	w.ok("instance install i-1 --disk 1 --yes", "disk 1 warning: STAGE1_IMAGE comes from "+ownDisk1+" and STAGE2_IMAGE from "+defaultFile)

	w.Calls()
	w.ok("instance install i-1 --disk 1 --reboot --yes", "rebooted")
	w.ok("instance boot i-1 --disk 0")
	w.write("instances/i-1/status", statusBody(runs, "disk0", w.two, ""))
	w.ok("instance install i-1 --disk 1")
	w.ok("instance reboot i-1 --yes", "i-1: rebooted")

	w.addAssigned("i-2")
	w.ok("instance boot i-1 --disk 0")
	w.write(ownDisk1, "STAGE1_IMAGE="+w.one+"\n")
	before := w.bucket()
	w.Calls()
	w.refused("instance reboot i-1 i-2", "this is for 2 instances", "--yes")
	if after := w.bucket(); !maps.Equal(before, after) {
		t.Fatalf("batch reboot wrote to the bucket:\nbefore %v\nafter %v", before, after)
	}
	w.rebooted("batch reboot refusal")

	w.write(ownDisk1, "STAGE1_IMAGE="+w.one+"\nSTAGE2_SCRIPTS=gone.sh\n")
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.refused("instance reboot i-1", "scripts/gone.sh does not exist")
	w.refused("instance clear-hold i-1 --reboot", "scripts/gone.sh does not exist")
}

// A failure in the middle of a fleet: what is done is done, and the rest is named and as it was.
func TestFailureInTheMiddle(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"i-2", "i-3", "i-4", "i-5"} {
		w.addAssigned(id)
	}
	failing := ""
	w.Fail = func(call string) (int, string) {
		if call == failing {
			return 403, "Denied"
		}
		return 0, ""
	}
	installed := func(want ...string) {
		t.Helper()
		for n := 1; n <= 5; n++ {
			id := fmt.Sprint("i-", n)
			w.has("instances/"+id+"/disk1/install", slices.Contains(want, id))
		}
	}
	const all = "instance install i-1 i-2 i-3 i-4 i-5 --disk 1 --reboot --yes"

	failing = "ec2:RebootInstances(dry run) i-1 i-2 i-3 i-4 i-5"
	w.refused(all, "nothing was rebooted", "ec2:RebootInstances")
	installed()

	failing = "s3:PutObject instances/i-3/disk1/install"
	w.fails(all, "i-2: rebooted", "Not done: i-4 i-5")
	installed("i-1", "i-2")
	w.rebooted(all, "i-1", "i-2")

	failing = "ec2:RebootInstances i-3"
	w.fails(all, "disk 1 install is set and i-3 was NOT rebooted", "instance show i-3", "Not done: i-4 i-5")
	installed("i-1", "i-2", "i-3")

	w.Instances["i-3"].Volumes = append(w.Instances["i-3"].Volumes, "/dev/sdc")
	w.fails("instance install i-3 --disk 2 --reboot --yes", "disk 2 install is set and i-3 was NOT rebooted", "instance show i-3")
	w.has("instances/i-3/disk2/install", true)
	w.has("instances/i-3/disk1/install", false)

	// forget deletes install first and hold last.
	w.Instances["i-99"] = fakeaws.New("")
	w.Instances["i-99"].State = "terminated"
	w.write("used/i-99", "")
	for _, name := range []string{"hold", "install", "definition.env", "report"} {
		w.write("instances/i-99/"+name, "")
	}
	w.Calls()
	failing = "s3:DeleteObject instances/i-99/definition.env"
	w.fails("instance forget i-99", "Denied")
	w.forgetCalls("i-99", "install", "definition.env")
	w.has("instances/i-99/hold", true)
	failing = ""
	w.ok("instance forget i-99", "deleted 3 files: definition.env report hold")
	w.forgetCalls("i-99", "definition.env", "report", "hold")
	w.write("instances/i-1/disk1/install", "")
	w.refused("instance forget i-1", "nothing was deleted", "running in EC2")
}

// forgetCalls includes the failed delete, if any, and the lock release.
func (w *world) forgetCalls(id string, names ...string) {
	w.t.Helper()
	want := []string{"s3:PutObject membership.lock"}
	for _, name := range names {
		want = append(want, "s3:DeleteObject instances/"+id+"/"+name)
	}
	want = append(want, "s3:DeleteObject membership.lock")
	if got := w.Calls(); !slices.Equal(got, want) {
		w.t.Errorf("forget sent %v, want %v", got, want)
	}
	w.has("membership.lock", false)
	w.has("used/"+id, true)
}

func TestInstanceForgetCLI(t *testing.T) {
	w := newWorld(t)
	w.addAssigned("i-2")
	w.write("instances/i-2/hold", "")
	w.write("instances/i-3/hold", "")
	w.addAssigned("i-3")
	w.Instances["i-3"].State = "terminated"

	w.refused("instance forget i-3 i-1", "nothing was deleted", "running in EC2")
	w.Instances["i-2"].State = "stopped"
	w.refused("instance forget i-2", "stopped in EC2")

	// A failed listing for the last ID must leave even the first folder intact.
	w.Instances["i-98"] = fakeaws.New("")
	w.Instances["i-98"].State = "terminated"
	lists := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			lists++
			if lists == 2 {
				return 403, "AccessDenied"
			}
		}
		return 0, ""
	}
	w.refused("instance forget i-3 i-98", "nothing was deleted", "AccessDenied")

	w.Fail = func(call string) (int, string) {
		if call == "ec2:DescribeInstances" {
			return 403, "UnauthorizedOperation"
		}
		return 0, ""
	}
	w.refused("instance forget i-3", "nothing was deleted", "ec2:DescribeInstances")
	w.Fail = nil

	w.Instances["i-1"].State = "shutting-down"
	w.write("instances/i-1/hold", "")
	w.refused("instance forget i-1", "nothing was deleted", "shutting-down")
	if out := w.ok("check", "it is shutting down"); strings.Contains(out, "instance forget i-1") {
		t.Fatal("check suggested forgetting a machine that is still shutting down")
	}
	w.Instances["i-1"].State = "running"

	w.write("instances/i-99/hold", "")
	w.refused("instance forget i-99", "i-99", "nothing was deleted")
	w.has("instances/i-99/hold", true)

	for _, key := range []string{"hold", "status", "boot/disk1", "disk1/install", "disk1/definition.env", "disk2/nextboot", "stray"} {
		w.write("instances/i-3/"+key, "")
	}
	w.write("instances/i-30/hold", "")
	w.Calls()
	w.ok("instance forget i-3", "deleted 8 files", "disk1/install", "hold")
	w.forgetCalls("i-3", "disk1/install", "assigned/"+webRole, "boot/disk1", "disk1/definition.env", "disk2/nextboot", "status", "stray", "hold")
	w.has("instances/i-30/hold", true)
	for k := range w.bucket() {
		if strings.HasPrefix(k, "instances/i-3/") {
			t.Fatalf("forget left %s", k)
		}
	}

	w.Instances["i-4"] = fakeaws.New("")
	w.Instances["i-4"].State = "terminated"
	w.write("used/i-4", "")
	w.write("instances/i-4/hold", "")
	w.write("instances/i-4/disk2/install", "")
	w.write("instances/i-4/status", "")
	w.Calls()
	failing := "s3:DeleteObject instances/i-4/status"
	w.Fail = func(call string) (int, string) {
		if call == failing {
			return 403, "Denied"
		}
		return 0, ""
	}
	w.fails("instance forget i-4", "Denied")
	w.forgetCalls("i-4", "disk2/install", "status")
	w.has("instances/i-4/hold", true)
	w.Fail = nil
}

func TestInstanceSet(t *testing.T) {
	w := newWorld(t)
	w.write("definitions/db/definition.env", "TRANSITION=kexec\n")
	w.ok("instance set i-1 --definition db --stage2-image "+w.two, "i-1: DEFINITION (not set) -> db", "Next boot: stays in the memory OS")
	w.ok("instance set i-1 --stage2-image=", "STAGE2_IMAGE "+w.two+" -> (not set)")
	if got := w.bucket()[ownDisk1]; got != "DEFINITION=db\n" {
		t.Errorf("%s is %q", ownDisk1, got)
	}
	w.write(ownDisk1, "what\n")
	w.refused("instance set i-1 --transition kexec", ownDisk1+" line 1 is not KEY=value", "Fix the file by hand first")
	w.refused("instance set i-99 --transition kexec", "EC2 does not know i-99")

	w.write(ownDisk1, "DEFINITION=db\nSTAGE2_IMAGE="+w.two+"\n")
	w.write(ownDisk2, "")
	before := w.bucket()
	w.ok("instance set i-1 --disk 2 --stage2-image "+w.one, "STAGE2_IMAGE (not set) -> "+w.one)
	if got := w.bucket()[ownDisk2]; got != "STAGE2_IMAGE="+w.one+"\n" {
		t.Errorf("%s is %q", ownDisk2, got)
	}
	if got := w.bucket()[ownDisk1]; got != before[ownDisk1] {
		t.Errorf("disk 1 changed: %q", got)
	}
	w.ok("instance set i-1 --disk 1 --kernel-options=on-disk1")
	if !strings.Contains(w.bucket()[ownDisk1], "KERNEL_OPTIONS=on-disk1") {
		t.Errorf("disk 1: %s", w.bucket()[ownDisk1])
	}
	if strings.Contains(w.bucket()[ownDisk2], "KERNEL_OPTIONS") {
		t.Errorf("disk 2 should be unchanged except stage2 image: %s", w.bucket()[ownDisk2])
	}

	for _, line := range []string{
		"instance set i-1 --disk 0 --definition db",
		"instance set i-1 --disk 3 --definition db",
		"instance set i-1 --disk 1,2 --definition db",
	} {
		b := w.bucket()
		w.refused(line, "--disk must be 1 or 2")
		if !maps.Equal(b, w.bucket()) {
			t.Errorf("%s wrote to the bucket", line)
		}
	}
	w.has(ownRoot, false)
}

func instanceShowJSONFieldNames() []string {
	names := []string{"INSTANCE_ID", "NAME", "EC2_STATE", "MEMBERSHIP", "ROLE", "ROLE_ID", "USED", "PREPARING", "ACTION_LIMIT", "SSM",
		"ACTIVE", "ACTIVE_UNKNOWN", "PROGRESS", "PROGRESS_REASON", "PROGRESS_GOAL", "INSTALL_CHOICES", "BOOT_CHOICES",
		"DISK1_INSTALLED_ID", "DISK1_INSTALLED_STAGE1", "DISK1_INSTALLED_STAGE2", "DISK1_REQUESTED_ID", "DISK1_REQUESTED_STAGE1", "DISK1_REQUESTED_STAGE2",
		"DISK2_INSTALLED_ID", "DISK2_INSTALLED_STAGE1", "DISK2_INSTALLED_STAGE2", "DISK2_REQUESTED_ID", "DISK2_REQUESTED_STAGE1", "DISK2_REQUESTED_STAGE2",
		"SSM_LAST_PING", "SYNC", "STATE", "STATUS", "CURRENT_BOOT",
		"REQUESTED_BOOT", "DISK1", "DISK2", "DISK2_ATTACHED", "DISK2_SETTINGS_ACTIVE", "HOLD", "HOLD_SINCE", "DISK1_INSTALL", "DISK2_INSTALL", "DISK1_INSTALL_SINCE", "DISK2_INSTALL_SINCE",
		"NEXTBOOT", "STATUS_SINCE", "STATUS_COMMIT", "STATUS_LOG", "DISK1_DEFINITION", "DISK2_DEFINITION", "DEFINITION_NAMES"}
	for _, prefix := range []string{"DISK1_", "DISK2_"} {
		for _, key := range keys[1:] {
			names = append(names, prefix+key, prefix+key+"_FROM")
			if slices.Contains(scriptKeys, key) {
				names = append(names, prefix+key+"_ORDER")
			}
		}
	}
	return append(names, "ERRORS", "WARNINGS")
}

func TestInstanceSSMPingAge(t *testing.T) {
	w := newWorld(t)
	for _, tc := range []struct {
		ago  time.Duration
		want string
	}{
		{time.Minute, "Online"},
		{11 * time.Minute, "Stale"},
	} {
		last := time.Now().UTC().Add(-tc.ago).Truncate(time.Second)
		w.Instances["i-1"].Ping = last
		var rows []map[string]any
		w.json("instance list", &rows)
		for _, row := range []map[string]any{rows[0], w.show("i-1")} {
			if row["SSM"] != tc.want || row["SSM_LAST_PING"] != last.Format(time.RFC3339) {
				t.Errorf("ping %v ago: SSM=%v SSM_LAST_PING=%v, want %s at %v", tc.ago, row["SSM"], row["SSM_LAST_PING"], tc.want, last)
			}
		}
	}
}

func TestSSMFields(t *testing.T) {
	last := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		pings map[string]ping
		want  any
		last  any
	}{
		{nil, nil, nil},
		{map[string]ping{}, "not registered", nil},
		{map[string]ping{"i-1": {status: "Online"}}, "Unknown", nil},
		{map[string]ping{"i-1": {status: "ConnectionLost", last: last}}, "ConnectionLost", last},
	} {
		got := ssmFields(tc.pings, "i-1")
		if got[0].value != tc.want || got[1].value != tc.last {
			t.Errorf("pings %v: got %v, want %v at %v", tc.pings, got, tc.want, tc.last)
		}
	}
}

// The rows and the fields that automation reads.
func TestInstanceListAndShow(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("TRANSITION=switchroot\n")
	w.write("definitions/db/definition.env", "TRANSITION=kexec\n")
	w.write("instances/i-2/disk1/definition.env", "DEFINITION=db\n")
	w.write("instances/i-3/hold", "") // gone
	w.write("instances/note.txt", "")
	w.addAssigned("i-2")
	w.addAssigned("i-4")
	w.Instances["i-4"].State, w.Instances["i-4"].Ping = "stopped", time.Time{}
	w.Instances["i-5"] = fakeaws.New("")
	w.Instances["i-5"].Tags["ec2-install-boot-bucket"] = "other"
	w.aged("instances/i-1/status", statusBody(stays, "disk0", w.two, ""), 10*time.Minute)
	w.aged("instances/i-1/boot/disk0", "", 10*time.Minute)
	w.aged("instances/i-1/disk1/install", "", 5*time.Minute)

	var rows []map[string]any
	w.json("instance list", &rows)
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprint(r["INSTANCE_ID"], " ", r["EC2_STATE"], " ", r["DISK1_DEFINITION"], " ", r["DISK2_DEFINITION"], " ",
			strJSON(r["SYNC"]), " ", strJSON(r["STATUS"]), " ", r["DISK1"], " ", r["SSM"]))
	}
	want := []string{"i-1 running web <nil> needs a reboot stays " + w.two + " Online", "i-2 running db <nil>   unknown Online",
		"i-3 gone <nil> <nil>   unknown not registered", "i-4 stopped web <nil>   unknown not registered"}
	if !slices.Equal(got, want) {
		t.Errorf("instance list is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if rows[0]["DISK1_INSTALL"] != true || rows[0]["SYNC"] != "needs a reboot" {
		t.Errorf("i-1 list row is %v", rows[0])
	}
	w.ok("instance list", "INSTANCE_ID  NAME  EC2_STATE", "DISK1_DEFINITION", "DISK2_DEFINITION", "DISK1_INSTALL")
	if got := w.ok("instance list --definition web --ids"); got != "i-1\ni-2\n" { // i-2 also uses web through its role, i-4 is stopped
		t.Errorf("--definition web --ids is %q", got)
	}
	w.ok("instance list --definition web", "i-4")
	w.refused("instance list --definition wbe", "definitions/wbe/definition.env does not exist")

	r := w.show("i-1")
	names := instanceShowJSONFieldNames()
	if slices.Sort(names); !slices.Equal(slices.Sorted(maps.Keys(r)), names) {
		t.Errorf("instance show has the fields %v", slices.Sorted(maps.Keys(r)))
	}
	if r["DISK1_INSTALL"] != true || r["HOLD"] != false || r["SYNC"] != "needs a reboot" || r["DISK1"] != w.two ||
		r["CURRENT_BOOT"] != "disk0" || r["REQUESTED_BOOT"] != "disk0" || r["STATE"].(float64) != 5.0 {
		t.Errorf("instance show is %v", r)
	}
	w.refused("instance show i-99", "EC2 does not know i-99")

	// Without the right to ask SSM, the rest is still there, and SSM is null. S3 and EC2 are not optional.
	denied := "ssm:DescribeInstanceInformation"
	w.Fail = func(call string) (int, string) {
		if call == denied {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	if ssm, there := w.show("i-1")["SSM"]; ssm != nil || !there {
		t.Errorf("SSM is %v", ssm)
	}
	w.ok("instance list", "not read")
	denied = "ec2:DescribeInstances"
	w.refused("instance list", "ec2:DescribeInstances")
	// 403 is what S3 also says about a missing file. It never reads as "not there".
	denied = "s3:GetObject definitions/web/definition.env"
	w.refused("instance list", "AccessDenied", "definitions/web/definition.env")
	w.refused("instance show i-1", "AccessDenied", "s3:ListBucket")
	w.refused("instance install i-1 --disk 1 --yes", "nothing was written")
	w.Fail = nil

	w.addAssigned("i-d2")
	w.Instances["i-d2"].Volumes = append(w.Instances["i-d2"].Volumes, "/dev/sdc")
	w.write("instances/i-d2/disk1/definition.env", "DEFINITION=db\nKERNEL_OPTIONS=on-disk1\n")
	w.write("instances/i-d2/disk2/definition.env", "DEFINITION=web\nKERNEL_OPTIONS=on-disk2\nSTAGE2_IMAGE="+w.two+"\n")
	d2 := w.show("i-d2")
	if d2["DISK1_DEFINITION"] != "db" || d2["DISK2_DEFINITION"] != "web" {
		t.Errorf("per-disk definitions: %v", d2)
	}
	if d2["DISK1_KERNEL_OPTIONS"] != "on-disk1" || d2["DISK1_KERNEL_OPTIONS_FROM"] != "instances/i-d2/disk1/definition.env" {
		t.Errorf("disk 1 provenance: %v", d2)
	}
	if d2["DISK2_KERNEL_OPTIONS"] != "on-disk2" || d2["DISK2_KERNEL_OPTIONS_FROM"] != "instances/i-d2/disk2/definition.env" {
		t.Errorf("disk 2 provenance: %v", d2)
	}
	if d2["DISK2_STAGE2_IMAGE"] != w.two || d2["DISK2_STAGE2_IMAGE_FROM"] != "instances/i-d2/disk2/definition.env" {
		t.Errorf("disk 2 image override: %v", d2)
	}
	var list []map[string]any
	w.json("instance list --definition web", &list)
	var d2row map[string]any
	for _, row := range list {
		if row["INSTANCE_ID"] == "i-d2" {
			d2row = row
		}
	}
	if d2row == nil || d2row["DISK2_DEFINITION"] != "web" {
		t.Errorf("list keeps disk 2 definition separate: %+v", d2row)
	}
	noD2 := w.show("i-1")
	if noD2["DISK2_DEFINITION"] != nil || noD2["DISK2_KERNEL_OPTIONS"] != nil {
		t.Errorf("without disk 2, DISK2 fields stay null: DISK2_DEFINITION=%v DISK2_KERNEL_OPTIONS=%v", noD2["DISK2_DEFINITION"], noD2["DISK2_KERNEL_OPTIONS"])
	}
}

func TestInstanceListDeniedClaim(t *testing.T) {
	w := newWorld(t)
	w.addAssigned("i-2")
	w.Instances["i-2"].Tags["Name"] = "worker"
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject used/i-2" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	var rows []map[string]any
	w.json("instance list", &rows)
	if len(rows) != 2 || rows[0]["INSTANCE_ID"] != "i-1" || fmt.Sprint(rows[0]["ERRORS"]) != "[]" {
		t.Fatalf("expected both machines and a healthy first row: %v", rows)
	}
	blocked := rows[1]
	if blocked["INSTANCE_ID"] != "i-2" || blocked["NAME"] != "worker" || blocked["EC2_STATE"] != "running" ||
		blocked["STATE"] != 0.0 || blocked["USED"] != nil || blocked["DISK1_DEFINITION"] != nil {
		t.Errorf("blocked machine: %v", blocked)
	}
	for _, want := range []string{"blocked", "used/i-2", "AccessDenied"} {
		if !strings.Contains(fmt.Sprint(blocked["ERRORS"]), want) {
			t.Errorf("missing %q in %v", want, blocked["ERRORS"])
		}
	}
	for _, line := range []string{"instance list --ids", "instance list --definition default --ids"} {
		if out, err := w.run(line, []string{"used/i-2"}); err == nil || out != "" {
			t.Errorf("%s returned %q, %v", line, out, err)
		}
	}
	w.refused("check", "used/i-2")
	w.refused("instance boot i-1 i-2 --disk 1 --yes", "used/i-2")

	// A later disk read can fail after the filter has already matched i-1.
	w.write("instances/i-2/disk2/definition.env", "DEFINITION=default\n")
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-2/disk2/definition.env" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	w.json("instance list", &rows)
	if len(rows) != 2 || rows[1]["USED"] != true || !strings.Contains(fmt.Sprint(rows[1]["ERRORS"]), "disk2/definition.env") {
		t.Errorf("expected a blocked row with its verified claim: %v", rows)
	}
	if out, err := w.run("instance list --definition default --ids", []string{"disk2/definition.env"}); err == nil || out != "" {
		t.Errorf("partial ID list %q, %v", out, err)
	}
}

// S3, EC2 and SSM give their lists in pages.
func TestPages(t *testing.T) {
	w := newWorld(t)
	w.PageSize = 5
	for n := 1; n <= 12; n++ {
		id := fmt.Sprintf("i-%x", n)
		w.addAssigned(id)
		w.write("instances/"+id+"/hold", "")
	}
	var rows []map[string]any
	w.json("instance list", &rows)
	online := 0
	for _, r := range rows {
		if r["SSM"] == "Online" && r["HOLD"] == true {
			online++
		}
	}
	if len(rows) != 12 || online != 12 {
		t.Errorf("%d rows, %d online with hold, want 12", len(rows), online)
	}
}

func TestCheck(t *testing.T) {
	w := newWorld(t)
	// EC2 shows a terminated instance for about an hour. This one never had a folder, so there is nothing to forget.
	w.Instances["i-3"] = fakeaws.New("")
	w.Instances["i-3"].State = "terminated"
	w.ok("check", "no errors in 1 definitions and 1 instances")
	type result struct {
		Instances any `json:"INSTANCES"`
		Findings  []struct{ LEVEL, OBJECT, PROBLEM string }
	}
	var r result
	if w.json("check", &r); r.Instances != 1.0 || len(r.Findings) != 0 {
		t.Errorf("check --json is %v", r)
	}
	// An explicit disk definition also passes the check.
	w.write("definitions/blue/definition.env", "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.write(ownDisk1, "DEFINITION=blue\n")
	if w.json("check", &r); len(r.Findings) != 0 {
		t.Errorf("check of an instance with DEFINITION says %v", r.Findings)
	}

	w.webTemplate("STAGE2_IMAGE=" + w.two + "x\nCOLOR=red\n")
	w.write("definitions/web/definiton.env", "")
	w.write("scripts/fix.sh", "")
	w.addAssigned("i-99")
	delete(w.Instances, "i-99")
	w.write("instances/i-99/hold", "")
	w.write(ownDisk1, "STAGE0_SCRIPTS=fix.sh,gone.sh\nSTAGE2_SCRIPTS=fix.sh fix.sh\n")
	w.write("instances/i-1/status", "2026-01-01T00:00:00Z x runs\nBOOT=disk0\nDISK1=img\nDISK2=\n")
	w.write("instances/i-1/boot/disk0", "")
	w.aged("instances/i-1/disk1/install", "", time.Hour)
	w.addAssigned("i-2")
	w.Instances["i-2"].NoMetaTags = true
	w.refused("check",
		"ERROR definitions/web/definition.env: the registry does not give the image "+w.two+"x",
		`WARNING definitions/web/definition.env: line 2: the unknown key "COLOR" is ignored`,
		"WARNING definitions/web/definiton.env: nothing reads an object with this name",
		"WARNING instance i-99: EC2 did not return the instance. Verify retirement",
		"ERROR instance i-1: "+ownDisk1+" has STAGE0_SCRIPTS=fix.sh,gone.sh, but scripts/gone.sh does not exist",
		`ERROR instance i-1: `+ownDisk1+`: STAGE2_SCRIPTS is "fix.sh fix.sh": "fix.sh fix.sh" is not the name of a script`,
		"WARNING instance i-1: disk1/install was set 60m ago and is still there",
		"ERROR instance i-2: tags are not allowed in its metadata",
		"4 errors in the bucket my-bucket")
	var shown map[string]any
	if w.json("instance show i-1", &shown); shown["DISK1_STAGE0_SCRIPTS_ORDER"] != "fix.sh,gone.sh" || shown["DISK1_STAGE2_SCRIPTS"] != "fix.sh fix.sh" || shown["DISK1_STAGE2_SCRIPTS_ORDER"] != nil {
		t.Errorf("a list with a mistake has no order: %v", shown)
	}
	if errs, _ := shown["ERRORS"].([]any); len(errs) < 2 {
		t.Errorf("broken scripts are in ERRORS: %v", shown["ERRORS"])
	}

	// One line without "=" in the default stops every machine that boots without hold. It is easy to find.
	w.write(defaultFile, "STAGE1_IMAGE\n")
	broken := defaultFile + " line 1 is not KEY=value"
	w.refused("check", "ERROR "+defaultFile+": line 1 is not KEY=value")
	w.ok("instance list", "i-1", broken)
	w.ok("instance show i-2", "DISK1_STAGE1_IMAGE=not read", broken)
	w.refused("instance install i-1 --disk 1 --yes", broken)
	w.refused("definition set default --transition kexec", broken)

	w.Fail = func(call string) (int, string) {
		if call == "ec2:DescribeInstances" {
			return 403, "UnauthorizedOperation"
		}
		return 0, ""
	}
	w.refused("check", "WARNING EC2: the instances are not checked")
	w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.webTemplate("TRANSITION=kexec\n")
	w.write(ownDisk1, "")
	if w.json("check", &r); r.Instances != nil {
		t.Errorf("INSTANCES is %v, want null", r.Instances)
	}

	w.Fail = nil
	w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\nTRANSITION=kexec\n")

	// Missing images fail only an install, so check warns and exits 0.
	for _, key := range []string{
		"instances/i-1/disk1/install",
		"instances/i-1/boot/disk0",
		"instances/i-1/status",
	} {
		if err := os.Remove(filepath.Join(w.Dir, key)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	w.Instances["i-2"].State = "terminated"
	w.ok("instance forget i-2")
	w.write(defaultFile, "")
	w.webTemplate("")
	w.ok("check", "WARNING instance i-1", "no STAGE1_IMAGE and no STAGE2_IMAGE", "no errors in")
	w.addAssigned("i-4")
	w.ok("check", "WARNING instance i-4", "no STAGE1_IMAGE and no STAGE2_IMAGE", "no errors in")

	// One image without the other, and a missing script, are errors with exit 1, as on main.
	w.write(ownDisk1, "STAGE2_IMAGE="+w.two+"\n")
	w.refused("check", "ERROR instance i-1", "no STAGE1_IMAGE")
	w.write(ownDisk1, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\nSTAGE2_SCRIPTS=gone.sh\n")
	w.refused("check", "ERROR instance i-1", "scripts/gone.sh does not exist")

	t.Run("conflicting boot markers during denied EC2 describe", func(t *testing.T) {
		w := newWorld(t)
		w.Fail = func(call string) (int, string) {
			if call == "ec2:DescribeInstances" {
				return 403, "UnauthorizedOperation"
			}
			return 0, ""
		}
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/boot/disk2", "")
		out, err := w.run("check", []string{
			"ERROR instance i-1",
			"boot/ has more than one file",
			"boot/disk1, boot/disk2",
			"WARNING EC2: the instances are not checked",
			"1 errors in the bucket",
		})
		if err == nil {
			t.Fatalf("check must exit 1 when E1 is present during EC2 outage\n%s", out)
		}
		if strings.Contains(out, "forget") {
			t.Errorf("check must not suggest forget when EC2 describe is denied:\n%s", out)
		}
	})
}

func TestCheckOperatorFindings(t *testing.T) {
	type row struct{ LEVEL, OBJECT, PROBLEM string }
	type result struct {
		Instances any `json:"INSTANCES"`
		Findings  []row
	}
	t.Run("valid with status", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.ok("check", "no errors in")
	})
	t.Run("missing status warning", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/boot/disk1", "")
		w.ok("check", "WARNING instance i-1", e4NoStatusWarn)
	})
	t.Run("missing second volume", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk2", "")
		w.refused("check", "ERROR instance i-1", "/dev/sdc")
	})
	t.Run("conflicting boot with hold", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/hold", "")
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/boot/disk2", "")
		w.refused("check", "boot/ has more than one file")
	})
	t.Run("unknown file warning", func(t *testing.T) {
		w := newWorld(t)
		w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
		w.write("instances/i-1/stray", "")
		var r result
		var stray, local int
		out, err := w.run("check --json", nil)
		if err != nil {
			t.Fatalf("check: %v\n%s", err, out)
		}
		if json.Unmarshal([]byte(out), &r) != nil {
			t.Fatal("json")
		}
		stray = 0
		for _, f := range r.Findings {
			if strings.Contains(f.PROBLEM, "stray:") {
				stray++
			}
		}
		if stray != 1 {
			t.Fatalf("want 1 stray warning, got %d findings %v", stray, r.Findings)
		}
		w.write("instances/i-1/local", "")
		out, err = w.run("check --json", nil)
		if err != nil {
			t.Fatalf("check: %v\n%s", err, out)
		}
		if json.Unmarshal([]byte(out), &r) != nil {
			t.Fatal("json")
		}
		local, stray = 0, 0
		for _, f := range r.Findings {
			if strings.Contains(f.PROBLEM, "local:") {
				local++
			}
			if strings.Contains(f.PROBLEM, "stray:") {
				stray++
			}
		}
		if local != 1 || stray != 1 {
			t.Fatalf("want 1 local and 1 stray warning, got local=%d stray=%d %v", local, stray, r.Findings)
		}
	})
	t.Run("s3 status read fails", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(runs, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.Fail = func(call string) (int, string) {
			if call == "s3:GetObject instances/i-1/status" {
				return 403, "AccessDenied"
			}
			return 0, ""
		}
		w.fails("check", "AccessDenied")
		w.fails("check --json", "AccessDenied")
	})
	t.Run("EC2 outage does not imply termination", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/stray", "")
		w.write("i-1/misplaced", "")
		w.Fail = func(call string) (int, string) {
			if call == "ec2:DescribeInstances" {
				return 403, "UnauthorizedOperation"
			}
			return 0, ""
		}
		out := w.ok("check --json", "stray:", "i-1/misplaced", "ec2:DescribeInstances")
		if strings.Contains(out, "instance forget") {
			t.Errorf("suggested deletion without EC2 information: %s", out)
		}
	})
	t.Run("disk2 inherits role settings on attached volume", func(t *testing.T) {
		w := newWorld(t)
		w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
		w.write("instances/i-1/status", statusBody(starts, "disk2", "", "img2"))
		w.write("instances/i-1/boot/disk2", "")
		w.write(ownDisk1, "")
		w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "x\n")
		w.refused("check", "the registry does not give the image "+w.two+"x")
	})
	t.Run("disk2 install missing script", func(t *testing.T) {
		w := newWorld(t)
		w.Instances["i-1"].Volumes = []string{"/dev/sdc"}
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.write(ownDisk2, "STAGE2_SCRIPTS=gone.sh\n")
		w.write("instances/i-1/disk2/install", "")
		w.refused("check", "ERROR instance i-1", "scripts/gone.sh does not exist")
	})
	t.Run("json levels and nonzero exit", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/boot/disk2", "")
		var r result
		out, err := w.run("check --json", nil)
		if err == nil {
			t.Fatal("want check errors")
		}
		if json.Unmarshal([]byte(out), &r) != nil || len(r.Findings) == 0 {
			t.Fatalf("json: %q err=%v", out, err)
		}
		for _, f := range r.Findings {
			if f.LEVEL != "ERROR" && f.LEVEL != "WARNING" {
				t.Fatalf("level %q", f.LEVEL)
			}
		}
	})
}

// The commands of the boot script, with the metadata service and the rights of the instance role.
func TestOnTheInstance(t *testing.T) {
	w := newWorld(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", "http://"+serve(t, fakeaws.Metadata("i-1", "").ServeHTTP))
	journal = func(context.Context) ([]byte, error) { return []byte("line 1\nline 2\n"), nil }

	w.write("instances/i-1/disk1/install", "")
	w.write("scripts/fix.sh", "#!/bin/sh\n")
	w.ok("self show", "INSTANCE_ID=i-1\nROLE_ID=role-web\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\nDISK1_INSTALL=yes\nDISK1_BROKEN=\n", "DISK1_STAGE2_IMAGE="+w.two)
	// Stage 0 gets the scripts in the order in which they run. A mistake in a list keeps it from starting, except with hold.
	for _, name := range []string{"10-a.sh", "50-b.sh", "1.sh", "2.sh"} {
		w.write("scripts/"+name, "#!/bin/sh\n")
	}
	w.write(ownDisk1, "STAGE0_SCRIPTS=50-b.sh,10-a.sh\nSTAGE2_SCRIPTS=2.sh,1.sh\n")
	w.ok("self show", "\nDISK1_STAGE0_SCRIPTS=10-a.sh,50-b.sh\nDISK1_STAGE2_SCRIPTS=1.sh,2.sh\n")
	for _, list := range []string{"STAGE0_SCRIPTS", "STAGE2_SCRIPTS"} {
		w.write(ownDisk1, list+"=1.sh,,2.sh\n")
		w.ok("self show", "DISK1_BROKEN="+ownDisk1+": "+list+` is "1.sh,,2.sh": "" is not the name of a script`)
	}
	w.write("instances/i-1/hold", "")
	w.ok("self show", "HOLD=yes\nBOOT=disk0\n", "DISK1_INSTALL=no\nDISK1_BROKEN=\n")
	w.ok("self get instances/i-1/hold")
	w.write(ownDisk1, "")
	if got := w.ok("self get scripts/fix.sh"); got != "#!/bin/sh\n" {
		t.Errorf("self get is %q", got)
	}
	w.refused("self get scripts/gone.sh", "scripts/gone.sh does not exist")
	w.write("instances/i-1/status", "2026-01-01T00:00:00Z old runs\nBOOT=disk0\nDISK1=keep1\nDISK2=keep2\n")
	w.ok("self status stays")
	st := parseStatus([]byte(w.bucket()["instances/i-1/status"]))
	if at, err := time.Parse(time.RFC3339, st.time); err != nil || time.Since(at) > time.Minute || st.commit != "unknown" || st.word != stays || st.boot != "disk0" || st.disk1 != "keep1" || st.disk2 != "keep2" ||
		!slices.Equal(st.lines, []string{"line 1", "line 2"}) {
		t.Errorf("status hold forward: %+v", st)
	}
	w.refused("self status stays disk0 keep1", "give BOOT, DISK1 and DISK2 together")
	w.refused("self status starts", "starts needs BOOT to be disk1 or disk2")
	w.refused("self status starts disk0 a b", "starts with BOOT=disk0 does not match")
	w.refused("self status runs disk1 a b", "runs with BOOT=disk1 does not match")
	if err := run([]string{"self", "status", "stays", "disk0", "", "new2"}, nil); err != nil {
		t.Fatal(err)
	}
	st = parseStatus([]byte(w.bucket()["instances/i-1/status"]))
	if st.disk1 != "" || st.disk2 != "new2" {
		t.Errorf("explicit empty DISK1: %+v", st)
	}
	w.ok("self status starts disk2 two three")
	st = parseStatus([]byte(w.bucket()["instances/i-1/status"]))
	if st.word != starts || st.boot != "disk2" || st.disk1 != "two" || st.disk2 != "three" {
		t.Errorf("starts: %+v", st)
	}
	reads := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-1/status" {
			reads++
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	w.refused("self status stays", "AccessDenied")
	if reads != 1 {
		t.Errorf("status get failures: %d reads", reads)
	}
	if got := w.bucket()["instances/i-1/status"]; !strings.Contains(got, "starts") || !strings.Contains(got, "disk2") {
		t.Errorf("failed stays must not change status: %q", got)
	}
	w.ok("self delete instances/i-1/disk1/install")
	w.has("instances/i-1/disk1/install", false)
	// The role has no other rights, and a machine never uses the commands of the operator.
	w.refused("self delete instances/i-1/install", "AccessDenied")
	w.refused("self delete "+defaultFile, "AccessDenied")
	w.ok("lookup " + w.one + " " + w.two)
	w.refused("lookup "+w.one+" "+w.two+"x", w.two+"x")
	if err := run([]string{"lookup", w.one, always(t, http.StatusTooManyRequests) + "/x:1"}, nil); !errors.As(err, new(unreachableError)) {
		t.Errorf("a pull limit at the lookup is %v, want one that is tried again", err)
	}
	w.Fail = func(string) (int, string) { return 403, "AccessDenied" }
	w.refused("self show", "AccessDenied")
}

func withInstanceRole(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", "http://"+serve(t, fakeaws.Metadata("i-1", "").ServeHTTP))
}

func TestSelfStatusHandoverFailedMarker(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/status", statusBody(stays, "disk0", "img1", "img2"))
	old := journal
	journal = func(context.Context) ([]byte, error) {
		return nil, errors.New("journal unavailable")
	}
	t.Cleanup(func() { journal = old })
	t.Setenv(envHandoverFailed, "yes")
	if err := run([]string{"self", "status", "stays"}, nil); err != nil {
		t.Fatal(err)
	}
	st := parseStatus([]byte(w.bucket()["instances/i-1/status"]))
	if !statusReportsHandoverFailed(st) {
		t.Fatalf("status: %+v", st)
	}
	if len(st.lines) < 2 || st.lines[0] != statusLineHandoverFailed || !strings.Contains(st.lines[1], "journal") {
		t.Fatalf("marker must come before journal text: %+v", st.lines)
	}
}

// If the new boot marker cannot be written, empty boot/ still requests the memory OS.
func TestSelfBootFailedPutAfterInstall(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject instances/i-1/boot/disk2" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	w.fails("self boot disk2", "AccessDenied")
	w.has("instances/i-1/boot/disk0", false)
	w.has("instances/i-1/boot/disk2", false)
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	names, err := listRequestNames(t.Context(), self)
	if err != nil {
		t.Fatal(err)
	}
	if got := bootRequestFromNames(names); got != (bootRequest{boot: "disk0"}) {
		t.Fatalf("after failed boot write: %+v", got)
	}
}

func TestSelfBoot(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)

	w.refused("self boot", "wrong number of arguments")
	w.refused("self boot disk0", "disk1 or disk2")
	w.refused("self boot disk3", "disk1 or disk2")
	w.refused("self boot disk1 extra", "wrong number of arguments")

	w.write("instances/i-1/hold", "")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "keep1", "keep2"))
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/nextboot", "")
	status := w.bucket()["instances/i-1/status"]
	w.write("instances/i-2/boot/disk1", "")
	w.write("instances/i-2/disk2/install", "")

	w.refused("self boot disk1", "hold is set")
	if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/hold")); err != nil {
		t.Fatal(err)
	}
	w.refused("self boot disk1", "install is still set")
	w.ok("self delete instances/i-1/disk1/nextboot")
	w.ok("self delete instances/i-1/disk1/install")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
	w.Calls()
	if err := run([]string{"self", "boot", "disk1"}, nil); err != nil {
		t.Fatal(err)
	}
	if w.bucket()["instances/i-1/status"] != status {
		t.Fatal("self boot changed status")
	}
	w.has("instances/i-1/hold", false)
	w.has("instances/i-2/boot/disk1", true)
	w.has("instances/i-1/disk1/install", false)
	w.has("instances/i-1/disk1/nextboot", false)
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", false)
	if b := w.bucket(); b["instances/i-1/disk2/definition.env"] == "" {
		t.Fatal("self boot removed unrelated disk2 definition")
	}
	calls := w.Calls()
	wantOrder := []string{
		"s3:DeleteObject instances/i-1/boot/disk2",
		"s3:PutObject instances/i-1/boot/disk1",
	}
	if !slices.Equal(calls, wantOrder) {
		t.Fatalf("boot write order got %v want %v", calls, wantOrder)
	}

	w.ok("self boot disk1")
	if puts := w.Calls(); len(puts) != 1 || puts[0] != "s3:PutObject instances/i-1/boot/disk1" {
		t.Fatalf("idempotent boot refresh calls %v", puts)
	}

	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/boot/wrong", "")
	w.refused("self boot disk2", "boot/ has more than one file", "boot/wrong")
	for _, mark := range []string{"wrong", "disk2"} {
		if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/boot", mark)); err != nil {
			t.Fatal(err)
		}
	}
	w.ok("self boot disk2")
	w.has("instances/i-1/boot/disk2", true)
	w.has("instances/i-1/boot/disk1", false)

	deletes := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:DeleteObject instances/i-1/boot/disk2" {
			deletes++
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	w.Calls()
	w.fails("self boot disk1", "disk2", "AccessDenied")
	if calls := w.Calls(); !slices.Equal(calls, []string{"s3:DeleteObject instances/i-1/boot/disk2"}) {
		t.Fatalf("unexpected writes on delete failure: %v", calls)
	}
	if deletes != 1 {
		t.Fatalf("delete attempts %d", deletes)
	}
	w.has("instances/i-1/boot/disk2", true)

	w.Fail = nil
	w.ok("self boot disk1")
	wrote := false
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject instances/i-1/boot/disk1" {
			wrote = true
		}
		if call == "s3:ListBucket" && wrote {
			w.write("instances/i-1/boot/disk2", "")
		}
		return 0, ""
	}
	w.fails("self boot disk1", "readback")

	listDenied := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listDenied++
			if listDenied == 1 {
				return http.StatusForbidden, "AccessDenied"
			}
		}
		return 0, ""
	}
	w.refused("self boot disk1", "AccessDenied")

	w.Fail = nil
	w.refused("self delete "+defaultFile, "AccessDenied")
	w.refused("self delete instances/i-2/boot/disk1", "AccessDenied")
	w.refused("self delete instances/i-2/disk2/install", "AccessDenied")
	w.refused("self get instances/i-2/boot/disk1", "AccessDenied")
	w.write("instances/i-1/hold", "hold operator")
	w.refused("self delete instances/i-1/hold", "AccessDenied")
	w.write("instances/i-1/disk1/nextboot", "")
	w.write("instances/i-1/disk1/install", "")
	w.ok("self delete instances/i-1/disk1/nextboot")
	w.ok("self delete instances/i-1/disk1/install")
	w.has("instances/i-1/disk1/nextboot", false)
	w.has("instances/i-1/disk1/install", false)
}

func TestQEMUDisk2Attachment(t *testing.T) {
	w := newWorld(t)
	w.addAssigned("i-2")
	w.webTemplate("TRANSITION=switchroot\n")
	for _, attached := range []string{"", "i-1", "i-2", ""} {
		w.Edit(func(_ map[string]*fakeaws.Instance) {
			w.Disk2Attached = func(id string) bool { return id == attached }
		})
		var rows []map[string]any
		w.json("instance list", &rows)
		if len(rows) != 2 {
			t.Fatalf("expected both machines: %v", rows)
		}
		for _, row := range rows {
			id := row["INSTANCE_ID"]
			if got := row["DISK2_DEFINITION"] != nil; got != (id == attached) {
				t.Errorf("disk 2 attached to %q: %s participation = %t", attached, id, got)
			}
		}
	}
}

func TestDisk2Attachment(t *testing.T) {
	files := map[string]time.Time{}
	cases := []struct {
		volumes []string
		files   map[string]time.Time
		want    bool
	}{
		{volumes: []string{"/dev/xvda", "/dev/sdb"}, want: false},
		{volumes: []string{"/dev/xvda", "/dev/sdb", "/dev/sdc"}, want: true},
		{volumes: []string{"/dev/xvda", "/dev/sdb", "/dev/xvdc"}, want: true},
		{volumes: []string{"/dev/xvda", "/dev/sdb", "/dev/sdf"}, want: false},
		{files: map[string]time.Time{"disk2/definition.env": {}}, want: true},
	}
	for _, tc := range cases {
		i := instance{volumes: tc.volumes}
		f := tc.files
		if f == nil {
			f = files
		}
		if got := disk2Counts(i, f); got != tc.want {
			t.Errorf("disk2Counts(%v, %v) = %v, want %v", tc.volumes, f, got, tc.want)
		}
	}
}

func TestDefinitionUseOnTwoDisks(t *testing.T) {
	w := newWorld(t)
	w.write("definitions/db/definition.env", "TRANSITION=kexec\n")
	w.webTemplate("TRANSITION=switchroot\n")
	w.write("definitions/onlyd2/definition.env", "TRANSITION=kexec\n")

	// No disk 2 volume and no disk2 file: the role on disk 1 must not block an unused definition.
	w.ok("definition delete onlyd2", "onlyd2: deleted")
	w.write("definitions/onlyd2/definition.env", "TRANSITION=kexec\n")

	w.addAssigned("i-a2")
	w.Instances["i-a2"].Volumes = append(w.Instances["i-a2"].Volumes, "/dev/sdc")
	w.write("instances/i-a2/disk2/definition.env", "DEFINITION=db\n")

	w.addAssigned("i-a3")
	w.Instances["i-a3"].Volumes = append(w.Instances["i-a3"].Volumes, "/dev/xvdc")

	if got := w.ok("instance list --definition db --ids"); got != "i-a2\n" {
		t.Errorf("disk 2 only db --ids:\n%s", got)
	}
	w.ok("instance list --definition web", "i-1", "i-a3")
	w.refused("definition delete db", "in use by i-a2 (disk 2)", "instance set i-a2 --disk 2 --definition OTHER")

	w.write("instances/i-a2/disk2/definition.env", "DEFINITION=web\n")
	w.ok("definition delete db", "db: deleted")

	w.addAssigned("i-a4")
	w.Instances["i-a4"].Volumes = append(w.Instances["i-a4"].Volumes, "/dev/sdc")
	w.write("instances/i-a4/disk2/definition.env", "DEFINITION=onlyd2\n")
	w.refused("definition delete onlyd2", "in use by i-a4 (disk 2)", "instance set i-a4 --disk 2 --definition OTHER")
	w.write("instances/i-a4/disk2/definition.env", "DEFINITION=web\n")
	w.ok("definition delete onlyd2", "onlyd2: deleted")

	ids := w.ok("instance list --definition web --ids")
	for _, id := range []string{"i-1", "i-a3"} {
		if !strings.Contains(ids, id) {
			t.Errorf("instance list --definition web --ids missing %s:\n%s", id, ids)
		}
	}
	w.refused("definition delete web", "i-a3 (disk 1, disk 2)",
		"instance set i-a3 --disk 1 --definition OTHER", "instance set i-a3 --disk 2 --definition OTHER")

	w.addAssigned("i-a6")
	w.Instances["i-a6"].Volumes = append(w.Instances["i-a6"].Volumes, "/dev/sdf")
	w.write("instances/i-a6/disk2/definition.env", "DEFINITION=onlyd2\n")
	w.write("definitions/onlyd2/definition.env", "TRANSITION=kexec\n")
	w.refused("definition delete onlyd2", "in use by i-a6")

	w.write("definitions/db/definition.env", "TRANSITION=kexec\n")
	// Disk 1 broken but disk 2 names db: filter and delete protection must still see disk 2.
	w.addAssigned("i-b1")
	w.Instances["i-b1"].Volumes = append(w.Instances["i-b1"].Volumes, "/dev/sdc")
	w.write("instances/i-b1/disk1/definition.env", "broken\n")
	w.write("instances/i-b1/disk2/definition.env", "DEFINITION=db\n")
	got := w.ok("instance list --definition db --ids")
	if !strings.Contains(got, "i-b1") || strings.Count(got, "i-b1\n") != 1 {
		t.Errorf("malformed disk1, disk2 db --ids must list i-b1 once:\n%s", got)
	}
	w.refused("definition delete db", "in use by i-b1 (disk 1 broken, disk 2)",
		"instances/i-b1/disk1/definition.env", "Fix", "instance set i-b1 --disk 2 --definition OTHER")

	// Participating disk 2 with a malformed file blocks delete like a broken disk 1.
	w.addAssigned("i-b2")
	w.Instances["i-b2"].Volumes = append(w.Instances["i-b2"].Volumes, "/dev/sdc")
	w.write("instances/i-b2/disk2/definition.env", "broken\n")
	w.refused("definition delete web", "i-b2 (disk 1, disk 2 broken)",
		"instance set i-b2 --disk 1 --definition OTHER", "instances/i-b2/disk2/definition.env", "Fix")
	w.write("definitions/extra/definition.env", "TRANSITION=kexec\n")
	w.refused("definition delete extra", "i-b2 (disk 2 broken)", "instances/i-b2/disk2/definition.env", "Fix")

	// Disk 1 takes the transition from db but still inherits both images from web.
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.addAssigned("i-b3")
	w.write("instances/i-b3/disk1/definition.env", "DEFINITION=db\n")
	if got := w.ok("instance list --definition web --ids"); strings.Count(got, "i-b3\n") != 1 {
		t.Errorf("single disk using db and web: %s", got)
	}
	show := w.show("i-b3")
	if show["DISK1_TRANSITION"] != "kexec" || show["DISK1_STAGE1_IMAGE_FROM"] != definitionFile("web") ||
		show["DISK1_STAGE2_IMAGE_FROM"] != definitionFile("web") {
		t.Errorf("expected db transition and web images: %v", show)
	}
	var rows []map[string]any
	w.json("instance list --definition web", &rows)
	for _, row := range []map[string]any{show, uiRow(t, rows, "i-b3")} {
		names, _ := row["DEFINITION_NAMES"].([]any)
		if row["DISK1_DEFINITION"] != "db" || row["DISK2_DEFINITION"] != nil ||
			!slices.Contains(names, any("web")) || !slices.Contains(names, any("db")) {
			t.Errorf("single disk dependencies: %v", row)
		}
	}
	w.Instances["i-b3"].Volumes = append(w.Instances["i-b3"].Volumes, "/dev/sdc")
	if got := w.ok("instance list --definition web --ids"); !strings.Contains(got, "i-b3") {
		t.Errorf("disk2 attached, inherits web:\n%s", got)
	}
	count := strings.Count(w.ok("instance list --definition web --ids"), "i-b3\n")
	if count != 1 {
		t.Errorf("i-b3 must appear once in --ids, count=%d", count)
	}

	// Malformed disk 2 must not hide a match on disk 1.
	w.addAssigned("i-b4")
	w.Instances["i-b4"].Volumes = append(w.Instances["i-b4"].Volumes, "/dev/sdc")
	w.write("instances/i-b4/disk2/definition.env", "broken\n")
	if got := w.ok("instance list --definition web --ids"); !strings.Contains(got, "i-b4") || strings.Count(got, "i-b4\n") != 1 {
		t.Errorf("malformed disk2, disk1 web --ids must list i-b4 once:\n%s", got)
	}

	w.write("definitions/twin/definition.env", "TRANSITION=kexec\n")
	w.addAssigned("i-c0")
	w.Instances["i-c0"].Volumes = append(w.Instances["i-c0"].Volumes, "/dev/sdc")
	w.write("instances/i-c0/disk1/definition.env", "DEFINITION=twin\n")
	w.write("instances/i-c0/disk2/definition.env", "DEFINITION=twin\n")
	w.refused("definition delete twin", "i-c0 (disk 1, disk 2)",
		"instance set i-c0 --disk 1 --definition OTHER", "instance set i-c0 --disk 2 --definition OTHER")
}

func TestDefinitionDeleteDefaultRefusal(t *testing.T) {
	w := newWorld(t)
	w.write("definitions/db/definition.env", "TRANSITION=kexec\n")
	w.ok("instance set i-1 --definition db")
	w.refused("definition delete default", "in use by i-1", "definitions/default/definition.env is read for keys", "It cannot be deleted")
	out, err := w.run("definition delete default", nil)
	if err == nil {
		t.Fatalf("definition delete default must fail")
	}
	text := fmt.Sprint(out, err)
	for _, bad := range []string{"Give each disk", "instance set", "OTHER"} {
		if strings.Contains(text, bad) {
			t.Errorf("default delete must not suggest assigning named definitions; output has %q:\n%s", bad, text)
		}
	}
}

func TestOperatorBootDisk0RequestID(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", w.two, ""))

	w.Calls()
	w.ok("instance install i-1 --disk 1")
	first := w.bucket()["instances/i-1/boot/disk0"]
	if first == "" {
		t.Fatal("boot/disk0 must carry a request id")
	}
	for _, key := range []string{
		"instances/i-1/disk1/nextboot",
		"instances/i-1/disk2/install",
		"instances/i-1/disk2/nextboot",
	} {
		if body, ok := w.bucket()[key]; ok && body != "" {
			t.Fatalf("%s must be empty, got %q", key, body)
		}
	}

	w.Calls()
	w.ok("instance boot i-1 --disk 0")
	second := w.bucket()["instances/i-1/boot/disk0"]
	if second == "" || second == first {
		t.Fatalf("boot/disk0 ids must differ: %q vs %q", first, second)
	}

	w.Calls()
	before := w.bucket()["instances/i-1/boot/disk0"]
	w.refused("instance install i-1 --disk 1", "may run now", "--yes")
	if got := w.bucket()["instances/i-1/boot/disk0"]; got != before {
		t.Fatalf("cancelled install changed boot/disk0: %q -> %q", before, got)
	}

	w.write("instances/i-1/status", statusBody(starts, "disk1", w.two, ""))
	w.write("instances/i-1/boot/disk1", "")
	w.Calls()
	written := false
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject instances/i-1/boot/disk0" {
			written = true
		}
		if written && call == "s3:ListBucket" {
			w.write("instances/i-1/boot/disk0", "replaced")
		}
		return 0, ""
	}
	w.fails("instance boot i-1 --disk 0 --reboot", "do not reboot")
	w.rebooted("boot/disk0 replaced during readback")
	w.Fail = nil
}

func TestOperatorStaleBootDiskRunsDisk0Uncertain(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.aged("instances/i-1/status", statusBody(runs, "disk0", w.two, ""), 2*time.Hour)
	w.aged("instances/i-1/boot/disk1", "", 3*time.Hour)

	w.refused("instance install i-1 --disk 1", "may run now", "--yes")
	w.refused("workflow deploy i-1", "may run now", "--yes")

	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.refused("workflow deploy i-1", "pick a disk")
	w.refused("workflow deploy i-1 --disk 1", "may run now", "--yes")
	w.refused("workflow deploy i-1 --yes", "pick a disk")
}

func TestInstanceInstall(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", w.two, ""))
	w.Calls()
	w.ok("instance install i-1 --disk 1", "disk 1 install is set", "Next boot: the memory OS installs, then stays")
	if _, ok := w.bucket()["instances/i-1/disk1/install"]; !ok {
		t.Fatal("disk1/install missing")
	}
	if _, ok := w.bucket()["instances/i-1/boot/disk0"]; !ok {
		t.Fatal("boot/disk0 missing")
	}
	w.rebooted("install without reboot")
	w.ok("instance boot i-1 --disk 0")

	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", "img2"))
	w.ok("instance install i-1 --disk 1,2 --boot 2 --reboot --yes", "disk 1 install is set", "disk 2 install is set", "Next boot: the memory OS installs, then boots disk2")
	b := w.bucket()
	for _, key := range []string{
		"instances/i-1/disk1/install",
		"instances/i-1/disk2/install",
		"instances/i-1/disk2/nextboot",
	} {
		if _, ok := b[key]; !ok {
			t.Fatalf("missing %s", key)
		}
	}
	if _, ok := b["instances/i-1/disk1/nextboot"]; ok {
		t.Fatal("unexpected disk1/nextboot")
	}
	w.rebooted("install both with boot 2", "i-1")
	w.ok("instance boot i-1 --disk 0")

	w.aged("instances/i-1/status", statusBody(runs, "disk0", "img1", "img2"), time.Hour)
	w.write("instances/i-1/boot/disk0", "")
	w.refused("instance install i-1 --disk 1", "may run now", "--yes")
	w.ok("instance install i-1 --disk 1 --yes", "disk 1 install is set")

	for _, key := range []string{
		"instances/i-1/boot/disk0",
		"instances/i-1/disk1/install",
	} {
		if err := os.Remove(filepath.Join(w.Dir, key)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), time.Hour)
	w.aged("instances/i-1/boot/disk1", "", 2*time.Hour)
	w.refused("instance install i-1 --disk 1 --boot 1", "disk 1 runs now", "--yes")
	w.ok("instance install i-1 --disk 1 --boot 1 --yes", "Next boot: the memory OS installs, then boots disk1")
	w.has("instances/i-1/disk1/nextboot", true)
	w.refused("instance install i-1 --disk 2 --boot 1", "disk 2 may run now", "--yes")
	w.ok("instance install i-1 --disk 2 --boot 1 --yes", "disk 2 install is set")
	w.has("instances/i-1/disk1/install", false)
	w.has("instances/i-1/disk2/install", true)
	w.has("instances/i-1/disk1/nextboot", true)
	w.has("instances/i-1/install", false)
	w.ok("instance boot i-1 --disk 0")
	w.has("instances/i-1/disk2/install", false)
	w.has("instances/i-1/disk1/nextboot", false)
}

func TestInstanceBoot(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	w.write("instances/i-1/hold", "")
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk2/install", "")
	w.write("instances/i-1/disk1/nextboot", "")
	w.write("instances/i-1/disk2/nextboot", "")
	before := w.bucket()
	w.Calls()
	w.ok("instance boot i-1 --disk 0", "boot/disk0 is set", "Next boot: stays in the memory OS")
	b := w.bucket()
	for _, key := range []string{
		"instances/i-1/hold",
		"instances/i-1/boot/disk1",
		"instances/i-1/disk1/install",
		"instances/i-1/disk2/install",
		"instances/i-1/disk1/nextboot",
		"instances/i-1/disk2/nextboot",
	} {
		if _, ok := b[key]; ok {
			t.Errorf("boot disk 0 left %s", key)
		}
	}
	if _, ok := b["instances/i-1/boot/disk0"]; !ok {
		t.Fatal("want boot/disk0")
	}
	w.rebooted("instance boot --disk 0")
	for _, drop := range []string{
		"instances/i-1/hold",
		"instances/i-1/boot/disk1",
		"instances/i-1/disk1/install",
		"instances/i-1/disk2/install",
		"instances/i-1/disk1/nextboot",
		"instances/i-1/disk2/nextboot",
		"instances/i-1/boot/disk0",
	} {
		delete(before, drop)
	}
	for k, v := range before {
		if b[k] != v {
			t.Errorf("unrelated %s changed: %q -> %q", k, v, b[k])
		}
	}

	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	w.write("instances/i-1/boot/disk0", "")
	w.refused("instance boot i-1 --disk 1", "disk 1", "nothing was written")
	w.Calls()

	w.write("instances/i-1/status", statusBody(starts, "disk2", "", "img2"))
	w.write("instances/i-1/boot/disk0", "")
	w.refused("instance boot i-1 --disk 2", "/dev/sdc", "nothing was written")
	w.Calls()
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.ok("instance boot i-1 --disk 2", "Next boot: boots disk 2")

	w.addAssigned("i-2")
	w.addAssigned("i-3")
	w.write("instances/i-2/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-2/boot/disk1", "")
	w.write("instances/i-3/status", statusBody(runs, "disk0", "", ""))
	w.write("instances/i-3/boot/disk0", "")
	w.refused("instance boot i-2 i-3 --disk 1", "disk 1", "nothing was written")
	w.rebooted("batch E4")

	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/boot/disk1", "")
	w.aged("instances/i-1/disk1/install", "", time.Hour)
	w.ok("instance boot i-1 --disk 1 --reboot", "boot/disk1 is set")
	w.has("instances/i-1/disk1/install", false)
	w.rebooted("boot cancels pending install", "i-1")

	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/boot/disk1", "")
	w.Calls()
	written := false
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject instances/i-1/boot/disk1" {
			written = true
		}
		if written && call == "s3:ListBucket" {
			w.write("instances/i-1/boot/disk2", "")
		}
		return 0, ""
	}
	w.fails("instance boot i-1 --disk 1 --reboot", "do not reboot")
	w.has("instances/i-1/boot/disk2", true)
	w.rebooted("readback fail")
	w.Fail = nil

	w.ok("instance boot i-1 --disk 0 --reboot", "boot/disk0 is set")
	w.rebooted("disk 0 reboot without yes", "i-1")
}

// A command for a large fleet may take long. Only its single calls have a limit.
func TestNoTimeLimit(t *testing.T) {
	newWorld(t)
	limited := true
	commands = append(commands, command{name: "test", run: func(ctx context.Context, _ *call) error { _, limited = ctx.Deadline(); return nil }})
	defer func() { commands = commands[:len(commands)-1] }()
	if err := run([]string{"test"}, nil); err != nil || limited {
		t.Errorf("a command of the operator has a time limit: %v (%v)", limited, err)
	}
}

func TestPendingInstallReboot(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.ok("instance install i-1 --disk 2 --boot 2")
	w.refused("instance reboot i-1", "wipe disk 2", "--yes")
	w.refused("instance install i-1 --disk 1,2 --boot 2", "may run now", "--yes")
	w.ok("instance install i-1 --disk 1,2 --boot 2 --yes")
	w.ok("instance hold i-1")
	w.refused("instance clear-hold i-1 --reboot", "wipe disk 1 and disk 2", "--yes")
	before := w.bucket()
	delete(before, "instances/i-1/hold")
	w.Calls()
	w.ok("instance clear-hold i-1 --yes")
	if calls := w.Calls(); !slices.Equal(calls, []string{"s3:DeleteObject instances/i-1/hold"}) || !maps.Equal(w.bucket(), before) {
		t.Fatalf("only hold may change, calls %v, bucket %v", calls, w.bucket())
	}
	w.ok("instance reboot i-1 --yes")
	if calls := w.Calls(); !slices.Equal(calls, []string{"ec2:RebootInstances(dry run) i-1", "ec2:RebootInstances i-1"}) {
		t.Fatalf("expected only EC2 calls, got %v", calls)
	}
	w.addAssigned("i-2")
	w.write("instances/i-1/hold", "")
	w.write("instances/i-2/hold", "")
	w.write("instances/i-2/disk2/install", "")
	w.refused("instance clear-hold i-1 i-2 --reboot --yes", "/dev/sdc")
	w.ok("instance reboot i-2 --yes", "/dev/sdc", "the memory OS stays")
	w.rebooted("hold wins over a missing disk", "i-2")
}

func TestRebootRequestChanged(t *testing.T) {
	for _, command := range []string{"reboot i-1", "clear-hold i-1 --reboot"} {
		t.Run(command, func(t *testing.T) {
			w := newWorld(t)
			if strings.HasPrefix(command, "clear-hold") {
				w.write("instances/i-1/hold", "")
			}
			w.Fail = func(call string) (int, string) {
				if call == "ec2:RebootInstances(dry run) i-1" {
					w.write("instances/i-1/disk1/install", "")
				}
				return 0, ""
			}
			w.fails("instance "+command, "disk1/install changed", "do not reboot")
			w.has("instances/i-1/disk1/install", true)
			w.has("instances/i-1/hold", strings.HasPrefix(command, "clear-hold"))
			w.rebooted("a new install request")
		})
	}
}

func TestSelfRequestFreshListing(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.PageSize = 1
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk2/nextboot", "")
	w.write("instances/i-1/status", "unreadable")
	w.write("instances/i-2/hold", "")
	w.Fail = func(call string) (int, string) {
		if call != "s3:ListBucket" {
			t.Errorf("unexpected AWS request: %s", call)
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	read := func() bootRequest {
		t.Helper()
		names, err := listRequestNames(t.Context(), self)
		if err != nil {
			t.Fatal(err)
		}
		return bootRequestFromNames(names)
	}
	if got := read(); got.hold || !got.disk1Install || got.nextboot != "disk2" || got.problem != "" {
		t.Fatalf("wrong paginated request: %+v", got)
	}
	w.write("instances/i-1/hold", "")
	if got := read(); !got.hold || got.disk1Install || got.nextboot != "" {
		t.Fatalf("did not see new hold: %+v", got)
	}
	w.Fail = func(string) (int, string) { return 403, "AccessDenied" }
	if _, err := listRequestNames(t.Context(), self); err == nil {
		t.Fatal("ignored an S3 list error")
	}
}

func TestSingleSettingLineBreak(t *testing.T) {
	w := newWorld(t)
	before := w.bucket()
	for _, sep := range []string{"\n", "\r"} {
		err := run([]string{"definition", "set", "default", "--transition=kexec" + sep + "STAGE0_SCRIPTS=missing.sh"}, &strings.Builder{})
		if err == nil || !strings.Contains(err.Error(), "line break") || !maps.Equal(before, w.bucket()) {
			t.Errorf("setting with %q: %v", sep, err)
		}
	}
}

func TestFailedRebootPendingInstall(t *testing.T) {
	for action, command := range map[string]string{
		"reboot":     "reboot i-1 --yes",
		"clear-hold": "clear-hold i-1 --reboot --yes",
		"install":    "install i-1 --disk 1 --reboot --yes",
		"hold":       "hold i-1 --reboot",
	} {
		t.Run(action, func(t *testing.T) {
			w := newWorld(t)
			w.ok("instance install i-1 --disk 1 --yes")
			if action == "clear-hold" {
				w.ok("instance hold i-1")
			}
			w.Fail = func(call string) (int, string) {
				if call == "ec2:RebootInstances i-1" {
					return 403, "UnauthorizedOperation"
				}
				return 0, ""
			}
			_, err := w.run("instance "+command, []string{"UnauthorizedOperation"})
			if err == nil || strings.Contains(err.Error(), "starts the install") != (action != "hold") {
				t.Errorf("wrong warning: %v", err)
			}
		})
	}
}
