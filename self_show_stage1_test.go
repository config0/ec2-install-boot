//go:build stage1

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestStage1TwoDiskSelfShowWithoutSettingsReads(t *testing.T) {
	for _, tc := range []struct {
		name, extra, deny, role, boot string
	}{
		{"assigned", "", "", "role-web", "disk1"},
		{"held", "hold", "", "role-web", "disk0"},
		{"preparing", "prepare", "", "role-web", "disk0"},
		{"held preparing", "hold prepare", "", "role-web", "disk0"},
		{"conflict", "unassigned/", "", "", "disk0"},
		{"denied", "", "used/i-1", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write %s", r.Method)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				const assignment = "instances/i-1/assigned/test/app/web"
				const roleID = "teams/test/app/web/role-web.id"
				switch r.URL.Query().Get("prefix") {
				case "instances/i-1/":
					fmt.Fprintf(w, "<ListBucketResult><Contents><Key>instances/i-1/boot/disk1</Key></Contents><Contents><Key>%s</Key></Contents>", assignment)
					for _, name := range strings.Fields(tc.extra) {
						fmt.Fprintf(w, "<Contents><Key>instances/i-1/%s</Key></Contents>", name)
					}
					fmt.Fprint(w, "</ListBucketResult>")
				case "teams/":
					fmt.Fprintf(w, "<ListBucketResult><Contents><Key>%s</Key></Contents><Contents><Key>teams/test/app/web/definition.env</Key></Contents></ListBucketResult>", roleID)
				default:
					key := strings.TrimPrefix(r.URL.Path, "/b/")
					switch key {
					case roleID, "used/i-1", assignment, "instances/i-1/prepare":
						if key == tc.deny {
							w.WriteHeader(http.StatusForbidden)
						}
					default:
						t.Errorf("unexpected read %s", r.URL)
						w.WriteHeader(http.StatusForbidden)
					}
				}
			}))
			defer server.Close()
			cfg := aws.Config{Region: "eu-west-1", Credentials: aws.AnonymousCredentials{}, BaseEndpoint: &server.URL}
			self := thisInstance{id: "i-1", bucket: newBucket(cfg, "b")}
			var buf bytes.Buffer
			err := self.twoDiskSelfShow(t.Context(), &buf)
			if tc.deny != "" {
				if err == nil || !strings.Contains(err.Error(), tc.deny) || buf.Len() != 0 {
					t.Fatalf("denied read: %v %q", err, buf.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out := buf.String()
			if strings.Contains(tc.extra, "prepare") {
				hold := yesNo(strings.Contains(tc.extra, "hold"))
				if !strings.Contains(out, "HOLD="+hold+"\nBOOT=disk0\nPROBLEM=instances/i-1/prepare") {
					t.Fatalf("expected preparation problem under hold=%s:\n%s", hold, out)
				}
			}
			if !strings.HasPrefix(out, "INSTANCE_ID=i-1\nROLE_ID="+tc.role+"\n") || !strings.Contains(out, "\nBOOT="+tc.boot+"\n") {
				t.Fatalf("wrong ownership or selection:\n%s", out)
			}
			for _, line := range []string{"DISK1_KERNEL_OPTIONS=\n", "DISK2_KERNEL_OPTIONS=\n", "REQUEST_AT=absent\n"} {
				if !strings.Contains(out, line) {
					t.Fatalf("missing %q in\n%s", line, out)
				}
			}
		})
	}
}
