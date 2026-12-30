# User stories of the UI

These stories describe expected behavior. The browser suite uses `task ui-test` against fake AWS
(`test/ui/stories.test.js` for the numbered stories, `machine.test.js` for Install and Boot, `standby.test.js` for a new
machine, and `ui.test.js` for the pages). After each step it reads the files in the fake S3
and the calls to the fake EC2. A real boot, a real SSM agent and the run of a script are not in the fake.

1. An assigned machine with preparation complete and disk 2 attached starts. The operator opens the list and sees it in the memory OS.
2. The operator uploads a stage 2 script and creates a definition with a pair of commit-tag images (Rocky 10) and that script. The script and the definition are in S3. No machine changes.
3. The operator presses **Install**, chooses disk 1 and the definition, and reads the question. It names the machine, the disk and the images, and says that all data on disk 1 is erased. Cancel changes nothing in S3. After confirmation the Go utility writes the request and asks EC2 to reboot. The page follows the machine and ends with **Verified**. S3 has the record of the install and no request.
4. The operator presses **Boot** and chooses disk 0. The Go utility writes hold and reboots the machine. The memory OS stays and reports why. The operator boots disk 1. The Go utility removes hold, and the page verifies the installation again.
5. The operator changes the shared definition to Ubuntu 26.04 and first sees the machines that reference it. Cancel leaves the definition unchanged. After saving, the operator installs two other machines, one at a time. Each confirmation writes the request and requests a reboot only for the named machine.
6. The first machine still shows Rocky on disk 1, although its definition says Ubuntu now. The operator installs disk 2 and the machine boots it. Disk 1 and its record are as they were. The operator goes back with **Boot** and disk 1.
7. The operator adds a team, an application below it and a role below that, one at a time. The empty team is in the menu and its creation time is in S3. The operator changes the default definition of the role after seeing the scope. The application cannot be deleted while it has the role. The operator deletes the role, the application and the team.
8. A machine has one OS disk, and that OS runs. The question warns about it. The operator installs the same image again. The record has a new installation ID and the same digest.
9. A definition names an image the registry does not have. The Go utility refuses an install with it, names the image and writes nothing. Check names the bad image too, and the operator fixes the definition. Check is clean after that.
10. The operator tries to forget a running, shutting down or unknown instance. The Go utility refuses even with confirmation. Only when EC2 reports termination can the operator confirm deletion of the instance folder. The use marker remains. The Go utility refuses deletion of a definition or script in use and explains why. The operator deletes unused ones.

## Install and Boot on one machine

The page has two buttons and shows the disks read only. Each dialog lists the disks that the Go utility allows and the reason for
the others. No disk is selected. With two OS disks the operator can install only on the disk that does not run. From the memory OS
either one is possible. When nobody can tell which OS runs, no install is possible.

After the confirmation both buttons are off until the request is complete, has failed or took too long. The operator can close the
page and open it again. When EC2 refuses the reboot, the page says that the request is still in S3. When the machine or the
images changed since the preview, nothing is written and the operator starts again. The confirmation shows the current and
the new OS as the Go utility reads them then, also when the page behind it is older. On a standby machine, Boot disk 0 warns
that the machine can no longer be assigned.

The page asks the running OS once per boot which installation it is. It shows Verified, Mismatch or Unverified, and says that the
services need their own check.

## Inspect one machine

The operator opens a machine from the fleet. The latest report opens stage 0 for memory OS work or a wait, or stage 1 for a boot attempt. Without a report all stages start closed. The operator can expand stage 2 to compare reported images with current settings. Neither a boot attempt nor an SSM ping confirms stage 2.

During an install the operator sees the pending wipes, request ages, report age and latest log lines. Automatic reads keep the chosen sections, focus and scroll. After a failed read the page says that it is old and turns both buttons off until the next read works. A preview from before the failed read cannot be confirmed.

## Standby acceptance story

The operator confirms enrollment of a trusted new launch tagged for a pool. The UI shows the readiness and problems
reported by the Go utility, including any emergency hold. Once ready, the operator
reserves the machine for the team and selects the role. Cancel leaves the pool unchanged.
Confirmation names and submits the same instance ID. The UI shows the permanent claim
and preparation. No OS can boot yet. The operator installs one disk with one confirmation, and the machine
boots it without another request. The next request of the Go utility ends the preparation, and
the instance remains assigned. The UI offers no release or reset.
