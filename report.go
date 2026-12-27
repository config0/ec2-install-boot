package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

// Stage 0 says what it does in instances/<id>/report, so that nobody needs the serial console. The first
// line is "<time> <commit> <word>". The last lines that the boot service logged follow. The words:
const (
	runs  = "runs"  // stage 0 has started, or tries again
	stays = "stays" // it does nothing more and waits for the operator
	left  = "left"  // it reboots into stage 1
)

// starts is the status word when stage 1 boots its OS. It lives in instances/<id>/status with runs and stays.
const starts = "starts"

// envRunsSince is set by the memory OS for the whole runs phase. Section 8.
const envRunsSince = "EIB_RUNS_SINCE"

// envHandoverFailed is set only while the memory OS writes boot/ after an install (section 7).
const envHandoverFailed = "EIB_HANDOVER_FAILED"

// statusLineHandoverFailed is the first status log line after a failed install-complete self boot.
const statusLineHandoverFailed = "final boot selection failed"

// statusTimestamp is the RFC3339 time for the first line of status. Runs may use envRunsSince; stays and starts use now.
func statusTimestamp(word string, now time.Time) (time.Time, error) {
	if word != runs {
		return now.UTC(), nil
	}
	raw := strings.TrimSpace(os.Getenv(envRunsSince))
	if raw == "" {
		return now.UTC(), nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is not RFC3339: %q", envRunsSince, raw)
	}
	return at.UTC(), nil
}

// journal returns the last lines of the boot service. --sync waits for the lines that are on their way.
var journal = func(ctx context.Context) ([]byte, error) {
	if err := exec.CommandContext(ctx, "journalctl", "--sync").Run(); err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, "journalctl", "--boot", "--lines", "10", "--output", "cat", "--no-pager",
		"_SYSTEMD_UNIT=ec2-install-boot.service").Output()
}

// sanitizeLogText strips control characters except newlines. Every system on the instance can write these files.
func sanitizeLogText(data []byte) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, string(bytes.ToValidUTF8(data, []byte("?"))))
}

// report is a report as the operator reads it. The zero value means that there is none.
type report struct {
	word, time, commit string
	lines              []string
}

// parseReport takes nothing for granted: every system on the instance can write this file. Control
// characters go, because the lines end up on the terminal of the operator.
func parseReport(data []byte) report {
	text := sanitizeLogText(data)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return report{}
	}
	first := strings.Fields(lines[0])
	if len(first) != 3 || first[2] != runs && first[2] != stays && first[2] != left {
		return report{}
	}
	return report{word: first[2], time: first[0], commit: first[1], lines: lines[1:]}
}

// status is a status as the operator reads it. The zero value means that there is none or it is not valid.
type status struct {
	word, time, commit string
	boot               string // disk0, disk1 or disk2
	disk1, disk2       string
	lines              []string
}

func statusField(line string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}
	switch name {
	case "BOOT", "DISK1", "DISK2":
		return name, value, true
	default:
		return "", "", false
	}
}

// parseStatus reads instances/<id>/status. Only BOOT=, DISK1= and DISK2= right after the first line are fields.
func parseStatus(data []byte) status {
	text := sanitizeLogText(data)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 0 || lines[0] == "" {
		return status{}
	}
	first := strings.Fields(lines[0])
	if len(first) != 3 || first[2] != runs && first[2] != stays && first[2] != starts {
		return status{}
	}
	if _, err := time.Parse(time.RFC3339, first[0]); err != nil {
		return status{}
	}
	s := status{word: first[2], time: first[0], commit: first[1]}
	at := 1
	for _, key := range []string{"BOOT", "DISK1", "DISK2"} {
		if at >= len(lines) {
			return status{}
		}
		name, value, ok := statusField(lines[at])
		if !ok || name != key {
			return status{}
		}
		switch name {
		case "BOOT":
			s.boot = value
		case "DISK1":
			s.disk1 = value
		case "DISK2":
			s.disk2 = value
		}
		at++
	}
	if s.boot != "disk0" && s.boot != "disk1" && s.boot != "disk2" {
		return status{}
	}
	if !bootWordConsistent(s.word, s.boot) {
		return status{}
	}
	s.lines = lines[at:]
	return s
}

func statusReportsHandoverFailed(s status) bool {
	return len(s.lines) > 0 && s.lines[0] == statusLineHandoverFailed
}

func bootWordConsistent(word, boot string) bool {
	switch word {
	case runs, stays:
		return boot == "disk0"
	case starts:
		return boot == "disk1" || boot == "disk2"
	}
	return false
}

// selfStatus writes instances/<id>/status. triple is BOOT, DISK1 image and DISK2 image when all three are given.
func selfStatus(ctx context.Context, word string, triple []string) error {
	if word != runs && word != stays && word != starts {
		return fmt.Errorf("the status is %s, %s or %s, not %q", runs, stays, starts, word)
	}
	if len(triple) != 0 && len(triple) != 3 {
		return fmt.Errorf("%s: give BOOT, DISK1 and DISK2 together, or leave all three out", word)
	}
	if word == starts && len(triple) == 0 {
		return fmt.Errorf("%s needs BOOT to be disk1 or disk2", starts)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	t, err := openThisInstance(ctx)
	if err != nil {
		return err
	}
	boot, disk1, disk2 := "disk0", "", ""
	if len(triple) == 3 {
		boot, disk1, disk2 = triple[0], triple[1], triple[2]
		if boot != "disk0" && boot != "disk1" && boot != "disk2" {
			return fmt.Errorf("BOOT is disk0, disk1 or disk2, not %q", boot)
		}
	} else if word == runs || word == stays {
		data, _, err := t.bucket.get(ctx, instanceFile(t.id, "status"))
		if err != nil {
			return err
		}
		prev := parseStatus(data)
		disk1, disk2 = prev.disk1, prev.disk2
	}
	if !bootWordConsistent(word, boot) {
		return fmt.Errorf("%s with BOOT=%s does not match", word, boot)
	}
	lines, err := journal(ctx)
	if err != nil {
		lines = fmt.Appendf(nil, "the journal cannot be read: %v\n", err)
	}
	at, err := statusTimestamp(word, time.Now())
	if err != nil {
		return err
	}
	var body strings.Builder
	fmt.Fprintf(&body, "%s %s %s\n", at.Format(time.RFC3339), version, word)
	fmt.Fprintf(&body, "BOOT=%s\n", boot)
	fmt.Fprintf(&body, "DISK1=%s\n", disk1)
	fmt.Fprintf(&body, "DISK2=%s\n", disk2)
	if word == stays && os.Getenv(envHandoverFailed) == "yes" {
		fmt.Fprintln(&body, statusLineHandoverFailed)
	}
	body.Write(lines)
	return t.bucket.put(ctx, instanceFile(t.id, "status"), []byte(body.String()), nil)
}

// runSelfStatus is the instance command behind self status. It is used on the machine and in tests.
func runSelfStatus(args []string, out io.Writer) error {
	_ = out
	if len(args) < 1 {
		return fmt.Errorf("self status: wrong number of arguments. The usage:\n  self status runs|stays|starts [BOOT DISK1 DISK2]\n      Write instances/<id>/status, with the last lines of the boot service.")
	}
	if len(args) == 2 || len(args) == 3 {
		return fmt.Errorf("%s: give BOOT, DISK1 and DISK2 together, or leave all three out", args[0])
	}
	if len(args) > 4 {
		return fmt.Errorf("self status: wrong number of arguments. The usage:\n  self status runs|stays|starts [BOOT DISK1 DISK2]\n      Write instances/<id>/status, with the last lines of the boot service.")
	}
	var triple []string
	if len(args) == 4 {
		triple = args[1:4]
	}
	return onInstance(func(ctx context.Context) error { return selfStatus(ctx, args[0], triple) })
}
