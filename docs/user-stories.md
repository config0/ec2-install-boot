# User stories of the UI

These stories describe expected behavior. The browser suite uses `task ui-test` against fake AWS
(`test/ui/stories.test.js`, and `test/ui/ui.test.js` for the pages). After each step it reads the files in the fake S3
and the calls to the fake EC2. A real boot, disk 1, SSM and the run of a script are not in the fake.

1. An assigned machine with preparation complete and disk 2 attached starts. The operator opens the list and sees it in the memory OS.
2. The operator uploads a stage 2 script, creates a definition with a pair of commit-tag images (Rocky 10) and that script, and gives it to disk 1 on each story machine. The script and the definition are in S3, and each machine shows the values.
3. The operator installs disk 1 and boots it. The question names the machine and says disk 1 is wiped. Cancel changes nothing in S3. After yes, the install markers are set, the machine is rebooted, and the page follows it to OS 1.
4. The operator holds a machine with a reboot. It stays in the memory OS and the status says why. After clear hold it boots OS 1 again.
5. The operator selects two machines and installs Ubuntu 26.04 on disk 1 through a changed definition. Both names are in the question, both get install markers and a reboot, and both come up with the Ubuntu images.
6. On a machine with disk 2 attached and OS 1 running, the operator queues install on disk 2 with no next boot and no reboot. The API asks for confirmation because no next boot disk is set while an OS runs. After yes, S3 gets a fresh `boot/disk0` and `disk2/install`, the page shows **Queued**, and the disk 1 image in status is unchanged. The operator boots disk 1 with a reboot. That clears the queued install, touches only the boot markers, and leaves disk 1 as it was.
7. The operator reboots one machine from the UI. It asks first, and only that machine is rebooted.
8. The operator overrides disk 1 images on a machine, then installs disk 1 with boot disk 1 after install. The API asks for confirmation because OS 1 runs. One reboot. The installed image matches the override, not the shared definition.
9. A definition names an image the registry does not have. Saving a script name that is not in the bucket on a machine is refused before any write. Check names the bad image, and the operator fixes the definition. Check is clean after that.
10. The operator tries to forget a running, shutting down or unknown instance. The Go utility refuses even with confirmation. Only when EC2 reports termination can the operator confirm deletion of the instance folder. The use marker remains. The Go utility refuses deletion of a definition or script in use and explains why. The operator deletes unused ones.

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

On the demo machine that has two OS disks, `test/ui/workflows.test.js` clicks **workflow setup**, **deploy**, rollback with **Boot now** on disk 1 (the installed OS on disk 1 again without reinstalling disk 2), **repair**, and **resume**, with 409 confirmation when a wipe may erase the running OS. That matches section 11 of the two-disk design. `task ui-test` runs it together with `test/ui/stories.test.js` and the rest of `test/ui/ui.test.js`.
