//go:build !stage1

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/smithy-go"
)

// apiWrite answers a write with the lines that the CLI prints.
type apiWrite struct {
	Output             string    `json:"output"`
	StatusBeforeReboot time.Time `json:"status_before_reboot,omitzero"`
}

// For a NeedYes response, repeat with yes and echo Confirmation when present.
type apiErr struct {
	Error        string          `json:"error"`
	Output       string          `json:"output,omitempty"`
	Confirmation string          `json:"confirmation,omitempty"`
	NeedYes      bool            `json:"need_yes,omitempty"`
	Preview      *machinePreview `json:"preview,omitempty"`
}

// fresh is the account for one request. It has its own picture of the bucket: the requests of the UI do
// not share what they have read.
func (a *account) fresh() *account {
	b := *a
	b.objects = map[string]object{}
	b.verdicts = map[string]verdict{}
	return &b
}

// commandRun runs a command of the CLI with its output in a buffer. setup sets the arguments and flags.
func commandRun(ctx context.Context, a *account, fn func(context.Context, *call) error, setup func(*call)) (string, error) {
	return runCall(ctx, a, fn, setup, false)
}

// jsonCommand is commandRun with --json: the output is the JSON of the command.
func jsonCommand(ctx context.Context, a *account, fn func(context.Context, *call) error, setup func(*call)) (json.RawMessage, error) {
	out, err := runCall(ctx, a, fn, setup, true)
	return json.RawMessage(out), err
}

func runCall(ctx context.Context, a *account, fn func(context.Context, *call) error, setup func(*call), asJSON bool) (string, error) {
	var buf bytes.Buffer
	c := &call{account: a, out: &buf, json: asJSON, given: map[string]string{}}
	if setup != nil {
		setup(c)
	}
	err := fn(ctx, c)
	return strings.TrimRight(buf.String(), "\n"), err
}

// classify says which status an error of a command gets. A change by somebody else is 412, a refusal is
// 409, an error of AWS is 502, and the rest is a bad request. A refusal may carry a preview.
func classify(err error) (int, refusal) {
	var changed changedError
	var refused refusal
	switch {
	case errors.As(err, &changed), errors.As(err, new(replacedSettings)):
		return http.StatusPreconditionFailed, refusal{}
	case errors.As(err, &refused):
		return http.StatusConflict, refused
	case errors.As(err, new(*smithy.OperationError)):
		return http.StatusBadGateway, refusal{}
	}
	return http.StatusBadRequest, refusal{}
}

func writeAPIJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// writeAPIFail answers with the error of a command, and with what the command printed before it.
func writeAPIFail(w http.ResponseWriter, err error, out string) {
	status, refused := classify(err)
	msg := err.Error()
	if a := advice(err); a != "" && status == http.StatusBadGateway {
		msg += "\n" + a
	}
	writeAPIJSON(w, status, apiErr{Error: msg, Output: out, NeedYes: refused.yes, Confirmation: refused.confirmation, Preview: refused.preview})
}

func writeAPIStatus(w http.ResponseWriter, status int, err error) {
	writeAPIJSON(w, status, apiErr{Error: err.Error()})
}

func readBody(r *http.Request) ([]byte, error) {
	const limit = 1 << 20
	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	if errors.As(err, new(*http.MaxBytesError)) {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	return data, nil
}

func decodeBody(r *http.Request, v any) error {
	data, err := readBody(r)
	if err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("bad JSON: null body")
	}
	return decodeStrictJSON(data, v)
}

func decodeStrictJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return errors.New("bad JSON: only one value allowed")
		}
		return fmt.Errorf("bad JSON: %w", err)
	}
	return nil
}

// matches fails with changedError when the object is not the version that the caller read.
func (a *account) matches(ctx context.Context, key, want string) error {
	old, err := a.read(ctx, key)
	if err != nil {
		return err
	}
	if !old.found {
		return fmt.Errorf("%s does not exist", key)
	}
	if old.etag != want {
		return changedError(key)
	}
	return nil
}

func validIDs(ids []string) error {
	if len(ids) == 0 {
		return errors.New("ids is required")
	}
	for _, id := range ids {
		if !validID.MatchString(id) {
			return fmt.Errorf("%q is not a valid instance id", id)
		}
	}
	return nil
}

func validDefinition(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q is not a valid definition name", name)
	}
	return nil
}

// jsonDisk, jsonBoot and jsonDefinition are optional string fields in an API body.
// Omitted means CLI defaults apply. Explicit null or "" is invalid.

type jsonDisk string

func (d *jsonDisk) UnmarshalJSON(data []byte) error {
	return decodeNamedJSONField(data, "disk", (*string)(d))
}

type jsonBoot string

func (b *jsonBoot) UnmarshalJSON(data []byte) error {
	return decodeNamedJSONField(data, "boot", (*string)(b))
}

type jsonDefinition string

func (d *jsonDefinition) UnmarshalJSON(data []byte) error {
	return decodeNamedJSONField(data, "definition", (*string)(d))
}

func decodeNamedJSONField(data []byte, field string, dst *string) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return fmt.Errorf("%s cannot be null", field)
	}
	var v string
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v == "" {
		return fmt.Errorf("%s cannot be empty", field)
	}
	*dst = v
	return nil
}

type jsonConfirmation string

func (v *jsonConfirmation) UnmarshalJSON(data []byte) error {
	return decodeNamedJSONField(data, "confirmation", (*string)(v))
}

type instanceBody struct {
	Confirmation jsonConfirmation `json:"confirmation"`
	IDs          []string         `json:"ids"`
	Reboot       bool             `json:"reboot"`
	Yes          bool             `json:"yes"`
	Disk         jsonDisk         `json:"disk"`
	Boot         jsonBoot         `json:"boot"`
}

// instanceVerbs are the actions of an instance, with the command that does each.
var instanceVerbs = map[string]func(context.Context, *call) error{
	"install":    instanceInstall,
	"boot":       instanceBoot,
	"hold":       instanceHold,
	"clear-hold": instanceClearHold,
	"reboot":     instanceReboot,
	"forget":     instanceForgetCLI,
}

// takesReboot are the actions whose command has the flag --reboot.
var takesReboot = map[string]bool{"install": true, "boot": true, "hold": true, "clear-hold": true}

// instanceTakesYes are the actions whose command has the flag --yes.
var instanceTakesYes = map[string]bool{"install": true, "boot": true, "hold": true, "clear-hold": true, "reboot": true}

// instanceNeedsDisk are the actions that require a disk in the JSON body.
var instanceNeedsDisk = map[string]bool{"install": true, "boot": true}

// validKeys refuses a key that the commands do not know. DEFINITION is only for an instance.
func validKeys(given map[string]string, instance bool) error {
	if len(given) == 0 {
		return errors.New("keys is required")
	}
	for k := range given {
		if !slices.Contains(keys, k) || (k == "DEFINITION" && !instance) {
			return fmt.Errorf("%q is not a key of this file", k)
		}
	}
	return nil
}

func normalizeInstanceIDs(ids []string) ([]string, error) {
	if err := validIDs(ids); err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func instanceActionTyped(verb string, ids []string, body instanceBody) string {
	s := fmt.Sprintf("ec2-install-boot instance %s %s", verb, strings.Join(ids, " "))
	if body.Disk != "" {
		s += " --disk " + string(body.Disk)
	}
	if body.Boot != "" {
		s += " --boot " + string(body.Boot)
	}
	if body.Reboot && takesReboot[verb] {
		s += " --reboot"
	}
	return s
}

func validateInstanceAction(verb string, body instanceBody) error {
	if body.Boot != "" && verb != "install" {
		return errors.New("boot is only for install")
	}
	if body.Disk != "" && !instanceNeedsDisk[verb] {
		return errors.New("disk is only for install and boot")
	}
	if body.Reboot && !takesReboot[verb] && verb != "reboot" {
		return errors.New("reboot is not allowed for this action")
	}
	if body.Confirmation != "" && (!body.Yes || verb == "hold") {
		return errors.New("confirmation requires yes for an action with a preview")
	}
	if body.Yes && !instanceTakesYes[verb] {
		return errors.New("yes is not allowed for this action")
	}
	if instanceNeedsDisk[verb] && body.Disk == "" {
		switch verb {
		case "install":
			return fmt.Errorf("instance install needs --disk 1, 2 or 1,2")
		case "boot":
			return fmt.Errorf("instance boot needs --disk 0, 1 or 2")
		}
	}
	return nil
}

func applyInstanceActionSetters(c *call, verb string, body instanceBody) error {
	switch verb {
	case "install":
		if err := c.setInstallDisk(string(body.Disk)); err != nil {
			return err
		}
		if body.Boot != "" {
			if err := c.setInstallBootTarget(string(body.Boot)); err != nil {
				return err
			}
		}
	case "boot":
		if err := c.setOperatorBootDisk(string(body.Disk)); err != nil {
			return err
		}
	}
	return nil
}

func runInstanceVerb(ctx context.Context, a *account, verb string, body instanceBody) (apiWrite, error) {
	fn, ok := instanceVerbs[verb]
	if !ok {
		return apiWrite{}, fmt.Errorf("unknown action %q", verb)
	}
	ids, err := normalizeInstanceIDs(body.IDs)
	if err != nil {
		return apiWrite{}, err
	}
	if err := validateInstanceAction(verb, body); err != nil {
		return apiWrite{}, err
	}
	var result apiWrite
	result.Output, err = commandRun(ctx, a, func(ctx context.Context, c *call) error {
		if err := applyInstanceActionSetters(c, verb, body); err != nil {
			return err
		}
		err := fn(ctx, c)
		result.StatusBeforeReboot = c.statusBeforeReboot
		return err
	}, func(c *call) {
		c.args = ids
		c.reboot = body.Reboot
		c.yes = body.Yes
		c.confirmation = string(body.Confirmation)
		c.typed = instanceActionTyped(verb, ids, body)
	})
	return result, err
}

type instanceSetBody struct {
	IDs  []string          `json:"ids"`
	Keys map[string]string `json:"keys"`
	Disk jsonDisk          `json:"disk"`
}

func runInstanceSet(ctx context.Context, a *account, body instanceSetBody) (string, error) {
	ids, err := normalizeInstanceIDs(body.IDs)
	if err != nil {
		return "", err
	}
	if err := validKeys(body.Keys, true); err != nil {
		return "", err
	}
	disk := "1"
	if body.Disk != "" {
		disk = string(body.Disk)
	}
	return commandRun(ctx, a, func(ctx context.Context, c *call) error {
		if err := c.setSettingsDisk(disk); err != nil {
			return err
		}
		return instanceSet(ctx, c)
	}, func(c *call) {
		c.args = ids
		c.given = body.Keys
		c.typed = "ec2-install-boot instance set " + strings.Join(ids, " ")
		if body.Disk != "" {
			c.typed += " --disk " + disk
		}
	})
}

type definitionWriteBody struct {
	Keys map[string]string `json:"keys"`
}

func runDefinitionWrite(ctx context.Context, a *account, fn func(context.Context, *call) error, name string, body definitionWriteBody) (string, error) {
	if err := validDefinition(name); err != nil {
		return "", err
	}
	if err := validKeys(body.Keys, false); err != nil {
		return "", err
	}
	return commandRun(ctx, a, fn, func(c *call) {
		c.args = []string{name}
		c.given = body.Keys
	})
}

// definitionDoc is definition show, with the version of the file for If-Match.
func definitionDoc(ctx context.Context, a *account, name string) (map[string]any, error) {
	if err := validDefinition(name); err != nil {
		return nil, err
	}
	data, err := jsonCommand(ctx, a, definitionShow, func(c *call) { c.args = []string{name} })
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	obj, err := a.read(ctx, definitionFile(name))
	if err != nil {
		return nil, err
	}
	doc["ETAG"] = obj.etag
	return doc, nil
}

// readScript reads scripts/NAME.
func readScript(ctx context.Context, a *account, name string) (object, error) {
	if !validName.MatchString(name) {
		return object{}, fmt.Errorf("%q is not a valid script name", name)
	}
	obj, err := a.read(ctx, scriptFile(name))
	if err == nil && !obj.found {
		err = fmt.Errorf("%s does not exist", scriptFile(name))
	}
	return obj, err
}
