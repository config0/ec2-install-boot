//go:build !stage1

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// command is one command: its line in the usage, and what it runs. The table below drives the
// dispatch, --help and the usage in the README, so that they cannot differ.
type command struct {
	name  string
	args  string // as the usage shows them. "..." takes more than one
	about string
	flags string // those of the flags in dispatch that it takes
	run   func(context.Context, *call) error
	// onInstance is set for the commands of the boot script, which take the bucket from the instance tags.
	onInstance func(args []string, out io.Writer) error
}

const keyArgs = "[--stage0-scripts LIST] [--stage2-scripts LIST] [--stage1-image IMAGE] [--stage2-image IMAGE] [--transition switchroot|kexec] [--kernel-options LINE]"

var commands []command

func init() {
	run = dispatch
	commands = []command{
		{"check", "[--json]", "Read the whole bucket, EC2 and the registries, and print each mistake and what to do.\nExit 1 when there is an error.", "json", check, nil},
		{"definition list", "[--json]", "", "json", definitionList, nil},
		{"definition show", "NAME [--json]", "Each key an instance with this definition gets, and the file it comes from.", "json", definitionShow, nil},
		{"definition create", "NAME " + keyArgs, "", "keys", definitionCreate, nil},
		{"definition set", "NAME " + keyArgs, "Change the keys given and keep the others. An empty value removes a key: --transition=", "keys", definitionSet, nil},
		{"definition delete", "NAME", "Refused while an instance uses it.", "", definitionDelete, nil},
		{"team list", "[--json]", "EXISTS is no for a path that roles use and that has no .created_at.", "json", teamList, nil},
		{"team create", "TEAM", "Write teams/TEAM/.created_at. An empty team stays until you delete it.", "", teamCreate, nil},
		{"team delete", "TEAM [--yes]", "Refused while the team has an application.", "yes", teamDelete, nil},
		{"application list", "[--json]", "", "json", applicationList, nil},
		{"application create", "TEAM/APPLICATION", "The team must exist.", "", applicationCreate, nil},
		{"application delete", "TEAM/APPLICATION [--yes]", "Refused while the application has a role.", "yes", applicationDelete, nil},
		{"role list", "[--json]", "", "json", roleList, nil},
		{"role create", "ROLE --definition NAME", "ROLE is a lowercase team/application/role path. NAME is a shared definition. The application must exist.\nRun it again to finish a role that lacks its ID or its definition.", "named-definition", roleCreate, nil},
		{"role set", "ROLE --definition NAME", "", "named-definition", roleSet, nil},
		{"role delete", "ROLE [--yes]", "", "yes", roleDelete, nil},
		{"standby list", "[--json]", "Show membership and readiness for every known instance.", "json", standbyList, nil},
		{"standby enroll", "ID [--yes]", "Use the EC2 pool or role ID tag. --yes confirms a new, clean, trusted launch.\nReboots it once through EC2 when the memory OS reported before the standby hold.", "yes", standbyEnroll, nil},
		{"standby reserve", "ID POOL [--yes]", "POOL is unassigned, optionally followed by /team, /team/application or /team/application/role.", "yes", standbyReserve, nil},
		{"standby assign", "ROLE [--id ID] [--yes]", "Without --id the Go utility selects a matching standby instance.", "id yes", standbyAssign, nil},
		{"script list", "[--json]", "", "json", scriptList, nil},
		{"script show", "NAME", "The script itself, on stdout.", "", scriptShow, nil},
		{"script set", "NAME FILE [--yes]", "Upload FILE as scripts/NAME, for STAGE0_SCRIPTS and STAGE2_SCRIPTS. --yes replaces a script with other content.\nThe memory OS uses the new script at the next install of each disk that names it.", "yes", scriptSet, nil},
		{"script delete", "NAME", "Refused while a definition or an instance names it.", "", scriptDelete, nil},
		{"instance list", "[--definition NAME] [--ids] [--json]", "The instances of this bucket, where each one is, and what is wrong with it.\n--definition: only those that use NAME. --ids: only the IDs of those that run.", "json definition-filter ids", instanceList, nil},
		{"instance show", "ID [--json]", "What is set, where each key comes from, where the instance is and what its next boot does.", "json", instanceShow, nil},
		{"instance set", "ID... [--disk 1|2] [--definition NAME] " + keyArgs, "Change the keys given for these instances only. An empty value removes a key.", "keys definition disk", instanceSet, nil},
		{"instance boot", "ID... --disk 0|1|2 [--reboot] [--yes]", "Boot the selected disk next and cancel any waiting install.", "reboot yes disk", instanceBoot, nil},
		{"instance install", "ID... --disk 1|2|1,2 [--boot 1|2] [--reboot] [--yes]", "Wipe the selected OS disk or disks and install stage 1 and stage 2 from their definitions.\nWithout --boot the machine stays in the memory OS after the install.", "reboot yes disk boot", instanceInstall, nil},
		{"instance hold", "ID... [--reboot] [--yes]", "The next boot stays in stage 0, with SSM, and touches no disk.", "reboot yes", instanceHold, nil},
		{"instance clear-hold", "ID... [--reboot] [--yes]", "", "reboot yes", instanceClearHold, nil},
		{"instance reboot", "ID... [--yes]", "", "yes", instanceReboot, nil},
		{"instance verify", "ID [--json]", "Read " + installedRecordPath + " in the OS that runs, through SSM, and compare it with diskN/installed.json.\nFails unless they are the same. It does not check the services of the OS.", "json", instanceVerify, nil},
		{"instance forget", "ID...", "Delete the folder of an instance that EC2 shows as terminated. It does not terminate anything.", "", instanceForgetCLI, nil},
		{"workflow", "ID", "What runs now, what is on each disk, and the workflow commands that make sense now.", "", workflowAdviceCLI, nil},
		{"workflow setup", "ID [--definition NAME] [--yes] [--no-wait]", "Install on every attached OS disk and boot disk 1.", "yes named-definition no-wait", workflowCLI("setup"), nil},
		{"workflow boot", "ID --disk 0|1|2 [--yes] [--no-wait]", "Boot the selected disk and cancel any pending install.", "yes disk no-wait", workflowCLI("boot"), nil},
		{"workflow deploy", "ID [--disk 1|2] [--definition NAME] [--boot 1|2] [--yes] [--no-wait]",
			"Install on the selected disk. By default use the inactive disk, or disk 1 if it is the only OS disk.\nBoot the newly installed OS unless --boot specifies a different disk.", "yes named-definition disk boot no-wait", workflowCLI("deploy"), nil},
		{"workflow repair", "ID [--no-wait]", "Set hold and reboot into the memory OS without touching either OS disk.", "no-wait", workflowCLI("repair"), nil},
		{"workflow resume", "ID [--yes] [--no-wait]", "Clear hold and follow the request in S3. Use this to retry a failed install.", "yes no-wait", workflowCLI("resume"), nil},
		{"workflow watch", "ID [--once]", "Follow a machine that is on its way.\nWith --once, exit 0 done, 1 failed, 2 could not look, 3 not yet.", "once", workflowWatchCLI, nil},
		{"version", "", "The commit this program was built from.", "", nil,
			func(_ []string, out io.Writer) error { _, err := fmt.Fprintln(out, version); return err }},

		{"self show", "", "What S3 says about this instance, for the boot scripts.", "", nil,
			func(_ []string, out io.Writer) error {
				return onInstance(func(ctx context.Context) error { return selfShow(ctx, out) })
			}},
		{"self get", "KEY", "Write an object of the bucket to stdout.", "", nil,
			func(args []string, out io.Writer) error {
				return onInstance(func(ctx context.Context) error { return selfGet(ctx, args[0], out) })
			}},
		{"self delete", "KEY", "Delete a bucket object except protected membership, role, preparation, use and lock keys.", "", nil,
			func(args []string, _ io.Writer) error {
				return onInstance(func(ctx context.Context) error { return selfDelete(ctx, args[0]) })
			}},
		{"self installation", "disk1|disk2 INSTALL_ID", "Write the identity in diskN/install to stdout. Fail when the request has another ID.", "", nil,
			func(args []string, out io.Writer) error {
				return onInstance(func(ctx context.Context) error { return selfInstallation(ctx, args[0], args[1], out) })
			}},
		{"self installed", "disk1|disk2 FILE", "Write FILE as diskN/installed.json after the install is complete.", "", nil,
			func(args []string, _ io.Writer) error {
				return onInstance(func(ctx context.Context) error { return selfInstalled(ctx, args[0], args[1]) })
			}},
		{"self status", "runs|stays|starts [BOOT DISK1 DISK2]", "Write instances/<id>/status, with the last lines of the boot service.", "", nil,
			runSelfStatus},
		{"self boot", "disk1|disk2", "Remove the other boot/ files and write this one.", "", nil,
			runSelfBoot},
		{"lookup", "IMAGE...", "Fail when a registry does not have one of the images.", "", nil,
			func(args []string, _ io.Writer) error {
				return onInstance(func(ctx context.Context) error {
					for _, image := range args {
						if _, err := lookup(ctx, image); err != nil {
							return err
						}
					}
					return nil
				})
			}},
		// export has its own limit, on the time without data.
		{"export", "IMAGE", "Write the files of an OCI image to stdout, as tar.", "", nil,
			func(args []string, out io.Writer) error { return retryable(export(context.Background(), args[0], out)) }},
	}
}

func selfGet(ctx context.Context, key string, out io.Writer) error {
	t, err := openThisInstance(ctx)
	if err != nil {
		return err
	}
	data, found, err := t.bucket.get(ctx, key)
	if err == nil && !found {
		err = fmt.Errorf("%s does not exist", key)
	}
	if err != nil {
		return err
	}
	_, err = out.Write(data)
	return err
}

func selfDelete(ctx context.Context, key string) error {
	root, rest, _ := strings.Cut(key, "/")
	_, marker, _ := strings.Cut(rest, "/")
	if !fs.ValidPath(key) || root == "used" || root == "teams" || key == membershipLockKey ||
		root == "instances" && (membershipName(marker) || marker == "prepare") {
		return fmt.Errorf("self delete refuses reserved key %q", key)
	}
	t, err := openThisInstance(ctx)
	if err != nil {
		return err
	}
	return t.bucket.delete(ctx, key)
}

func selfInstallDisk(name string) (int, error) {
	if name != "disk1" && name != "disk2" {
		return 0, fmt.Errorf("the disk is disk1 or disk2, not %q", name)
	}
	return int(name[4] - '0'), nil
}

// selfInstallation gives the memory OS the identity of the install that it checked with self show.
func selfInstallation(ctx context.Context, name, id string, out io.Writer) error {
	disk, err := selfInstallDisk(name)
	if err != nil {
		return err
	}
	t, err := openThisInstance(ctx)
	if err != nil {
		return err
	}
	key := instanceFile(t.id, installFile(disk))
	data, _, err := t.bucket.get(ctx, key)
	if err != nil {
		return err
	}
	i, err := parseInstallation(key, data)
	if err != nil {
		return err
	}
	if i.ID != id {
		return fmt.Errorf("%s now has installation %s, not %s", key, i.ID, id)
	}
	_, err = out.Write(i.bytes())
	return err
}

// selfInstalled records what a completed install put on the disk, also when S3 has a newer request by now.
func selfInstalled(ctx context.Context, name, file string) error {
	disk, err := selfInstallDisk(name)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	i, err := parseInstallation(file, data)
	if err != nil {
		return err
	}
	t, err := openThisInstance(ctx)
	if err != nil {
		return err
	}
	return t.bucket.put(ctx, instanceFile(t.id, installedFile(disk)), i.bytes(), nil)
}

// wants is the number of arguments that the command needs: the words before the first flag.
func (c command) wants() int {
	required, _, _ := strings.Cut(c.args, "[")
	required, _, _ = strings.Cut(required, "--")
	return len(strings.Fields(required))
}

// usage is the lines of a command in the help.
func (c command) usage() string {
	s := "  " + strings.TrimSpace(c.name+" "+c.args) + "\n"
	if c.about != "" {
		s += "      " + strings.ReplaceAll(c.about, "\n", "\n      ") + "\n"
	}
	return s
}

// usagePage is the whole help. The README has the same text, and a test compares the two.
func usagePage() string {
	var operator, self string
	for _, c := range commands {
		if c.run != nil || c.name == "version" {
			operator += c.usage()
		} else {
			self += c.usage()
		}
	}
	return `usage: ec2-install-boot COMMAND [--bucket BUCKET]

The bucket can also come from EC2_INSTALL_BOOT_BUCKET, the region and the credentials from the usual AWS
settings, such as AWS_REGION and AWS_PROFILE. COMMAND --help prints the lines of one command.
--reboot reboots each instance with EC2 after its file is written.
--yes goes on after a warning. Without it, a command that needs it prints the warning and stops.
LIST names scripts, with commas and no spaces: 10-disk.sh,50-install.sh. They run sorted by name.

` + operator + `
On the instance, with the bucket from its tags:

` + self
}

// call is one run of a command of the operator.
type call struct {
	*account
	out                io.Writer
	confirmation       string          // preview echoed by the HTTP caller
	ask                string          // the machine page: what a workflow must always ask before it writes
	page               *machinePreview // the machine page: what the operator sees and confirms
	typed              string          // the command line, to repeat it with --yes
	args               []string
	listen             string
	json, yes, reboot  bool
	statusBeforeReboot time.Time // last S3 report before a single instance reboot
	workflowOnce       bool
	workflowNoWait     bool
	ids                bool
	definition         string            // shared definition name or instance list filter
	given              map[string]string // the keys to set
	disk               int               // instance set: 1 or 2; 0 means not given yet (default 1). instance boot: 0, 1 or 2
	diskGiven          bool              // instance boot requires --disk; instance set uses disk only when this is set
	installMask        int               // instance install: bitmask 1 disk 1, 2 disk 2
	installNextboot    int               // instance install: 0 memory OS, 1 or 2 boot that disk after install
}

var validID = regexp.MustCompile(`^i-[0-9a-f]+$`)

func flagOf(key string) string { return strings.ToLower(strings.ReplaceAll(key, "_", "-")) }

// setInstallDisk is the --disk flag of instance install: 1, 2 or 1,2.
func (c *call) setInstallDisk(v string) error {
	if c.diskGiven {
		return errors.New("give --disk only once")
	}
	switch v {
	case "1", "2":
		c.installMask = int(v[0] - '0')
	case "1,2":
		c.installMask = 3
	default:
		return fmt.Errorf("--disk must be 1, 2 or 1,2, not %q", v)
	}
	c.diskGiven = true
	return nil
}

// setOperatorBootDisk is the --disk flag of instance boot and workflow boot: 0, 1 or 2.
func (c *call) setOperatorBootDisk(v string) error {
	if c.diskGiven {
		return errors.New("give --disk only once")
	}
	if v != "0" && v != "1" && v != "2" {
		return fmt.Errorf("--disk must be 0, 1 or 2, not %q", v)
	}
	c.disk = int(v[0] - '0')
	c.diskGiven = true
	return nil
}

// setSettingsDisk is the --disk flag of instance set and workflow deploy: 1 or 2.
func (c *call) setSettingsDisk(v string) error {
	if c.diskGiven {
		return errors.New("give --disk only once")
	}
	if v != "1" && v != "2" {
		return fmt.Errorf("--disk must be 1 or 2, not %q", v)
	}
	c.disk = int(v[0] - '0')
	c.diskGiven = true
	return nil
}

// setInstallBootTarget is the --boot flag of instance install: 1 or 2.
func (c *call) setInstallBootTarget(v string) error {
	if c.installNextboot != 0 {
		return errors.New("give --boot only once")
	}
	if v != "1" && v != "2" {
		return fmt.Errorf("--boot must be 1 or 2, not %q", v)
	}
	c.installNextboot = int(v[0] - '0')
	return nil
}

// Check the literal arguments before either interface opens a role or pool path.
func validateMembershipArgs(name string, args []string, definition string) error {
	switch name {
	case "team create", "team delete", "application create", "application delete":
		return validParent(strings.Fields(name)[0], args[0])
	case "role create", "role set":
		if definition == "" {
			return fmt.Errorf("%s needs --definition NAME", name)
		}
		if err := validDefinition(definition); err != nil {
			return err
		}
		fallthrough
	case "role delete", "standby assign":
		if !validRolePath(args[0]) {
			return fmt.Errorf("%q is not a valid role path", args[0])
		}
		if len(args) > 1 {
			return validIDs(args[1:])
		}
	case "standby reserve":
		if !validPool(args[1]) {
			return fmt.Errorf("%q is not a valid pool path", args[1])
		}
		fallthrough
	case "standby enroll":
		return validIDs(args[:1])
	}
	return nil
}

// dispatch finds the command in the table, reads its flags and runs it.
func dispatch(args []string, out io.Writer) error {
	var c command
	for _, candidate := range commands {
		if words := strings.Fields(candidate.name); len(args) >= len(words) && slices.Equal(words, args[:len(words)]) {
			c = candidate
		}
	}
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		text := usagePage()
		if c.name != "" {
			text = "usage: ec2-install-boot COMMAND [--bucket BUCKET]\n\n" + c.usage()
		}
		_, err := io.WriteString(out, text)
		return err
	}
	if len(args) == 0 {
		return errors.New(usagePage())
	}
	if c.name == "" {
		return fmt.Errorf("unknown command %q. ec2-install-boot --help lists them", strings.Join(args[:min(2, len(args))], " "))
	}

	o := &call{out: out, typed: "ec2-install-boot " + strings.Join(args, " "), given: map[string]string{}}
	flags := flag.NewFlagSet(c.name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bucketName := os.Getenv("EC2_INSTALL_BOOT_BUCKET")
	if c.run != nil {
		flags.StringVar(&bucketName, "bucket", bucketName, "")
	}
	if c.name == "ui" {
		o.listen = "127.0.0.1:8484"
		flags.StringVar(&o.listen, "listen", o.listen, "")
	}
	var assignID string
	for _, f := range strings.Fields(c.flags) {
		switch f {
		case "json":
			flags.BoolVar(&o.json, "json", false, "")
		case "yes":
			flags.BoolVar(&o.yes, "yes", false, "")
		case "reboot":
			flags.BoolVar(&o.reboot, "reboot", false, "")
		case "once":
			flags.BoolVar(&o.workflowOnce, "once", false, "")
		case "no-wait":
			flags.BoolVar(&o.workflowNoWait, "no-wait", false, "")
		case "named-definition":
			flags.Func("definition", "", func(v string) error {
				if o.definition != "" {
					return errors.New("give --definition only once")
				}
				if v == "" {
					return errors.New("--definition needs a name")
				}
				if !validName.MatchString(v) {
					return fmt.Errorf("%q is not a valid definition name", v)
				}
				o.definition = v
				return nil
			})
		case "id":
			flags.Func("id", "", func(v string) error {
				if assignID != "" {
					return errors.New("give --id only once")
				}
				if !validID.MatchString(v) {
					return fmt.Errorf("%q is not a valid instance ID", v)
				}
				assignID = v
				return nil
			})
		case "ids":
			flags.BoolVar(&o.ids, "ids", false, "")
		case "definition-filter":
			flags.StringVar(&o.definition, "definition", "", "")
		case "definition":
			flags.Func("definition", "", func(v string) error { o.given["DEFINITION"] = v; return nil })
		case "keys":
			for _, key := range keys[1:] {
				flags.Func(flagOf(key), "", func(v string) error { o.given[key] = v; return nil })
			}
		case "disk":
			flags.Func("disk", "", func(v string) error {
				switch c.name {
				case "instance install":
					return o.setInstallDisk(v)
				case "workflow boot", "instance boot":
					return o.setOperatorBootDisk(v)
				default:
					return o.setSettingsDisk(v)
				}
			})
		case "boot":
			flags.Func("boot", "", func(v string) error { return o.setInstallBootTarget(v) })
		}
	}
	// The flag package stops at the first argument that is not a flag. Go on after it.
	for rest := args[len(strings.Fields(c.name)):]; ; rest = flags.Args()[1:] {
		if err := flags.Parse(rest); err != nil {
			return fmt.Errorf("%w. The usage:\n%s", err, c.usage())
		}
		if flags.NArg() == 0 {
			break
		}
		arg := flags.Arg(0)
		if !strings.Contains(c.args, "ID...") || !validID.MatchString(arg) || !slices.Contains(o.args, arg) { // an ID given twice is one instance
			o.args = append(o.args, arg)
		}
	}
	if c.name == "self status" {
		if len(o.args) == 2 || len(o.args) == 3 {
			return fmt.Errorf("%s: give BOOT, DISK1 and DISK2 together, or leave all three out", o.args[0])
		}
		if len(o.args) != 1 && len(o.args) != 4 {
			return fmt.Errorf("%s: wrong number of arguments. The usage:\n%s", c.name, c.usage())
		}
	} else if want := c.wants(); len(o.args) < want || len(o.args) > want && !strings.Contains(c.args, "...") {
		return fmt.Errorf("%s: wrong number of arguments. The usage:\n%s", c.name, c.usage())
	}
	if c.run == nil {
		return c.onInstance(o.args, out)
	}
	if bucketName == "" {
		err := errors.New("no bucket: use --bucket or EC2_INSTALL_BOOT_BUCKET")
		if c.name == "workflow watch" && o.workflowOnce {
			return workflowWatchExit{code: 2, err: err}
		}
		return err
	}
	if assignID != "" {
		o.args = append(o.args, assignID)
	}
	if slices.Contains([]string{"team", "application", "role", "standby"}, strings.Fields(c.name)[0]) {
		if err := validateMembershipArgs(c.name, o.args, o.definition); err != nil {
			return err
		}
	} else {
		for i, arg := range o.args {
			noun, valid := strings.Fields(c.name)[0], validName
			if noun == "workflow" && !validID.MatchString(arg) {
				return fmt.Errorf("%q is not a valid instance ID", arg)
			}
			if noun == "instance" {
				valid = validID
			}
			if (i == 0 || noun == "instance") && !valid.MatchString(arg) {
				return fmt.Errorf("%q is not a valid %s name", arg, noun)
			}
		}
	}
	if strings.Contains(c.flags, "keys") && len(o.given) == 0 {
		return fmt.Errorf("%s needs a key to set. The usage:\n%s", c.name, c.usage())
	}
	if (c.name == "instance boot" || c.name == "workflow boot") && !o.diskGiven {
		return fmt.Errorf("%s needs --disk 0, 1 or 2. The usage:\n%s", c.name, c.usage())
	}
	if c.name == "instance install" && !o.diskGiven {
		return fmt.Errorf("%s needs --disk 1, 2 or 1,2. The usage:\n%s", c.name, c.usage())
	}
	ctx := context.Background()
	var err error
	if o.account, err = openAccount(ctx, bucketName); err != nil {
		if c.name == "workflow watch" && o.workflowOnce {
			return workflowWatchExit{code: 2, err: err}
		}
		return err
	}
	if err := c.run(ctx, o); err != nil {
		if a := advice(err); a != "" {
			return fmt.Errorf("%w\n%s", err, a)
		}
		return err
	}
	return nil
}

// refusal is a command that stopped before it wrote what it was asked to. yes says that --yes goes on
// in spite of it. A failure of AWS or a bad value is no refusal.
type refusal struct {
	confirmation string
	preview      *machinePreview // only for the machine page
	msg          string
	yes          bool
}

func (r refusal) Error() string { return r.msg }

// field is one named value of the output. The value nil means that it could not be read: the text says
// so, and the JSON has null.
type field struct {
	name  string
	value any // string, bool, time.Time, []string, or map[string]time.Time
}

type record []field

func (r record) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	for i, f := range r {
		if t, ok := f.value.(time.Time); ok && t.IsZero() {
			f.value = "" // there is no such time
		}
		value, err := json.Marshal(f.value)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "%c%q:%s", "{,"[min(i, 1)], f.name, value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// age is a duration as people say it: 40s, 12m, 3h, 5d.
func age(t time.Time) string {
	d := time.Since(t)
	switch {
	case t.IsZero():
		return ""
	case d < 0:
		return "0s"
	case d < 2*time.Minute:
		return fmt.Sprintf("%ds", d/time.Second)
	case d < 2*time.Hour:
		return fmt.Sprintf("%dm", d/time.Minute)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dd", d/(24*time.Hour))
}

func text(value any) string {
	switch v := value.(type) {
	case nil:
		return "not read"
	case bool:
		return map[bool]string{true: "yes", false: "no"}[v]
	case time.Time:
		return age(v)
	case []string:
		return strings.Join(v, "; ")
	case map[string]time.Time:
		var all []string
		for _, name := range slices.Sorted(maps.Keys(v)) {
			all = append(all, name+" "+age(v[name]))
		}
		return strings.Join(all, ", ")
	}
	return fmt.Sprint(value)
}

func (c *call) printJSON(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "%s\n", data)
	return err
}

// print prints one thing: KEY=value lines, or a JSON object with the same names.
func (c *call) print(r record) error {
	if c.json {
		return c.printJSON(r)
	}
	for _, f := range r {
		value := text(f.value)
		switch v := f.value.(type) {
		case time.Time:
			if !v.IsZero() {
				value = fmt.Sprintf("%s (%s ago)", v.UTC().Format(time.RFC3339), age(v))
			}
		case []string: // lines of a log
			value = ""
			for _, line := range v {
				value += "\n  " + line
			}
		}
		if _, err := fmt.Fprintf(c.out, "%s=%s\n", f.name, value); err != nil {
			return err
		}
	}
	return nil
}

// printTable prints a list: columns, or a JSON array of objects with the same names.
func (c *call) printTable(records []record) error {
	if c.json {
		return c.printJSON(append([]record{}, records...)) // an empty list is [], not null
	}
	if len(records) == 0 {
		return nil
	}
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	row := func(r record, cell func(field) string) {
		var cells []string
		for _, f := range r {
			cells = append(cells, cell(f))
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	row(records[0], func(f field) string { return f.name })
	for _, r := range records {
		row(r, func(f field) string { return cmp.Or(text(f.value), "-") })
	}
	return w.Flush()
}

func (c *call) say(format string, args ...any) { fmt.Fprintf(c.out, format+"\n", args...) }
