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
	Confirmation jsonConfirmation `json:"confirmation"`
	Yes          bool             `json:"yes"`
	Disk         jsonDisk         `json:"disk"`
	Boot         jsonBoot         `json:"boot"`
	Definition   jsonDefinition   `json:"definition"`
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
	if body.Definition != "" {
		s += " --definition " + string(body.Definition)
	}
	if body.Disk != "" {
		s += " --disk " + string(body.Disk)
	}
	if body.Boot != "" {
		s += " --boot " + string(body.Boot)
	}
	if body.Yes && workflowTakesYes[verb] {
		s += " --yes"
	}
	return s + " --no-wait"
}

func validateWorkflowAction(verb string, body workflowBody) error {
	if body.Boot != "" && !workflowTakesBoot[verb] {
		return errors.New("boot is only for deploy")
	}
	if body.Disk != "" && !workflowTakesDisk[verb] {
		return errors.New("disk is only for boot and deploy")
	}
	if body.Definition != "" && !workflowTakesDefinition[verb] {
		return errors.New("definition is only for setup and deploy")
	}
	if body.Confirmation != "" && !body.Yes {
		return errors.New("confirmation requires yes")
	}
	if body.Yes && !workflowTakesYes[verb] {
		return errors.New("yes is not allowed for this action")
	}
	if verb == "boot" && body.Disk == "" {
		return fmt.Errorf("workflow boot needs --disk 0, 1 or 2")
	}
	if body.Definition != "" {
		if err := validDefinition(string(body.Definition)); err != nil {
			return err
		}
	}
	return nil
}

func applyWorkflowActionSetters(c *call, verb string, body workflowBody) error {
	switch verb {
	case "boot":
		if err := c.setOperatorBootDisk(string(body.Disk)); err != nil {
			return err
		}
	case "deploy":
		if body.Disk != "" {
			if err := c.setSettingsDisk(string(body.Disk)); err != nil {
				return err
			}
		}
		if body.Boot != "" {
			if err := c.setInstallBootTarget(string(body.Boot)); err != nil {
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
		c.confirmation = string(body.Confirmation)
		if body.Definition != "" {
			c.definition = string(body.Definition)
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
