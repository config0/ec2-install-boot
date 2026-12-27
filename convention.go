package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
)

// reader is the part of S3 that the lookup uses.
type reader interface {
	get(ctx context.Context, key string) (data []byte, found bool, err error)
}

// keys are the keys of a definition.env file, in the order they are written. DEFINITION is only for
// the file of an instance. The others are looked up, each on its own and as a whole: lists are not merged.
var keys = []string{"DEFINITION", "STAGE0_SCRIPTS", "STAGE2_SCRIPTS", "STAGE1_IMAGE", "STAGE2_IMAGE", "TRANSITION", "KERNEL_OPTIONS"}

// selfShowKeys are what resolve prints for the boot scripts until self show is disk-aware.
var selfShowKeys = []string{"STAGE0_SCRIPTS", "STAGE2_SCRIPTS", "STAGE1_IMAGE", "STAGE2_IMAGE", "TRANSITION"}

// definition is the content of a definition.env file: the keys that have a value.
type definition map[string]string

func (d definition) String() string {
	s := ""
	for _, key := range keys {
		if d[key] != "" {
			s += key + "=" + d[key] + "\n"
		}
	}
	return s
}

func definitionFile(name string) string   { return "definitions/" + name + "/definition.env" }
func instanceFile(id, name string) string { return "instances/" + id + "/" + name }
func scriptFile(name string) string       { return "scripts/" + name }

// instanceDiskDefinitionFile is instances/<id>/disk<N>/definition.env for disk 1 or 2.
func instanceDiskDefinitionFile(id string, disk int) string {
	return fmt.Sprintf("instances/%s/disk%d/definition.env", id, disk)
}

const (
	bootDisk0 = "boot/disk0"
	bootDisk1 = "boot/disk1"
	bootDisk2 = "boot/disk2"
)

// classifyRequest takes the relative names of objects in one instance folder. It returns the state of
// section 2, hard errors E1–E3, and warnings E7. hold wins: the state is always 1 when hold is
// present, but operator mistakes E1–E3 are still reported. E4–E6 need status, definitions, or EC2.
func classifyRequest(names []string) (state int, errs, warns []string) {
	var hold, install1, install2, next1, next2 bool
	var boot []string
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		switch name {
		case "hold":
			hold = true
		case bootDisk0, bootDisk1, bootDisk2:
			boot = append(boot, name)
		case "disk1/install":
			install1 = true
		case "disk2/install":
			install2 = true
		case "disk1/nextboot":
			next1 = true
		case "disk2/nextboot":
			next2 = true
		case "status", "disk1/definition.env", "disk2/definition.env":
			// settings may always be present; not part of the request
		default:
			if strings.HasPrefix(name, "boot/") {
				boot = append(boot, name)
			} else {
				warns = append(warns, fmt.Sprintf("%s: nothing reads an object with this name", name))
			}
		}
	}
	slices.Sort(boot)

	for _, name := range boot {
		if name != bootDisk0 && name != bootDisk1 && name != bootDisk2 {
			errs = append(errs, fmt.Sprintf("%s is not a valid boot file: the name must be disk0, disk1, or disk2", name))
		}
	}
	if len(boot) > 1 {
		errs = append(errs, fmt.Sprintf("boot/ has more than one file: %s", strings.Join(boot, ", ")))
	}

	bootDisk := 0
	bootOS := false
	if len(boot) == 1 {
		switch boot[0] {
		case bootDisk1:
			bootDisk = 1
			bootOS = true
		case bootDisk2:
			bootDisk = 2
			bootOS = true
		}
	}
	for _, name := range boot {
		if name == bootDisk1 || name == bootDisk2 {
			bootOS = true
			break
		}
	}

	if bootOS && (install1 || install2) {
		var bad []string
		if install1 {
			bad = append(bad, "disk1/install")
		}
		if install2 {
			bad = append(bad, "disk2/install")
		}
		bootRef := bootDisk0
		if bootDisk == 1 {
			bootRef = bootDisk1
		} else if bootDisk == 2 {
			bootRef = bootDisk2
		} else if len(boot) > 0 {
			for _, name := range boot {
				if name == bootDisk1 || name == bootDisk2 {
					bootRef = name
					break
				}
			}
		}
		errs = append(errs, fmt.Sprintf("%s is not allowed while %s is set",
			strings.Join(bad, " and "), bootRef))
	}

	if (next1 || next2) && !install1 && !install2 {
		var bad []string
		if next1 {
			bad = append(bad, "disk1/nextboot")
		}
		if next2 {
			bad = append(bad, "disk2/nextboot")
		}
		errs = append(errs, fmt.Sprintf("%s is not allowed without an install", strings.Join(bad, " and ")))
	}
	if next1 && next2 {
		errs = append(errs, "disk1/nextboot and disk2/nextboot are not allowed together")
	}

	if hold {
		return 1, errs, warns
	}
	if len(errs) > 0 {
		return 0, errs, warns
	}

	switch bootDisk {
	case 1:
		return 3, nil, warns
	case 2:
		return 4, nil, warns
	}
	// Empty boot/ is the same as boot/disk0.
	switch {
	case !install1 && !install2:
		return 2, nil, warns
	case install1 && !install2 && !next1 && !next2:
		return 5, nil, warns
	case install1 && !install2 && next1 && !next2:
		return 6, nil, warns
	case install1 && !install2 && !next1 && next2:
		return 7, nil, warns
	case !install1 && install2 && !next1 && !next2:
		return 8, nil, warns
	case !install1 && install2 && next1 && !next2:
		return 9, nil, warns
	case !install1 && install2 && !next1 && next2:
		return 10, nil, warns
	case install1 && install2 && !next1 && !next2:
		return 11, nil, warns
	case install1 && install2 && next1 && !next2:
		return 12, nil, warns
	case install1 && install2 && !next1 && next2:
		return 13, nil, warns
	default:
		return 0, nil, warns
	}
}

// mistake is an error in the files of the bucket, which the operator fixes, as opposed to a failed read.
type mistake string

func (m mistake) Error() string { return string(m) }

func mistakef(format string, args ...any) error { return mistake(fmt.Sprintf(format, args...)) }

// kernelOptionsOK refuses values that GRUB would read as shell syntax.
func kernelOptionsOK(value string) error {
	if strings.ContainsAny(value, "\"$\\\n\r") {
		return mistakef("KERNEL_OPTIONS must not contain \", $, \\ or a line break")
	}
	return nil
}

// parseDefinition reads KEY=value lines of the file key as text. Blank lines and # comments are
// skipped. An unknown key is ignored, and warn is told.
func parseDefinition(key string, data []byte, warn func(string)) (definition, error) {
	d := definition{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		switch {
		case !ok:
			return d, mistakef("%s line %d is not KEY=value: %q", key, i+1, line)
		case !slices.Contains(keys, name):
			warn(fmt.Sprintf("%s line %d: the unknown key %q is ignored", key, i+1, name))
		case value == "":
			delete(d, name)
		default:
			if name == "KERNEL_OPTIONS" {
				if err := kernelOptionsOK(value); err != nil {
					return d, mistakef("%s: %v", key, err)
				}
			}
			d[name] = value
		}
	}
	if t := d["TRANSITION"]; t != "" && t != "switchroot" && t != "kexec" {
		return d, mistakef("%s: TRANSITION is %q, it must be switchroot or kexec", key, t)
	}
	if d["DEFINITION"] != "" && strings.HasPrefix(key, "definitions/") {
		return d, mistakef("%s: DEFINITION is only for instance files", key)
	}
	return d, nil
}

// file is one definition.env that the keys can come from.
type file struct {
	key string
	d   definition
}

func readFile(ctx context.Context, s reader, key string) (f file, found bool, err error) {
	data, found, err := s.get(ctx, key)
	if err != nil {
		return f, false, err
	}
	d, err := parseDefinition(key, data, warnOnce)
	return file{key, d}, found, err
}

// warned is the set of warnings printed. The UI runs commands at the same time, so the mutex guards it.
var (
	warned   = map[string]bool{}
	warnedMu sync.Mutex
)

// warnOnce prints a warning once, also when a command reads the same file for many instances.
func warnOnce(warning string) {
	warnedMu.Lock()
	defer warnedMu.Unlock()
	if !warned[warning] {
		warned[warning] = true
		log.Print("warning: ", warning)
	}
}

// filesOf returns the files that can hold the keys of an instance, in the order of the lookup: its
// own, the definition its DEFINITION names or else that of its group-id tag, and the default. A
// mistake in any of them is an error, never a reason to go on to the next.
func filesOf(ctx context.Context, s reader, ownKey, group string) ([]file, error) {
	own, _, err := readFile(ctx, s, ownKey)
	if err != nil {
		return nil, err
	}
	files := []file{own}
	named := own.d["DEFINITION"]
	for _, name := range slices.Compact([]string{cmp.Or(named, group), "default"}) {
		if name == "" || definitionFile(name) == ownKey {
			continue
		}
		f, found, err := readFile(ctx, s, definitionFile(name))
		if err != nil {
			return nil, err
		}
		if !found && name == named {
			return nil, mistakef("%s names DEFINITION=%s, but %s does not exist", ownKey, named, f.key)
		}
		if found {
			files = append(files, f)
		}
	}
	return files, nil
}

// diskSettings is the lookup of one disk: instances/<id>/disk<N>/definition.env, then the definition it
// names or else that of the group-id tag, then default.
func diskSettings(ctx context.Context, s reader, id, group string, disk int) (map[string]setting, error) {
	files, err := filesOf(ctx, s, instanceDiskDefinitionFile(id, disk), group)
	if err != nil {
		return nil, err
	}
	return settings(files), nil
}

// setting is the value of a key, and the file it comes from.
type setting struct{ value, from string }

// settings looks up each key on its own: the first file that has it gives it.
func settings(files []file) map[string]setting {
	found := map[string]setting{"TRANSITION": {"switchroot", "(the default)"}}
	for _, key := range keys[1:] {
		for _, f := range files {
			if v := f.d[key]; v != "" {
				found[key] = setting{v, f.key}
				break
			}
		}
	}
	return found
}

// noImage says which image is missing, in the words of the error of an install. Empty: none.
func noImage(found map[string]setting, files []file) string {
	var missing, searched []string
	for _, key := range []string{"STAGE1_IMAGE", "STAGE2_IMAGE"} {
		if found[key].value == "" {
			missing = append(missing, key)
		}
	}
	if missing == nil {
		return ""
	}
	for _, f := range files {
		searched = append(searched, f.key)
	}
	return fmt.Sprintf("no %s in %s", strings.Join(missing, " and no "), strings.Join(searched, ", "))
}

// resolved is everything that the boot scripts read from S3.
type resolved struct {
	hold    bool // the hold file exists: nothing else counts
	local   bool // the local file exists: boot stage 2, install or not
	install bool // the install file exists
	found   map[string]setting
	problem string // why stage 0 cannot install: a missing image
}

func (r resolved) String() string {
	yes := map[bool]string{true: "yes", false: "no"}
	s := fmt.Sprintf("HOLD=%s\nLOCAL=%s\nINSTALL=%s\n", yes[r.hold], yes[r.local], yes[r.install])
	for _, key := range selfShowKeys {
		s += key + "=" + r.found[key].value + "\n"
	}
	return s + "PROBLEM=" + r.problem + "\n"
}

// resolve applies the lookup order of the S3 convention to one instance.
func resolve(ctx context.Context, s reader, id, group string) (resolved, error) {
	var r resolved
	// The three files come first: with hold nothing else is read, so a broken definition.env
	// cannot keep an instance from holding. A failed read is an error, never a missing file.
	for _, f := range []struct {
		name string
		to   *bool
	}{{"hold", &r.hold}, {"local", &r.local}, {"install", &r.install}} {
		var err error
		if _, *f.to, err = s.get(ctx, instanceFile(id, f.name)); err != nil {
			return r, err
		}
	}
	if r.hold {
		return r, nil
	}
	files, err := filesOf(ctx, s, instanceFile(id, "definition.env"), group)
	if err != nil {
		return r, err
	}
	r.found = settings(files)
	r.problem = noImage(r.found, files)
	return r, nil
}
