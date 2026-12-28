// The UI against a fake of AWS and of Docker Hub, with a filled bucket, so that a person or a browser test can use it.
//
// usage: ui_demo UI_BINARY
//
// The fake of Docker Hub is on 127.0.0.1:443 with its own certificate, which the UI trusts through SSL_CERT_FILE.
// The container must give index.docker.io the address 127.0.0.1. The fake of EC2 acts on a reboot as the machines do:
// the memory OS writes runs in instances/<id>/status two seconds later, may finish boot markers two seconds after that,
// and the SSM agent answers again two seconds after the last status write.
//
// The fake of AWS is on port 8486, which the UI and the AWS CLI use as their endpoint. Under /control it has what a test
// needs and the UI cannot do: launch and end an instance, read the bucket, and read the calls that changed something.
//
// Used by: task ui-demo and task ui-test
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

const (
	rocky  = "docker.io/config0/ec2-boot-image-rocky"
	ubuntu = "docker.io/config0/ec2-boot-image-ubuntu"
	// The commit that the memory OS puts in status.
	commit = "5f0c1b8e7a3d49a6b2c1e8f04d7a9b3c6e1f2a85"
	// The address of the fake of AWS, for the UI and for a person with the AWS CLI.
	endpoint = "http://127.0.0.1:8486"
)

const demoStep = 2 * time.Second

const (
	web1, web2, web3, web4 = "i-0a1b2c3d4e5f60718", "i-0b7e41c9a2d835f06", "i-04c9d8e17f6a2b350", "i-0e52f1a6b9c3d7480"
	api1, api2, db1        = "i-09d3a7c5e1f8b2640", "i-03f6b8d2a4e917c5d", "i-0c18e5f3d7a9b4262"
)

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// serveHub serves the images on 127.0.0.1:443 as index.docker.io, and returns the file with the certificate.
func serveHub(dir string, images []string) string {
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "index.docker.io"}, DNSNames: []string{"index.docker.io"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(7 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der := must(x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key))
	certificate := must(x509.ParseCertificate(der))
	file := filepath.Join(dir, "hub.pem")
	check(os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))

	listener := must(tls.Listen("tcp", "127.0.0.1:443", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}))
	go func() {
		log.Fatal(http.Serve(listener, registry.New(registry.Logger(log.New(io.Discard, "", 0)))))
	}()

	trust := x509.NewCertPool()
	trust.AddCert(certificate)
	push := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: trust},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:443")
		},
	}
	for _, image := range images {
		check(remote.Write(must(name.ParseReference(image)), empty.Image, remote.WithTransport(push)))
	}
	return file
}

// statusBodyAt is instances/<id>/status as in section 8 of docs/two-os-disks-design.md.
func statusBodyAt(at time.Time, word, boot, disk1, disk2 string, lines ...string) string {
	text := at.UTC().Format(time.RFC3339) + " " + commit + " " + word + "\nBOOT=" + boot + "\nDISK1=" + disk1 + "\nDISK2=" + disk2 + "\n"
	for _, line := range lines {
		text += line + "\n"
	}
	return text
}

func jsonStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key].(string)
	if !ok {
		return ""
	}
	return v
}

func jsonBool(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func diskStageImages(m map[string]any, disk int) (stage1, stage2 string) {
	if disk == 1 {
		return jsonStr(m, "DISK1_STAGE1_IMAGE"), jsonStr(m, "DISK1_STAGE2_IMAGE")
	}
	return jsonStr(m, "DISK2_STAGE1_IMAGE"), jsonStr(m, "DISK2_STAGE2_IMAGE")
}

func installedLog(disk int, one, two string) []string {
	dev, mark := "/dev/nvme1n1", "disk1"
	if disk == 2 {
		dev, mark = "/dev/nvme2n1", "disk2"
	}
	return []string{
		"looking up " + one + " and " + two,
		"writing the stage 1 files of " + one + " to disk 0",
		"wrote the stage 1 files of " + one + " to disk 0: /run/ec2-install-boot/disk0/stage1-initrd.img 62M /run/ec2-install-boot/disk0/stage1-vmlinuz 15M",
		"installing " + two + " on " + dev,
		"installed " + two + " on " + dev,
		"deleted " + mark + "/install in S3",
	}
}

func installLogLines(show map[string]any) []string {
	var lines []string
	if jsonBool(show, "DISK1_INSTALL") {
		one, two := diskStageImages(show, 1)
		lines = append(lines, installedLog(1, one, two)...)
	}
	if jsonBool(show, "DISK2_INSTALL") {
		one, two := diskStageImages(show, 2)
		lines = append(lines, installedLog(2, one, two)...)
	}
	return lines
}

func afterInstallDiskImages(show map[string]any, disk1, disk2 string) (string, string) {
	if jsonBool(show, "DISK1_INSTALL") {
		if _, two := diskStageImages(show, 1); two != "" {
			disk1 = two
		}
	}
	if jsonBool(show, "DISK2_INSTALL") {
		if _, two := diskStageImages(show, 2); two != "" {
			disk2 = two
		}
	}
	return disk1, disk2
}

func installPending(show map[string]any) bool {
	return jsonBool(show, "DISK1_INSTALL") || jsonBool(show, "DISK2_INSTALL")
}

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: ui_demo UI_BINARY")
	}
	tmp := must(os.MkdirTemp("", "ec2-install-boot-ui-demo-*"))
	dir := filepath.Join(tmp, "bucket")
	writeAt := func(key, body string, at time.Time) {
		name := filepath.Join(dir, key)
		check(os.MkdirAll(filepath.Dir(name), 0o755))
		check(os.WriteFile(name+".part", []byte(body), 0o644))
		check(os.Chtimes(name+".part", at, at))
		check(os.Rename(name+".part", name))
	}
	write := func(key, body string, ago time.Duration) {
		writeAt(key, body, time.Now().Add(-ago))
	}
	writeBootDisk0At := func(id string, at time.Time) {
		writeAt("instances/"+id+"/boot/disk0", fmt.Sprintf("ui-demo-%x\n", time.Now().UnixNano()), at)
	}
	writeBootDisk0 := func(id string, ago time.Duration) {
		writeBootDisk0At(id, time.Now().Add(-ago))
	}
	writeBootMarkerAt := func(id, disk string, at time.Time) {
		writeAt("instances/"+id+"/boot/"+disk, "", at)
	}
	writeStatusAt := func(id, word, boot, disk1, disk2 string, at time.Time, lines ...string) {
		writeAt("instances/"+id+"/status", statusBodyAt(at, word, boot, disk1, disk2, lines...), at)
	}
	writeStatus := func(id, word, boot, disk1, disk2 string, ago time.Duration, lines ...string) {
		writeStatusAt(id, word, boot, disk1, disk2, time.Now().Add(-ago), lines...)
	}
	// starts status must be newer than its boot marker so instance show can tell which OS runs.
	writeStarts := func(id, bootDisk, bootWord, disk1, disk2 string, ago time.Duration, lines ...string) {
		at := time.Now().Add(-ago)
		writeBootMarkerAt(id, bootDisk, at.Add(-time.Second))
		writeStatusAt(id, "starts", bootWord, disk1, disk2, at, lines...)
	}
	instPath := func(id, rel string) string { return filepath.Join(dir, "instances", id, rel) }
	readBootDisk0 := func(id string) string {
		data, _ := os.ReadFile(instPath(id, "boot/disk0"))
		return string(data)
	}
	statusDisks := func(id string) (disk1, disk2 string) {
		data, _ := os.ReadFile(instPath(id, "status"))
		for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			if after, ok := strings.CutPrefix(line, "DISK1="); ok {
				disk1 = after
			}
			if after, ok := strings.CutPrefix(line, "DISK2="); ok {
				disk2 = after
			}
		}
		return disk1, disk2
	}

	var images []string
	for _, base := range []string{rocky + ":10", rocky + ":9", ubuntu + ":26.04", rocky + ":" + commit + "-10"} {
		images = append(images, base+"-stage1", base+"-stage2")
	}
	caFile := serveHub(tmp, images)

	rocky9s1, rocky9s2 := rocky+":9-stage1", rocky+":9-stage2"
	rocky10s1, rocky10s2 := rocky+":10-stage1", rocky+":10-stage2"
	ubuntu26s1, ubuntu26s2 := ubuntu+":26.04-stage1", ubuntu+":26.04-stage2"

	pair := func(base, tag string) string {
		return "STAGE1_IMAGE=" + base + ":" + tag + "-stage1\nSTAGE2_IMAGE=" + base + ":" + tag + "-stage2\n"
	}
	write("definitions/default/definition.env", pair(rocky, "10"), 48*time.Hour)
	write("definitions/web/definition.env", pair(rocky, "9")+"STAGE2_SCRIPTS=10-hostname.sh,30-agent.sh\n", 26*time.Hour)
	write("definitions/api/definition.env", pair(ubuntu, "26.04")+"TRANSITION=kexec\nSTAGE2_SCRIPTS=20-ssh-keys.sh\n", 5*time.Hour)
	write("scripts/10-hostname.sh", "#!/bin/bash\nset -euo pipefail\n# Name the machine after its EC2 name tag.\ntoken=$(curl -fsS -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)\nhostnamectl set-hostname \"$(curl -fsS -H \"X-aws-ec2-metadata-token: $token\" http://169.254.169.254/latest/meta-data/tags/instance/Name)\"\n", 30*time.Hour)
	write("scripts/20-ssh-keys.sh", "#!/bin/bash\nset -euo pipefail\n# Let the operators in.\ninstall -d -m 700 /root/.ssh\nec2-install-boot self get keys/operators > /root/.ssh/authorized_keys\n", 6*time.Hour)
	write("scripts/30-agent.sh", "#!/bin/bash\nset -euo pipefail\nsystemctl enable --now amazon-ssm-agent\n", 30*time.Hour)
	write("scratch/notes.txt", "to delete\n", 72*time.Hour)

	doneIntoStage1 := "install is done: rebooting into stage 1"

	// web-01: OS 1 running, second volume attached, Rocky 9 on disk 1 and Rocky 10 on disk 2 (deploy / rollback demo).
	writeStarts(web1, "disk1", "disk1", rocky9s2, rocky10s2, 3*time.Hour, append(installedLog(1, rocky9s1, rocky9s2), doneIntoStage1)...)

	writeStarts(web2, "disk1", "disk1", rocky9s2, "", 26*time.Hour, append(installedLog(1, rocky9s1, rocky9s2), doneIntoStage1)...)

	write("instances/"+web3+"/hold", "hold "+rand.Text(), 21*time.Minute)
	writeBootDisk0(web3, 22*time.Minute)
	writeStatus(web3, "stays", "disk0", rocky9s2, "", 20*time.Minute, "hold is in S3: staying in the memory OS. No disk is touched, and every other file in S3 is left as it is")

	writeBootDisk0(web4, 4*time.Minute)
	write("instances/"+web4+"/disk1/install", "", 3*time.Minute)
	writeStatus(web4, "runs", "disk0", rocky9s2, "", 90*time.Second, installedLog(1, rocky9s1, rocky9s2)[:2]...)

	writeStarts(api2, "disk1", "disk1", ubuntu26s2, "", 5*24*time.Hour, append(installedLog(1, ubuntu26s1, ubuntu26s2), doneIntoStage1)...)

	write("instances/"+db1+"/disk1/definition.env", "TRANSITION=kexec\n", 40*time.Hour)
	writeStarts(db1, "disk1", "disk1", rocky10s2, "", 40*time.Hour, append(installedLog(1, rocky10s1, rocky10s2), doneIntoStage1)...)

	api1Status := time.Now().Add(-12 * time.Minute)
	writeBootMarkerAt(api1, "disk1", api1Status.Add(-3*time.Minute))
	writeStatusAt(api1, "stays", "disk0", ubuntu26s2, "", api1Status,
		"stage 1 could not boot stage 2: kernel panic - not syncing: VFS: Unable to mount root fs on unknown-block(259,2)",
		"staying in the memory OS. A reboot tries stage 1 again, and disk1/install in S3 installs disk 1 again")

	role := func(path, id, definition string) {
		write("teams/"+path+"/role-"+id+".id", "", 48*time.Hour)
		write("teams/"+path+"/definition.env", "DEFINITION="+definition+"\n", 48*time.Hour)
	}
	role("demo/app/web", "web", "web")
	role("demo/app/api", "api", "api")
	role("demo/app/db", "db", "default")
	role("demo/app/default", "default", "default")
	role("data/clickhouse/server", "server", "default")

	assign := func(id, name string) {
		write("used/"+id, "", 0)
		write("instances/"+id+"/assigned/demo/app/"+name, "", 0)
	}
	machine := func(name string, ping time.Duration, disk2 bool) *fakeaws.Instance {
		i := fakeaws.New("")
		i.Tags["Name"] = name
		i.Ping = time.Now().Add(-ping)
		if disk2 {
			i.Volumes = []string{"/dev/xvda", "/dev/sdb", "/dev/sdc"}
		}
		return i
	}
	instances := map[string]*fakeaws.Instance{
		web1: machine("web-01", 40*time.Second, true),
		web2: machine("web-02", 2*time.Minute, false),
		web3: machine("web-03", 3*time.Minute, false),
		web4: machine("web-04", 90*time.Second, false),
		api1: machine("api-01", 4*time.Minute, false),
		api2: machine("api-02", 0, false),
		db1:  machine("db-01", time.Minute, false),
	}
	for _, id := range []string{web1, web2, web3, web4} {
		assign(id, "web")
	}
	assign(api1, "api")
	assign(api2, "api")
	assign(db1, "db")
	instances[api2].State = "stopped"
	instances[api2].Ping = time.Time{}

	srv := &fakeaws.Server{Dir: dir, Instances: instances}

	env := append(os.Environ(),
		"AWS_ENDPOINT_URL="+endpoint, "AWS_REGION=eu-west-1",
		"AWS_ACCESS_KEY_ID="+fakeaws.OperatorKey, "AWS_SECRET_ACCESS_KEY=secret", "AWS_SESSION_TOKEN=",
		"AWS_CONFIG_FILE=/none", "AWS_SHARED_CREDENTIALS_FILE=/none",
		"SSL_CERT_FILE="+caFile,
		"EC2_INSTALL_BOOT_BUCKET="+fakeaws.Bucket)
	showInstance := func(id string) map[string]any {
		show := exec.Command(os.Args[1], "instance", "show", id, "--json")
		show.Env = env
		out, err := show.Output()
		if err != nil {
			log.Printf("instance show %s failed: %v", id, err)
			return nil
		}
		var doc map[string]any
		if json.Unmarshal(out, &doc) != nil {
			log.Printf("instance show %s is not JSON", id)
			return nil
		}
		return doc
	}
	applyInstall := func(id string, show map[string]any, disk0Before string, at time.Time) {
		if jsonBool(show, "HOLD") || !installPending(show) || readBootDisk0(id) != disk0Before {
			return
		}
		lines := installLogLines(show)
		if readBootDisk0(id) != disk0Before {
			return
		}
		if jsonBool(show, "DISK1_INSTALL") {
			_ = os.Remove(instPath(id, "disk1/install"))
		}
		if jsonBool(show, "DISK2_INSTALL") {
			_ = os.Remove(instPath(id, "disk2/install"))
		}
		next := jsonStr(show, "NEXTBOOT")
		switch next {
		case "disk1":
			_ = os.Remove(instPath(id, "disk1/nextboot"))
		case "disk2":
			_ = os.Remove(instPath(id, "disk2/nextboot"))
		}
		if readBootDisk0(id) != disk0Before {
			return
		}
		d1, d2 := statusDisks(id)
		d1, d2 = afterInstallDiskImages(show, d1, d2)
		word, boot := "stays", "disk0"
		tail := "the install is done: staying in the memory OS"
		if next == "disk1" || next == "disk2" {
			_ = os.Remove(instPath(id, "boot/disk0"))
			writeBootMarkerAt(id, next, at.Add(-time.Second))
			word, boot = "starts", next
			tail = "install is done: rebooting into stage 1 of " + next
		}
		lines = append(lines, tail)
		writeStatusAt(id, word, boot, d1, d2, at, lines...)
	}
	bootTarget := func(id string, show map[string]any, at time.Time) {
		if jsonBool(show, "HOLD") || installPending(show) {
			return
		}
		req := jsonStr(show, "REQUESTED_BOOT")
		if req == "" {
			req = "disk0"
		}
		d1 := jsonStr(show, "DISK1")
		d2 := jsonStr(show, "DISK2")
		if d1 == "" {
			d1, d2 = statusDisks(id)
		}
		switch req {
		case "disk1", "disk2":
			writeStatusAt(id, "starts", req, d1, d2, at, "nothing is pending in S3: rebooting into "+req)
		case "disk0":
			writeStatusAt(id, "stays", "disk0", d1, d2, at, "nothing to do in S3: staying in the memory OS")
		}
	}
	const holdStatusLine = "hold is in S3: staying in the memory OS. No disk is touched, and every other file in S3 is left as it is"
	pingSSM := func(id string) {
		time.Sleep(demoStep)
		srv.Edit(func(all map[string]*fakeaws.Instance) {
			if all[id] != nil {
				all[id].Ping = time.Now()
			}
		})
	}
	srv.Rebooted = func(id string) {
		if instances[id] == nil {
			return
		}
		go func() {
			time.Sleep(demoStep)
			show := showInstance(id)
			if show == nil {
				return
			}
			disk0Before := readBootDisk0(id)

			if jsonBool(show, "HOLD") {
				show = showInstance(id)
				if show == nil || !jsonBool(show, "HOLD") {
					pingSSM(id)
					return
				}
				d1, d2 := statusDisks(id)
				writeStatusAt(id, "stays", "disk0", d1, d2, time.Now(), holdStatusLine)
				pingSSM(id)
				return
			}

			if installPending(show) {
				show = showInstance(id)
				if show == nil || jsonBool(show, "HOLD") || !installPending(show) {
					pingSSM(id)
					return
				}
				d1, d2 := statusDisks(id)
				lines := installLogLines(show)
				first := "the memory OS runs"
				if len(lines) > 0 {
					first = lines[0]
				}
				writeStatusAt(id, "runs", "disk0", d1, d2, time.Now(), first)
				time.Sleep(demoStep)
				show = showInstance(id)
				if show == nil || jsonBool(show, "HOLD") || !installPending(show) {
					pingSSM(id)
					return
				}
				if readBootDisk0(id) != disk0Before {
					pingSSM(id)
					return
				}
				applyInstall(id, show, disk0Before, time.Now())
			} else {
				time.Sleep(demoStep)
				show = showInstance(id)
				if show == nil || jsonBool(show, "HOLD") || installPending(show) {
					pingSSM(id)
					return
				}
				bootTarget(id, show, time.Now())
			}
			pingSSM(id)
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /control/launch", func(w http.ResponseWriter, r *http.Request) {
		id := fmt.Sprintf("i-0%016x", time.Now().UnixNano()&0xfffffffffffffff)
		disk2 := r.URL.Query().Get("disk2") == "1"
		m := machine(r.URL.Query().Get("name"), 0, disk2)
		msg := "nothing is pending in S3, and disk 0 has no stage 1: staying in the memory OS. Put disk1/install in S3 to install disk 1"
		if r.URL.Query().Get("standby") == "1" {
			id = "i-0ab100"
			m.Tags["ec2-install-boot-pool"] = "unassigned/data/clickhouse"
			msg = "refusing the request: missing membership under instances/" + id + "/"
		} else {
			assign(id, "default")
		}
		srv.Edit(func(all map[string]*fakeaws.Instance) { all[id] = m })
		at := time.Now()
		writeBootDisk0At(id, at.Add(-time.Second))
		writeStatusAt(id, "stays", "disk0", "", "", at, msg)
		fmt.Fprint(w, id)
	})
	mux.HandleFunc("POST /control/state", func(w http.ResponseWriter, r *http.Request) {
		id, state := r.URL.Query().Get("id"), r.URL.Query().Get("state")
		srv.Edit(func(all map[string]*fakeaws.Instance) {
			if state == "gone" {
				delete(all, id)
			} else {
				all[id].State = state
			}
		})
	})
	mux.HandleFunc("GET /control/calls", func(w http.ResponseWriter, r *http.Request) {
		check(json.NewEncoder(w).Encode(append([]string{}, srv.Calls()...)))
	})
	mux.HandleFunc("GET /control/keys", func(w http.ResponseWriter, r *http.Request) {
		var keys []string
		filepath.WalkDir(dir, func(name string, d os.DirEntry, err error) error {
			key, _ := filepath.Rel(dir, name)
			if err == nil && !d.IsDir() && strings.HasPrefix(key, r.URL.Query().Get("prefix")) {
				keys = append(keys, key)
			}
			return err
		})
		slices.Sort(keys)
		check(json.NewEncoder(w).Encode(append([]string{}, keys...)))
	})
	mux.HandleFunc("GET /control/file", func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(filepath.Join(dir, filepath.Clean("/"+r.URL.Query().Get("key"))))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Write(data)
	})
	mux.Handle("/", srv)
	go func() {
		log.Fatal(http.ListenAndServe(":8486", mux))
	}()

	cmd := exec.Command(os.Args[1], "ui", "--listen", "127.0.0.1:8484")
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "127.0.0.1:8484"})
	go func() {
		log.Fatal(http.ListenAndServe(":8485", proxy))
	}()
	fmt.Println("Open http://127.0.0.1:8484/")
	check(cmd.Run())
}
