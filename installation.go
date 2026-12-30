package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// installation is the identity of one install on one disk. The Go utility writes it as the body of
// diskN/install. The memory OS copies it to installedRecordPath in the new OS, and to
// diskN/installed.json in S3 when the install is complete. All three have the same content.
type installation struct {
	ID           string `json:"installation_id"`
	Stage1Image  string `json:"stage1_image"` // as the definition says it, with the tag
	Stage1Digest string `json:"stage1_digest"`
	Stage2Image  string `json:"stage2_image"`
	Stage2Digest string `json:"stage2_digest"`
}

// installedRecordPath is the identity inside the installed OS.
const installedRecordPath = "/etc/ec2-install-boot.json"

func installFile(disk int) string   { return fmt.Sprintf("disk%d/install", disk) }
func installedFile(disk int) string { return fmt.Sprintf("disk%d/installed.json", disk) }

var (
	installationIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	digestPattern         = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imagePattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]*$`)
)

// newInstallationID is a random UUID, version 4.
func newInstallationID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (i installation) bytes() []byte {
	data, _ := json.Marshal(i) // five strings cannot fail
	return append(data, '\n')
}

func (i installation) stage1() string { return installedImage(i.Stage1Image, i.Stage1Digest) }
func (i installation) stage2() string { return installedImage(i.Stage2Image, i.Stage2Digest) }

// installedImage is the image with its tag and its digest, for people to read.
func installedImage(image, digest string) string {
	if image == "" || strings.Contains(image, "@") {
		return image
	}
	return image + "@" + digest
}

// parseInstallation reads an identity. key names the file in the error.
func parseInstallation(key string, data []byte) (installation, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return installation{}, mistakef("%s is empty. It must hold the installation ID, both images and their digests", key)
	}
	var i installation
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&i); err != nil {
		return installation{}, mistakef("%s is not a valid installation: %v", key, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return installation{}, mistakef("%s is not a valid installation: text after the JSON object", key)
	}
	for _, f := range []struct {
		name, value string
		ok          *regexp.Regexp
	}{
		{"installation_id", i.ID, installationIDPattern},
		{"stage1_image", i.Stage1Image, imagePattern},
		{"stage1_digest", i.Stage1Digest, digestPattern},
		{"stage2_image", i.Stage2Image, imagePattern},
		{"stage2_digest", i.Stage2Digest, digestPattern},
	} {
		if !f.ok.MatchString(f.value) {
			return installation{}, mistakef("%s is not a valid installation: %s is %q", key, f.name, f.value)
		}
	}
	return i, nil
}

// pinnedImage is the image by its digest, so that a moved tag cannot change what is installed.
func pinnedImage(image, digest string) string {
	name, _, _ := strings.Cut(image, "@")
	return name + "@" + digest
}
