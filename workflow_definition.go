//go:build !stage1

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// workflowDefinitionWrite is one diskN/definition.env replaced by DEFINITION=NAME only.
type workflowDefinitionWrite struct {
	key  string
	old  object
	data []byte
}

// workflowDefinitionPrep is the planned definition.env changes for a workflow install mask.
type workflowDefinitionPrep struct {
	writes   []workflowDefinitionWrite
	messages []string
}

// cloneObjectCache copies the cached objects into a fresh account. Writes on the clone do not change the source cache.
func (a *account) cloneObjectCache() *account {
	b := a.fresh()
	maps.Copy(b.objects, a.objects)
	return b
}

func workflowDefinitionOnly(name string) []byte {
	return []byte("DEFINITION=" + name + "\n")
}

func (a *account) checkDefinitionName(ctx context.Context, name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q is not a valid definition name", name)
	}
	if _, found, err := a.get(ctx, definitionFile(name)); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("%s does not exist", definitionFile(name))
	}
	return nil
}

// keysGoingFromDefinitionEnv lists known keys present in data, in keys order, without their values.
func keysGoingFromDefinitionEnv(data []byte) []string {
	present := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, _, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if slices.Contains(keys, name) {
			present[name] = true
		}
	}
	var going []string
	for _, key := range keys {
		if present[key] {
			going = append(going, key)
		}
	}
	return going
}

func workflowDefinitionDropMessage(disk int, going []string) string {
	return fmt.Sprintf("disk %d drops %s", disk, strings.Join(going, ", "))
}

// prepareWorkflowDefinition plans DEFINITION=NAME replacements for each selected install disk.
// An empty name means no change.
func (a *account) prepareWorkflowDefinition(ctx context.Context, m machine, installMask int, name string) (workflowDefinitionPrep, error) {
	if name == "" {
		return workflowDefinitionPrep{}, nil
	}
	if err := a.checkDefinitionName(ctx, name); err != nil {
		return workflowDefinitionPrep{}, err
	}
	content := workflowDefinitionOnly(name)
	var prep workflowDefinitionPrep
	for disk := 1; disk <= 2; disk++ {
		if installMask&(1<<(disk-1)) == 0 {
			continue
		}
		key := instanceDiskDefinitionFile(m.id, disk)
		old, err := a.read(ctx, key)
		if err != nil {
			return workflowDefinitionPrep{}, err
		}
		if going := keysGoingFromDefinitionEnv(old.data); len(going) > 0 {
			prep.messages = append(prep.messages, workflowDefinitionDropMessage(disk, going))
		}
		prep.writes = append(prep.writes, workflowDefinitionWrite{key: key, old: old, data: bytes.Clone(content)})
	}
	return prep, nil
}

// applyWorkflowDefinitionPreview puts the planned contents into the preview account cache only.
func (prep workflowDefinitionPrep) applyWorkflowDefinitionPreview(preview *account) {
	for _, w := range prep.writes {
		preview.objects[w.key] = object{data: bytes.Clone(w.data), found: true}
	}
}

// workflowDefinitionPreviewAccount clones the object cache and overlays planned definition.env files for check and plan.
func (a *account) workflowDefinitionPreviewAccount(ctx context.Context, m machine, installMask int, name string) (preview *account, prep workflowDefinitionPrep, err error) {
	preview = a.cloneObjectCache()
	prep, err = preview.prepareWorkflowDefinition(ctx, m, installMask, name)
	if err != nil {
		return nil, workflowDefinitionPrep{}, err
	}
	prep.applyWorkflowDefinitionPreview(preview)
	return preview, prep, nil
}

// writeWorkflowDefinition writes the planned files with version checks and readback. It changes no boot or install markers.
func (a *account) writeWorkflowDefinition(ctx context.Context, prep workflowDefinitionPrep) error {
	var written []string
	for _, w := range prep.writes {
		if err := a.put(ctx, w.key, w.data, &w.old); err != nil {
			if len(written) > 0 {
				var conflict changedError
				if errors.As(err, &conflict) {
					return fmt.Errorf("%s was written, but somebody else changed %s. Check both disks before retrying", strings.Join(written, ", "), w.key)
				}
				return fmt.Errorf("%s was written before the failure: %w", strings.Join(written, ", "), err)
			}
			return err
		}
		written = append(written, w.key)
	}
	// Verify the first disk after the last write, too. Each put invalidated its cache entry.
	for _, w := range prep.writes {
		got, err := a.read(ctx, w.key)
		if err != nil {
			return fmt.Errorf("%s was written but could not be read back: %w", w.key, err)
		}
		if !got.found || !bytes.Equal(got.data, w.data) {
			return fmt.Errorf("%s was written but read back with different content", w.key)
		}
	}
	return nil
}
