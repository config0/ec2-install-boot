//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// apiWorkflowWatch is one poll of workflow watch. Code matches workflow watch --once exits.
type apiWorkflowWatch struct {
	Code   int    `json:"code"`
	Output string `json:"output"`
}

type workflowBody struct {
	Yes        bool           `json:"yes"`
	Disk       jsonDisk       `json:"disk"`
	Boot       jsonBoot       `json:"boot"`
	Definition jsonDefinition `json:"definition"`
}

var workflowVerbs = map[string]func(context.Context, *call) error{
	"setup":  workflowCLI("setup"),
	"deploy": workflowCLI("deploy"),
	"boot":   workflowCLI("boot"),
	"repair": workflowCLI("repair"),
	"resume": workflowCLI("resume"),
}

var workflowTakesYes = map[string]bool{"setup": true, "deploy": true, "boot": true, "resume": true}

var workflowTakesDisk = map[string]bool{"boot": true, "deploy": true}

var workflowTakesBoot = map[string]bool{"deploy": true}

var workflowTakesDefinition = map[string]bool{"setup": true, "deploy": true}

func workflowActionTyped(verb, id string, body workflowBody) string {
	s := fmt.Sprintf("ec2-install-boot workflow %s %s", verb, id)
	if !body.Definition.omitted() {
		s += " --definition " + body.Definition.valueOrEmpty()
	}
	if !body.Disk.omitted() {
		s += " --disk " + body.Disk.valueOrEmpty()
	}
	if !body.Boot.omitted() {
		s += " --boot " + body.Boot.valueOrEmpty()
	}
	if body.Yes && workflowTakesYes[verb] {
		s += " --yes"
	}
	return s + " --no-wait"
}

func validateWorkflowAction(verb string, body workflowBody) error {
	if !body.Boot.omitted() && !workflowTakesBoot[verb] {
		return errors.New("boot is only for deploy")
	}
	if !body.Disk.omitted() && !workflowTakesDisk[verb] {
		return errors.New("disk is only for boot and deploy")
	}
	if !body.Definition.omitted() && !workflowTakesDefinition[verb] {
		return errors.New("definition is only for setup and deploy")
	}
	if body.Yes && !workflowTakesYes[verb] {
		return errors.New("yes is not allowed for this action")
	}
	if verb == "boot" && body.Disk.omitted() {
		return fmt.Errorf("workflow boot needs --disk 0, 1 or 2")
	}
	if !body.Definition.omitted() {
		if err := validDefinition(body.Definition.valueOrEmpty()); err != nil {
			return err
		}
	}
	return nil
}

func applyWorkflowActionSetters(c *call, verb string, body workflowBody) error {
	switch verb {
	case "boot":
		if err := c.setOperatorBootDisk(body.Disk.valueOrEmpty()); err != nil {
			return err
		}
	case "deploy":
		if !body.Disk.omitted() {
			if err := c.setSettingsDisk(body.Disk.valueOrEmpty()); err != nil {
				return err
			}
		}
		if !body.Boot.omitted() {
			if err := c.setInstallBootTarget(body.Boot.valueOrEmpty()); err != nil {
				return err
			}
		}
	}
	return nil
}

func runWorkflowAdvice(ctx context.Context, a *account, id string) (string, error) {
	return commandRun(ctx, a, workflowAdviceCLI, func(c *call) {
		c.args = []string{id}
		c.typed = "ec2-install-boot workflow " + id
	})
}

func runWorkflowVerb(ctx context.Context, a *account, id, verb string, body workflowBody) (string, error) {
	fn, ok := workflowVerbs[verb]
	if !ok {
		return "", fmt.Errorf("unknown action %q", verb)
	}
	if err := validIDs([]string{id}); err != nil {
		return "", err
	}
	if err := validateWorkflowAction(verb, body); err != nil {
		return "", err
	}
	return commandRun(ctx, a, func(ctx context.Context, c *call) error {
		if err := applyWorkflowActionSetters(c, verb, body); err != nil {
			return err
		}
		return fn(ctx, c)
	}, func(c *call) {
		c.args = []string{id}
		c.yes = body.Yes
		if !body.Definition.omitted() {
			c.definition = body.Definition.valueOrEmpty()
		}
		c.workflowNoWait = true
		c.typed = workflowActionTyped(verb, id, body)
	})
}

func runWorkflowWatch(ctx context.Context, a *account, id string) (int, string, error) {
	if err := validIDs([]string{id}); err != nil {
		return 0, "", err
	}
	out, err := commandRun(ctx, a, workflowWatchCLI, func(c *call) {
		c.args = []string{id}
		c.workflowOnce = true
		c.typed = "ec2-install-boot workflow watch " + id + " --once"
	})
	out = strings.TrimRight(out, "\n")
	if err == nil {
		return 0, out, nil
	}
	var we workflowWatchExit
	if !errors.As(err, &we) {
		return 0, out, err
	}
	if we.err != nil {
		if out != "" {
			out += "\n"
		}
		out += we.err.Error()
	}
	return we.code, out, nil
}
