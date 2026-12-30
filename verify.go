//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// The answers of instance verify. They say which install runs, not whether its services are healthy.
const (
	verified   = "verified"   // the running OS has the identity of the last completed install on its disk
	mismatched = "mismatch"   // the running OS has another identity
	unverified = "unverified" // nobody can tell now
)

// verifyCommand is the only command that this program ever runs on a machine. It reads one file.
const verifyCommand = "cat " + installedRecordPath

// verifyWait is how long instance verify waits for the SSM agent to answer.
const verifyWait = 30 * time.Second

type verification struct {
	result, reason string
	disk           int
	want, got      installation
}

// installationFields says what each disk got from its last completed install, and what a waiting install puts there.
func (a *account) installationFields(ctx context.Context, m machine) (r record, problems []string, err error) {
	for disk := 1; disk <= 2; disk++ {
		for _, f := range []struct{ name, file string }{{"INSTALLED", installedFile(disk)}, {"REQUESTED", installFile(disk)}} {
			var i installation
			if filePresent(m.files, f.file) {
				i, err = a.installationIn(ctx, instanceFile(m.id, f.file))
				if errors.As(err, new(mistake)) {
					problems = append(problems, err.Error())
				} else if err != nil {
					return nil, nil, err
				}
			}
			prefix := fmt.Sprintf("DISK%d_%s_", disk, f.name)
			r = append(r, field{prefix + "ID", i.ID}, field{prefix + "STAGE1", i.stage1()}, field{prefix + "STAGE2", i.stage2()})
		}
	}
	return r, problems, nil
}

func instanceVerify(ctx context.Context, c *call) error {
	v, err := c.verifyInstallation(ctx, c.args[0])
	if err != nil {
		return err
	}
	disk := ""
	if v.disk != 0 {
		disk = fmt.Sprintf("disk%d", v.disk)
	}
	if err := c.print(record{{"INSTANCE_ID", c.args[0]}, {"VERIFICATION", v.result}, {"REASON", v.reason}, {"DISK", disk},
		{"INSTALLED_ID", v.want.ID}, {"RUNNING_ID", v.got.ID},
		{"INSTALLED_STAGE2", v.want.stage2()}, {"RUNNING_STAGE2", v.got.stage2()}}); err != nil {
		return err
	}
	if v.result != verified {
		return fmt.Errorf("%s: %s: %s", c.args[0], v.result, v.reason)
	}
	return nil
}

// verifyInstallation compares diskN/installed.json with the file in the OS that runs. It asks the machine only when
// S3 and SSM agree that the last request has reached an installed OS, so that the answer comes from that OS.
func (c *call) verifyInstallation(ctx context.Context, id string) (verification, error) {
	cannot := func(why string) (verification, error) { return verification{result: unverified, reason: why}, nil }
	m, pings, err := c.machineAndPing(ctx, id)
	if err != nil {
		if m.id != "" {
			return cannot("ssm:DescribeInstanceInformation: " + err.Error())
		}
		return verification{}, err
	}
	if why := assignmentProblem(m); why != "" {
		return cannot(why)
	}
	request, ok := inferWorkflowWatch(m.files)
	if !ok {
		return cannot("S3 has no valid boot request")
	}
	if request.GoalDisk == 0 {
		return cannot("the last request is for the memory OS, not for an installed OS")
	}
	if evaluateWorkflowWatch(id, m, pings[id].last, request, nil, time.Now()).Verdict != workflowWatchDone {
		return cannot(fmt.Sprintf("disk %d has not started and answered SSM since the last request", request.GoalDisk))
	}
	v := verification{result: unverified, disk: request.GoalDisk}
	key := instanceFile(id, installedFile(v.disk))
	if !filePresent(m.files, installedFile(v.disk)) {
		v.reason = key + " does not exist. The disk was installed without an identity"
		return v, nil
	}
	if v.want, err = c.installationIn(ctx, key); err != nil {
		v.reason = err.Error()
		return v, nil
	}
	out, why, err := c.runVerifyCommand(ctx, id)
	if err != nil {
		v.reason = err.Error()
		return v, nil
	}
	if why == "" {
		if v.got, err = parseInstallation(installedRecordPath, []byte(out)); err != nil {
			why = err.Error()
		}
	}
	switch {
	case why != "":
		v.reason = why
	case v.got == v.want:
		v.result, v.reason = verified, "the running OS is the installation in "+key
	default:
		v.result, v.reason = mismatched, "the running OS is not the installation in "+key
	}
	return v, nil
}

// runVerifyCommand returns the output of verifyCommand, or why there is none.
func (a *account) runVerifyCommand(ctx context.Context, id string) (out, why string, err error) {
	sent, err := a.ssm.SendCommand(ctx, &ssm.SendCommandInput{
		DocumentName: aws.String("AWS-RunShellScript"),
		InstanceIds:  []string{id},
		Parameters:   map[string][]string{"commands": {verifyCommand}},
		Comment:      aws.String("ec2-install-boot instance verify"),
	})
	var invalid *ssmtypes.InvalidInstanceId
	if errors.As(err, &invalid) {
		return "", "SSM cannot reach the machine now", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("ssm:SendCommand: %w", err)
	}
	for waited := time.Duration(0); waited < verifyWait; waited += time.Second {
		if err := workflowPollWait(ctx, time.Second); err != nil {
			return "", "", err
		}
		got, err := a.ssm.GetCommandInvocation(ctx, &ssm.GetCommandInvocationInput{CommandId: sent.Command.CommandId, InstanceId: &id})
		var early *ssmtypes.InvocationDoesNotExist
		if errors.As(err, &early) {
			continue
		}
		if err != nil {
			return "", "", fmt.Errorf("ssm:GetCommandInvocation: %w", err)
		}
		switch got.Status {
		case ssmtypes.CommandInvocationStatusPending, ssmtypes.CommandInvocationStatusInProgress, ssmtypes.CommandInvocationStatusDelayed:
			continue
		case ssmtypes.CommandInvocationStatusSuccess:
			return aws.ToString(got.StandardOutputContent), "", nil
		}
		return "", strings.TrimSpace(fmt.Sprintf("the running OS did not give %s: %s %s", installedRecordPath, got.Status, aws.ToString(got.StandardErrorContent))), nil
	}
	return "", "the machine has not answered yet. Run the command again", nil
}
