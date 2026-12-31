# User stories of the UI

These stories describe expected behavior. The browser suite uses `task ui-test` against fake AWS
(`test/ui/stories.test.js` for the numbered stories, `machine.test.js` for Install and Boot, `standby.test.js` for a new
machine, and `ui.test.js` for the pages). After each step it reads the files in the fake S3
and the calls to the fake EC2. A real boot, a real SSM agent and the run of a script are not in the fake.

1. An assigned machine with preparation complete and disk 2 attached starts. The operator opens the list and sees it Online, with the memory OS as its last boot.
2. The operator uploads a stage 2 script and creates a definition with a pair of commit-tag images (Rocky 10) and that script. The script and the definition are in S3. No machine changes.
3. The operator presses **Install**, chooses disk 1 and the definition, and reads the question. It names the machine, the disk and the images, and says that all data on disk 1 is erased. Cancel changes nothing in S3. After confirmation the Go utility writes the request and asks EC2 to reboot. The page follows the machine and ends with **Verified**. S3 has the record of the install and no request.
4. The operator presses **Boot** and chooses disk 0. The Go utility writes hold and reboots the machine. The memory OS stays, and the page shows it with Hold. The operator boots disk 1. The Go utility removes hold, and the page verifies the installation again.
5. The operator changes the shared definition to Ubuntu 26.04 and first sees the machines that reference it. Cancel leaves the definition unchanged. After saving, the operator installs two other machines, one at a time. Each confirmation writes the request and requests a reboot only for the named machine.
6. The first machine still shows Rocky on disk 1, although its definition says Ubuntu now. The operator installs disk 2 and the machine boots it. Disk 1 and its record are as they were. The operator goes back with **Boot** and disk 1.
7. The operator adds a team, an application below it and a role below that, one at a time. The empty team is in the menu and its creation time is in S3. The operator changes the default definition of the role after seeing the scope. The application cannot be deleted while it has the role. The operator deletes the role, the application and the team.
8. A machine has one OS disk, and that OS runs. The question warns about it. The operator installs the same image again. The record has a new installation ID and the same digest.
9. A definition names an image the registry does not have. The Go utility refuses an install with it, names the image and writes nothing. Check names the bad image too, and the operator fixes the definition. Check is clean after that.
10. The operator tries to forget a running, shutting down or unknown instance. The Go utility refuses even with confirmation. Only when EC2 reports termination can the operator confirm deletion of the instance folder. The use marker remains. The Go utility refuses deletion of a definition or script in use and explains why. The operator deletes unused ones.

## Install and Boot on one machine

The page has two buttons below a short summary. The disks are in Details and can only be read. Each dialog lists the disks that the Go utility allows and the reason for
the others. No disk is selected. With two OS disks the operator can install only on the disk that does not run. From the memory OS
either one is possible. When nobody can tell which OS runs, no install is possible.

After the confirmation both buttons are off until the request is complete, has failed or took too long. The operator can close the
page and open it again. When EC2 refuses the reboot, the dialog shows the error and the page says that the request may still run at the next boot. When the machine or the
images changed since the preview, nothing is written and the operator starts again. The confirmation shows the current and
the new OS as the Go utility reads them then, also when the page behind it is older. On a standby machine, Boot disk 0 warns
that the machine can no longer be assigned.

The page asks the running OS once per boot which installation it is. It shows Verified, Mismatch or Unverified. After a
mismatch it does not name the recorded OS as the running one. The services need their own check.

## Find a machine

The list has the full name and instance ID in two columns, in name order. Each OS disk shows the reported OS, Empty or Unknown.
The operator can see the configured definition by hovering over the disk. A machine is Online only when EC2 runs it and the
Go utility calls its SSM agent Online. A stopped, stale, unregistered or unknown machine is never Online. A machine with a problem
also shows Needs attention. The age below the status is the time since SSM last heard from the machine. Hold, installs and work in progress are in plain words. The S3 map has the files.

## Inspect one machine

The operator opens a machine from the fleet and sees which OS runs, on which disk, and whether the installation was verified. The next boot
is there only when it differs or a request is not complete. Neither a boot attempt nor an SSM ping alone says which OS runs.

The operator opens Details. An arrow marks the disk that runs. Disk 0 is purple, disk 1 blue and disk 2 green, whichever runs. Each disk
shows its installed OS, the short image name with its whole tag, the installation ID and a link to the configured definition.

During an install the operator sees the disk that boots after it, each pending wipe with its age and a short progress line. After a failure the page
says only Needs attention, and warns when a pending install may still erase its disk. Automatic reads keep Details open, the focus and the scroll. After a failed read the page says that it is old and turns both buttons off until the next read works. A preview from before the failed read cannot be confirmed.

## Check the bucket

The operator presses Check, also from a page with a form. The Check page opens at once and says Checking… until the answer is there.
Check again does the same. The operator can go to another page meanwhile, and the late answer does not replace that page.

## Standby acceptance story

The operator confirms enrollment of a trusted new launch tagged for a pool. The launch has already reported, so the
dialog says that EC2 reboots it once. The operator reboots nothing. The machine is ready after its report under the hold.
A launch tagged with a role ID goes the same way, and its page then offers Install. The UI shows the readiness and problems
reported by the Go utility, including any emergency hold. Once ready, the operator
reserves the machine for the team and selects the role. Cancel leaves the pool unchanged.
Confirmation names and submits the same instance ID. The UI shows the permanent claim
and preparation. No OS can boot yet. The operator installs one disk with one confirmation, and the machine
boots it without another request. The next request of the Go utility ends the preparation, and
the instance remains assigned. The UI offers no release or reset.
