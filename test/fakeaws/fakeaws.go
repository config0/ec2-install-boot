// Package fakeaws is the part of AWS that ec2-install-boot uses, for its tests: the metadata service, S3, EC2
// and SSM on one address. The unit tests and the QEMU test use the same one. It knows two callers and gives
// each only the rights that the README lists: the role of an instance and the operator.
package fakeaws

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Bucket is the name of the one bucket. The access keys of the two callers.
const (
	Bucket      = "my-bucket"
	RoleKey     = "AKIDFROMROLE"
	OperatorKey = "AKIDOPERATOR"
)

// Instance is one EC2 instance, as the fake shows it.
type Instance struct {
	State      string // default running
	Tags       map[string]string
	NoMetaTags bool // tags are not allowed in the metadata
	NoProfile  bool
	Volumes    []string
	// Ping is the last ping of its SSM agent. Zero: SSM does not know the instance.
	Ping time.Time
	// Record is /etc/ec2-install-boot.json in the OS that runs. Empty: there is no such file.
	Record string
	// Silent lets the SSM agent take a command and never answer it.
	Silent bool
}

// New returns an instance of this bucket with a group, and with its SSM agent online.
func New(group string) *Instance {
	i := &Instance{Tags: map[string]string{"ec2-install-boot-bucket": Bucket}, Volumes: []string{"/dev/xvda", "/dev/sdb"}, Ping: time.Now()}
	if group != "" {
		i.Tags["ec2-install-boot-group-id"] = group
	}
	return i
}

// Server is the fake. Dir holds the objects of the bucket as files.
type Server struct {
	Dir       string
	Instances map[string]*Instance
	PageSize  int // of the lists of S3, EC2 and SSM. Default 1000, and 10 for SSM, as in AWS
	// Fail can make a call fail, with a status and an error code. The call is its IAM action and its object,
	// such as "s3:PutObject instances/i-1/hold". Status 0 lets it go on.
	Fail func(call string) (status int, code string)
	// Rebooted is told of each instance that is rebooted.
	Rebooted func(id string)
	// Disk2Attached lets QEMU expose an additional EBS volume on the next EC2 read.
	Disk2Attached func(id string) bool

	mu    sync.Mutex
	calls []string
}

// Calls returns the calls that changed something or were refused to do so, in order, and forgets them.
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

// Edit changes the instances while the server answers nobody else.
func (s *Server) Edit(change func(instances map[string]*Instance)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s.Instances)
}

// refused says if the caller may not do this, or if the test makes it fail. It answers then.
func (s *Server) refused(w http.ResponseWriter, r *http.Request, call string) bool {
	action, object, _ := strings.Cut(call, " ")
	if !slices.Contains([]string{"s3:GetObject", "s3:ListBucket", "ec2:DescribeInstances", "ssm:DescribeInstanceInformation", "ssm:GetCommandInvocation"}, action) {
		s.calls = append(s.calls, call)
	}
	auth := r.Header.Get("Authorization")
	team := match(object, "teams/*/*/*/definition.env", "teams/*/*/*/role-?*.id")
	parent := match(object, "teams/*/.created_at", "teams/*/*/.created_at")
	allowed := false
	switch {
	case strings.Contains(auth, "Credential="+RoleKey+"/"):
		// The fake metadata service uses the instance ID as its session token.
		id := r.Header.Get("X-Amz-Security-Token")
		rel, own := strings.CutPrefix(object, "instances/"+id+"/")
		known := s.Instances[id] != nil
		own = own && known
		allowed = action == "s3:ListBucket" ||
			action == "s3:GetObject" && (match(object, "definitions/*/*", "scripts/*") || own || known && (team || object == "used/"+id)) ||
			own && action == "s3:PutObject" && match(rel, "status", "boot/disk1", "boot/disk2", "disk1/installed.json", "disk2/installed.json") ||
			own && action == "s3:DeleteObject" && (strings.HasPrefix(rel, "boot/") ||
				match(rel, "disk1/install", "disk1/nextboot", "disk1/installed.json", "disk2/install", "disk2/nextboot", "disk2/installed.json"))
	case strings.Contains(auth, "Credential="+OperatorKey+"/"):
		allowed = !strings.HasPrefix(action, "s3:") || action == "s3:ListBucket" ||
			team || parent || match(object, "instances/*/assigned/*/*/*", "instances/*/unassigned/*", "instances/*/unassigned/*/*", "instances/*/unassigned/*/*/*") ||
			match(object, "used/*") && (action == "s3:GetObject" || action == "s3:PutObject") ||
			object == "membership.lock" && (action == "s3:GetObject" || action == "s3:DeleteObject" ||
				action == "s3:PutObject" && r.Header.Get("If-None-Match") == "*") ||
			match(object, "definitions/*/*", "scripts/*", "instances/*/*", "instances/*/boot/*", "instances/*/disk1/*", "instances/*/disk2/*")
	}
	// The filesystem must not resolve an authorized key to a different object.
	if strings.HasPrefix(action, "s3:") && object != "" && path.Clean(object) != object {
		allowed = false
	}
	status, code := http.StatusForbidden, "AccessDenied"
	if allowed {
		status = 0
		if s.Fail != nil {
			status, code = s.Fail(call)
		}
	}
	if status == 0 {
		return false
	}
	w.WriteHeader(status)
	if strings.HasPrefix(action, "ec2:") {
		fmt.Fprintf(w, "<Response><Errors><Error><Code>%s</Code><Message>%s</Message></Error></Errors></Response>", code, call)
	} else if strings.HasPrefix(action, "ssm:") {
		fmt.Fprintf(w, `{"__type":%q}`, code)
	} else {
		fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, call)
	}
	return true
}

func match(object string, patterns ...string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, object); return ok })
}

// ServeHTTP answers for S3, EC2 and SSM.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key, ok := strings.CutPrefix(r.URL.Path, "/"+Bucket); ok {
		s.s3(w, r, strings.TrimPrefix(key, "/"))
	} else if r.Header.Get("X-Amz-Target") == "AmazonSSM.DescribeInstanceInformation" {
		s.ssm(w, r)
	} else if target, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), "AmazonSSM."); ok {
		s.runCommand(w, r, target)
	} else if r.Method == http.MethodPost && r.URL.Path == "/" {
		s.ec2(w, r)
	} else {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, "<Error><Code>NoSuchBucket</Code></Error>")
	}
}

func etag(data []byte) string { return fmt.Sprintf("%q", fmt.Sprintf("%x", sha256.Sum256(data))) }

func (s *Server) s3(w http.ResponseWriter, r *http.Request, key string) {
	if key == "" {
		s.listObjects(w, r)
		return
	}
	call := map[string]string{http.MethodGet: "s3:GetObject", http.MethodPut: "s3:PutObject", http.MethodDelete: "s3:DeleteObject"}[r.Method] + " " + key
	if s.refused(w, r, call) {
		return
	}
	name := filepath.Join(s.Dir, filepath.Clean("/"+key))
	old, err := os.ReadFile(name)
	// A prefix directory is not an object, and a file has no children.
	missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.ENOTDIR)
	fail := func(status int, code string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
	}
	switch r.Method {
	case http.MethodGet:
		if missing {
			fail(http.StatusNotFound, "NoSuchKey")
			return
		}
		if info, err := os.Stat(name); err == nil {
			w.Header().Set("Last-Modified", info.ModTime().UTC().Format(http.TimeFormat))
		}
		w.Header().Set("ETag", etag(old))
		w.Write(old)
	case http.MethodPut:
		if want := r.Header.Get("If-Match"); want != "" && missing {
			fail(http.StatusNotFound, "NoSuchKey")
			return
		} else if want != "" && want != etag(old) || r.Header.Get("If-None-Match") == "*" && !missing {
			fail(http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		data, err := io.ReadAll(r.Body)
		if err == nil && strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") {
			err = errors.New("the fake does not read aws-chunked bodies")
		}
		if err == nil {
			err = os.MkdirAll(filepath.Dir(name), 0o755)
		}
		if err == nil {
			err = os.WriteFile(name, data, 0o644)
		}
		if err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("ETag", etag(data))
	case http.MethodDelete:
		if want := r.Header.Get("If-Match"); want != "" {
			if missing {
				fail(http.StatusNotFound, "NoSuchKey")
				return
			}
			if want != etag(old) {
				fail(http.StatusPreconditionFailed, "PreconditionFailed")
				return
			}
		}
		if !missing {
			os.Remove(name)
			for dir := filepath.Dir(name); dir != filepath.Clean(s.Dir); dir = filepath.Dir(dir) {
				if os.Remove(dir) != nil {
					break // S3 has no empty folders
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) pageSize(or int) int {
	if s.PageSize > 0 {
		return s.PageSize
	}
	return or
}

// page returns one page of a list and the token of the next. The token is the index it starts at.
func page[T any](all []T, token string, size int) (part []T, next string) {
	start, _ := strconv.Atoi(token)
	end := min(start+size, len(all))
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return all[min(start, len(all)):end], next
}

func (s *Server) listObjects(w http.ResponseWriter, r *http.Request) {
	if s.refused(w, r, "s3:ListBucket") {
		return
	}
	type content struct {
		Key          string
		Size         int64
		LastModified string
		ETag         string
	}
	var all []content
	filepath.WalkDir(s.Dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		key, _ := filepath.Rel(s.Dir, name)
		info, err := d.Info()
		if err == nil && strings.HasPrefix(key, r.URL.Query().Get("prefix")) {
			tag := ""
			if data, readErr := os.ReadFile(name); readErr == nil {
				tag = etag(data)
			}
			all = append(all, content{key, info.Size(), info.ModTime().UTC().Format("2006-01-02T15:04:05.000Z"), tag})
		}
		return err
	})
	part, next := page(all, r.URL.Query().Get("continuation-token"), s.pageSize(1000))
	xml.NewEncoder(w).Encode(struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
		Contents              []content
	}{IsTruncated: next != "", NextContinuationToken: next, Contents: part})
}

func (s *Server) ids() []string {
	var ids []string
	for id := range s.Instances {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

type tag struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}
type device struct {
	Name string `xml:"deviceName"`
}
type item struct {
	ID       string   `xml:"instanceId"`
	State    string   `xml:"instanceState>name"`
	Tags     []tag    `xml:"tagSet>item"`
	MetaTags string   `xml:"metadataOptions>instanceMetadataTags"`
	Profile  *string  `xml:"iamInstanceProfile>arn"`
	Volumes  []device `xml:"blockDeviceMapping>item"`
}

func (s *Server) ec2(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	values := func(prefix string) []string {
		var all []string
		for n := 1; r.Form.Has(prefix + strconv.Itoa(n)); n++ {
			all = append(all, r.Form.Get(prefix+strconv.Itoa(n)))
		}
		return all
	}
	switch r.Form.Get("Action") {
	case "RebootInstances":
		ids := values("InstanceId.")
		dry := r.Form.Get("DryRun") == "true"
		call := "ec2:RebootInstances " + strings.Join(ids, " ")
		if dry {
			call = "ec2:RebootInstances(dry run) " + strings.Join(ids, " ")
		}
		if s.refused(w, r, call) {
			return
		}
		if dry {
			w.WriteHeader(http.StatusPreconditionFailed)
			fmt.Fprint(w, "<Response><Errors><Error><Code>DryRunOperation</Code><Message>Request would have succeeded</Message></Error></Errors></Response>")
			return
		}
		for _, id := range ids {
			if s.Rebooted != nil {
				s.Rebooted(id)
			}
		}
		fmt.Fprint(w, "<RebootInstancesResponse><return>true</return></RebootInstancesResponse>")
	case "DescribeInstances":
		if s.refused(w, r, "ec2:DescribeInstances") {
			return
		}
		filter, wanted := r.Form.Get("Filter.1.Name"), values("Filter.1.Value.")
		var all []item
		for _, id := range s.ids() {
			i := s.Instances[id]
			hasTag := slices.ContainsFunc(wanted, func(k string) bool { _, ok := i.Tags[k]; return ok })
			if filter == "instance-id" && !slices.Contains(wanted, id) || filter == "tag-key" && !hasTag {
				continue
			}
			n := item{ID: id, State: i.State, MetaTags: "enabled"}
			if n.State == "" {
				n.State = "running"
			}
			if i.NoMetaTags {
				n.MetaTags = "disabled"
			}
			if !i.NoProfile {
				arn := "arn:aws:iam::123456789012:instance-profile/x"
				n.Profile = &arn
			}
			for k, v := range i.Tags {
				n.Tags = append(n.Tags, tag{k, v})
			}
			for _, v := range i.Volumes {
				n.Volumes = append(n.Volumes, device{v})
			}
			if s.Disk2Attached != nil && s.Disk2Attached(id) {
				n.Volumes = append(n.Volumes, device{"/dev/sdc"})
			}
			all = append(all, n)
		}
		part, next := page(all, r.Form.Get("NextToken"), s.pageSize(1000))
		xml.NewEncoder(w).Encode(struct {
			XMLName xml.Name `xml:"DescribeInstancesResponse"`
			Items   []item   `xml:"reservationSet>item>instancesSet>item"`
			Next    string   `xml:"nextToken,omitempty"`
		}{Items: part, Next: next})
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (s *Server) ssm(w http.ResponseWriter, r *http.Request) {
	if s.refused(w, r, "ssm:DescribeInstanceInformation") {
		return
	}
	var in struct {
		Filters    []struct{ Values []string }
		MaxResults int
		NextToken  string
	}
	json.NewDecoder(r.Body).Decode(&in)
	type info struct {
		InstanceId, PingStatus string
		LastPingDateTime       float64
	}
	var all []info
	for _, id := range s.ids() {
		i := s.Instances[id]
		if i.Ping.IsZero() || len(in.Filters) > 0 && !slices.Contains(in.Filters[0].Values, id) {
			continue
		}
		all = append(all, info{id, "Online", float64(i.Ping.Unix())})
	}
	if in.MaxResults == 0 {
		in.MaxResults = 10
	}
	part, next := page(all, in.NextToken, s.pageSize(in.MaxResults))
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	json.NewEncoder(w).Encode(map[string]any{"InstanceInformationList": part, "NextToken": next})
}

// runCommand knows one command, which reads the identity in the OS that runs, on one instance.
func (s *Server) runCommand(w http.ResponseWriter, r *http.Request, target string) {
	var in struct {
		DocumentName, InstanceId string
		InstanceIds              []string
		Parameters               map[string][]string
	}
	json.NewDecoder(r.Body).Decode(&in)
	id := in.InstanceId
	if len(in.InstanceIds) == 1 {
		id = in.InstanceIds[0]
	}
	if s.refused(w, r, "ssm:"+target+" "+id) {
		return
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	i := s.Instances[id]
	switch {
	case i == nil || i.Ping.IsZero():
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"__type":"InvalidInstanceId"}`)
	case target == "SendCommand" && in.DocumentName == "AWS-RunShellScript" && len(in.InstanceIds) == 1 &&
		slices.Equal(in.Parameters["commands"], []string{"cat /etc/ec2-install-boot.json"}):
		fmt.Fprint(w, `{"Command":{"CommandId":"command-1"}}`)
	case target == "GetCommandInvocation" && i.Silent:
		fmt.Fprint(w, `{"Status":"InProgress"}`)
	case target == "GetCommandInvocation" && i.Record == "":
		fmt.Fprint(w, `{"Status":"Failed","StandardErrorContent":"cat: /etc/ec2-install-boot.json: No such file or directory"}`)
	case target == "GetCommandInvocation":
		json.NewEncoder(w).Encode(map[string]string{"Status": "Success", "StandardOutputContent": i.Record})
	default:
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"__type":"ValidationException"}`)
	}
}

// Metadata is the metadata service of one instance. It answers IMDSv2 only: a request without the
// token is refused.
func Metadata(id, group string) http.Handler {
	files := map[string]string{
		"/latest/meta-data/instance-id":                             id,
		"/latest/meta-data/tags/instance/ec2-install-boot-bucket":   Bucket,
		"/latest/meta-data/tags/instance/ec2-install-boot-group-id": group,
		"/latest/meta-data/iam/security-credentials/":               "role",
		"/latest/meta-data/iam/security-credentials/role": `{"Code":"Success","Type":"AWS-HMAC","AccessKeyId":"` + RoleKey +
			`","SecretAccessKey":"s","Token":"` + id + `","LastUpdated":"2026-01-01T00:00:00Z","Expiration":"2099-01-01T00:00:00Z"}`,
		"/latest/dynamic/instance-identity/document": `{"region":"eu-west-1"}`,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" {
			w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
			fmt.Fprint(w, "the-token")
			return
		}
		if r.Header.Get("X-Aws-Ec2-Metadata-Token") != "the-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, ok := files[r.URL.Path]
		if !ok || body == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, body)
	})
}
