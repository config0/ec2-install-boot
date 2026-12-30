# User stories of the UI

These stories describe expected behavior. The browser suite uses `task ui-test` against fake AWS
(`test/ui/stories.test.js`, and `test/ui/ui.test.js` for the pages). After each step it reads the files in the fake S3
and the calls to the fake EC2. A real boot, disk 1, SSM and the run of a script are not in the fake.

1. An assigned machine with preparation complete and disk 2 attached starts. The operator opens the list and sees it in the memory OS.
2. The operator uploads a stage 2 script, creates a definition with a pair of commit-tag images (Rocky 10) and that script, and confirms the assignment to disk 1 on each story machine separately. The script and the definition are in S3, and each machine shows the values.
3. The operator installs disk 1 and boots it. The question names the machine and says disk 1 is wiped. Cancel changes nothing in S3. After confirmation the Go utility sets the install markers and asks EC2 to reboot. The page follows the reports until stage 1 tries to start OS 1.
4. The operator sets hold with a reboot. The memory OS stays and reports why. After the operator clears hold and reboots, stage 1 reports another attempt to start OS 1.
5. The operator reviews a shared definition change to Ubuntu 26.04 and sees the machines that reference it. Cancel leaves the definition unchanged. After saving, the operator opens each machine separately and confirms installation on disk 1. Each confirmation writes install markers and requests a reboot only for the named machine.
6. Stage 1 reported a boot attempt on disk 1. The operator queues an install on disk 2 without a next boot or reboot. The Go utility asks for confirmation because the request would leave the memory OS waiting. After confirmation S3 gets a fresh `boot/disk0` and `disk2/install`. The page shows **Queued** and the report still names the same disk 1 image. The operator chooses **Boot** with disk 1 and a reboot. The Go utility clears the queued install and leaves disk 1 as it was.
7. The operator reboots one machine from the UI. It asks first, and only that machine is rebooted.
8. The operator reviews the new disk 1 images on one machine. Cancel leaves the disk file unchanged. The operator confirms the overrides, then installs disk 1 with boot disk 1 after install. The Go utility asks for confirmation because the wipe targets the disk stage 1 last tried. EC2 receives one reboot request. The reported image matches the override.
9. A definition names an image the registry does not have. Saving a script name that is not in the bucket on a machine is refused before any write. Check names the bad image, and the operator fixes the definition. Check is clean after that.
10. The operator tries to forget a running, shutting down or unknown instance. The Go utility refuses even with confirmation. Only when EC2 reports termination can the operator confirm deletion of the instance folder. The use marker remains. The Go utility refuses deletion of a definition or script in use and explains why. The operator deletes unused ones.

## Inspect one machine

The operator opens a machine from the fleet. The latest report opens stage 0 for memory OS work or a wait, or stage 1 for a boot attempt. Without a report all stages start closed. The operator can expand stage 2 to compare reported images with current settings. Neither a boot attempt nor an SSM ping confirms stage 2.

During an install the operator sees the pending wipes, request ages, report age and latest log lines. Automatic reads keep the chosen sections, workflow options, drafts, focus and scroll. A failed poll stops automatic reads and disables changes until the operator reads the machine again.

## Standby acceptance story

The operator creates an application role from a shared definition and confirms enrollment
of a trusted new launch tagged for a pool. The UI shows the readiness and problems
reported by the Go utility, including any emergency hold. Once ready, the operator
reserves the machine for the team and selects the role. Cancel leaves the pool unchanged.
Confirmation names and submits the same instance ID. The UI shows the permanent claim
and preparation. The operator installs one disk without a next boot, waits for the
memory OS to report the image and selects the disk explicitly. Preparation ends and
the instance remains assigned. The UI offers no release or reset.

## Workflows (extra UI test, not the numbered stories)

On the demo machine with two OS disks the operator opens **Workflows**, runs **Setup** and **Deploy**, then rolls back with **Boot now** on disk 1. The operator uses **Repair** and **Resume** under **Inspect and recover**. The Go utility asks for confirmation when a wipe may erase the running OS. The watch result stays visible with the workflow form closed.
