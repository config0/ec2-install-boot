//go:build stage1

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestStage1TwoDiskSelfShowListsWithoutSettingsReads(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Query().Get("list-type") != "2" ||
			r.URL.Query().Get("prefix") != "instances/i-1/" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<ListBucketResult><Contents><Key>instances/i-1/boot/disk1</Key></Contents></ListBucketResult>`)
	}))
	defer server.Close()
	cfg := aws.Config{Region: "eu-west-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: &server.URL}
	self := thisInstance{id: "i-1", group: "web", bucket: newBucket(cfg, "b")}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, "INSTANCE_ID=i-1\n") || !strings.Contains(out, "BOOT=disk1\n") {
		t.Fatalf("want request lines from listing only:\n%s", out)
	}
	for _, line := range []string{"DISK1_KERNEL_OPTIONS=\n", "DISK2_KERNEL_OPTIONS=\n", "REQUEST_AT=absent\n"} {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q in\n%s", line, out)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("want one listing and no object reads, got %d S3 calls", n)
	}
}
