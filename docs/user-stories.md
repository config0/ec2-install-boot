# User stories of the UI

Each line: what the operator does, and what must happen. `task ui-test` runs them in a browser against a fake AWS
(`test/ui/stories.test.js`, and `test/ui/ui.test.js` for the pages). After each step it reads the files in the fake S3
and the calls to the fake EC2. A real boot, disk 1, SSM and the run of a script are not in the fake.

1. A new machine with disk 2 attached starts. The operator opens the list and sees it in the memory OS.
2. The operator uploads a stage 2 script, creates a definition with a pair of commit-tag images (Rocky 10) and that script, and gives it to disk 1 on each story machine. The script and the definition are in S3, and each machine shows the values.
3. The operator installs disk 1 and boots it. The question names the machine and says disk 1 is wiped. Cancel changes nothing in S3. After yes, the install markers are set, the machine is rebooted, and the page follows it to OS 1.
4. The operator holds a machine with a reboot. It stays in the memory OS and the status says why. After clear hold it boots OS 1 again.
5. The operator selects two machines and installs Ubuntu 26.04 on disk 1 through a changed definition. Both names are in the question, both get install markers and a reboot, and both come up with the Ubuntu images.
6. On a machine with disk 2 attached and OS 1 running, the operator queues install on disk 2 with no next boot and no reboot. The API asks for confirmation because no next boot disk is set while an OS runs. After yes, S3 gets a fresh `boot/disk0` and `disk2/install`, the page shows **Queued**, and the disk 1 image in status is unchanged. The operator boots disk 1 with a reboot. That clears the queued install, touches only the boot markers, and leaves disk 1 as it was.
7. The operator reboots one machine from the UI. It asks first, and only that machine is rebooted.
8. The operator overrides disk 1 images on a machine, then installs disk 1 with boot disk 1 after install. The API asks for confirmation because OS 1 runs. One reboot. The installed image matches the override, not the shared definition.
9. A definition names an image the registry does not have. Saving a script name that is not in the bucket on a machine is refused before any write. Check names the bad image, and the operator fixes the definition. Check is clean after that.
10. Forget on a running machine is refused with 409 and does not take `yes` (extra `yes` is 400). A terminated machine and one EC2 does not know show as gone. Forget asks for confirmation in the UI, then deletes the folder. Delete of a definition or a script that is in use is refused with the reason. Unused ones are deleted.

## Workflows (extra UI test, not the numbered stories)

On the demo machine that has two OS disks, `test/ui/workflows.test.js` clicks **workflow setup**, **deploy**, rollback with **Boot now** on disk 1 (the installed OS on disk 1 again without reinstalling disk 2), **repair**, and **resume**, with 409 confirmation when a wipe may erase the running OS. That matches section 11 of the two-disk design. `task ui-test` runs it together with `test/ui/stories.test.js` and the rest of `test/ui/ui.test.js`.