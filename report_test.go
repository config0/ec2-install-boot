//go:build !stage1

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func TestParseStatus(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC).Format(time.RFC3339)
	valid := at + " abc starts\nBOOT=disk1\nDISK1=img1\nDISK2=img2\njournal one\nDISK1=not a field\n"
	s := parseStatus([]byte(valid))
	if s.word != starts || s.time != at || s.commit != "abc" || s.boot != "disk1" || s.disk1 != "img1" || s.disk2 != "img2" ||
		len(s.lines) != 2 || s.lines[0] != "journal one" || s.lines[1] != "DISK1=not a field" {
		t.Fatalf("valid status: %+v", s)
	}
	emptyImages := at + " x stays\nBOOT=disk0\nDISK1=\nDISK2=\nwhy\n"
	s = parseStatus([]byte(emptyImages))
	if s.boot != "disk0" || s.disk1 != "" || s.disk2 != "" || len(s.lines) != 1 || s.lines[0] != "why" {
		t.Fatalf("empty images: %+v", s)
	}
	mismatch := at + " c runs\nBOOT=disk1\nDISK1=\nDISK2=\n"
	if s := parseStatus([]byte(mismatch)); s.word != "" {
		t.Errorf("runs with BOOT=disk1: %+v", s)
	}
	badTime := "not-a-time c stays\nBOOT=disk0\nDISK1=\nDISK2=\n"
	if s := parseStatus([]byte(badTime)); s.word != "" {
		t.Errorf("bad timestamp: %+v", s)
	}
	for _, bad := range []string{
		"", "\n", "t c left\nBOOT=disk0\nDISK1=\nDISK2=\n", // left is for report, not status
		at + " c runs\nBOOT=disk0\nDISK1=\n",
		at + " c runs\nDISK1=\nDISK2=\n",
		"\x00\xff",
	} {
		if s := parseStatus([]byte(bad)); s.word != "" {
			t.Errorf("bad %q: %+v", bad, s)
		}
	}
}

func TestStatusTimestamp(t *testing.T) {
	phaseStart := time.Date(2026, 12, 27, 3, 10, 0, 0, time.UTC)
	later := time.Date(2026, 12, 27, 4, 0, 0, 0, time.UTC)

	t.Run("runs empty uses now", func(t *testing.T) {
		t.Setenv(envRunsSince, "")
		got, err := statusTimestamp(runs, later)
		if err != nil || !got.Equal(later.UTC()) {
			t.Fatalf("got %v err %v", got, err)
		}
	})

	t.Run("runs valid env ignores now", func(t *testing.T) {
		t.Setenv(envRunsSince, "2026-12-27T03:10:00Z")
		got, err := statusTimestamp(runs, later)
		if err != nil || !got.Equal(phaseStart) {
			t.Fatalf("got %v err %v", got, err)
		}
	})

	t.Run("repeated runs same phase time", func(t *testing.T) {
		t.Setenv(envRunsSince, phaseStart.Format(time.RFC3339))
		first, err := statusTimestamp(runs, phaseStart.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		second, err := statusTimestamp(runs, later)
		if err != nil || !second.Equal(first) {
			t.Fatalf("first %v second %v", first, second)
		}
	})

	t.Run("runs invalid env", func(t *testing.T) {
		t.Setenv(envRunsSince, "not-a-time")
		if _, err := statusTimestamp(runs, later); err == nil {
			t.Fatal("want error")
		}
	})

	for _, word := range []string{stays, starts} {
		t.Run(word+" ignores env", func(t *testing.T) {
			t.Setenv(envRunsSince, phaseStart.Format(time.RFC3339))
			got, err := statusTimestamp(word, later)
			if err != nil || !got.Equal(later.UTC()) {
				t.Fatalf("got %v err %v", got, err)
			}
		})
	}
}

func TestSelfStatusHandoverFailedMarker(t *testing.T) {
	w := newWorld(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", "http://"+serve(t, fakeaws.Metadata("i-1", "web").ServeHTTP))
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

func TestParseStatusHandoverFailedLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC).Format(time.RFC3339)
	body := at + " abc stays\nBOOT=disk0\nDISK1=a\nDISK2=\n" + statusLineHandoverFailed + "\nmore\n"
	st := parseStatus([]byte(body))
	if !statusReportsHandoverFailed(st) || !slices.Equal(st.lines, []string{statusLineHandoverFailed, "more"}) {
		t.Fatalf("parse: %+v", st)
	}
}
