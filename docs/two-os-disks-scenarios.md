# Two OS disks: every way from a start to an end

The start is where the machine runs now: the memory OS (disk 0), OS 1 or OS 2, with nothing pending in S3.
The states are those of [the design](two-os-disks-design.md). `i-1` is the instance. "Removes" and "writes" are files in `instances/i-1/`.

## Who does what

```text
YOU                             run one command of the Go utility
GO UTILITY, on your computer    changes S3, reads it again, checks it against the 13 states, reboots the machine through EC2.
                                Then its work is over
GRUB                            starts what it points at. Never reads S3
STAGE 1 OF DISK 1 OR 2          reads S3. Starts its own OS, or points GRUB elsewhere and reboots. Changes no request file in S3
MEMORY OS                       reads S3. Installs. Removes install and nextboot, changes boot/, points GRUB, reboots, writes status
```

- The Go utility writes `install` last. If it stops halfway, it does not reboot the machine.
- Each command writes one complete state. It removes an `install` or `nextboot` that an earlier command left.
- `aws ec2 reboot-instances` does the same as `--reboot`. The utility is safer: it does not reboot when S3 matches no state.

## Most common

A workflow changes S3, reboots the machine once, follows it until it is done, and says what to run next. [How it follows](two-os-disks-design.md#11-workflows).

### Fresh machine: install both disks, boot disk 1

```text
YOU             ec2-install-boot workflow setup i-1 --definition web-v42
GO UTILITY      writes disk1/definition.env, disk2/definition.env, disk1/nextboot, disk1/install, disk2/install. boot/ stays disk0. Reboots
MEMORY OS       installs OS 1, removes disk1/install. Installs OS 2, removes disk2/install. No reboot between them
MEMORY OS       writes boot/disk1, removes disk1/nextboot, points GRUB at disk1, reboots
STAGE 1         of disk 1 starts OS 1
GO UTILITY      sees OS 1 online, says done
```

### Boot another disk, no install

```text
YOU             ec2-install-boot workflow boot i-1 --disk 0, 1 or 2
GO UTILITY      writes boot/diskN, reboots
THE ONE THAT RUNS   the memory OS, or stage 1 of the disk that GRUB points at: points GRUB at diskN, reboots
STAGE 1         of disk N starts OS N. With --disk 0 the memory OS stays
GO UTILITY      sees it online, says done
```

### Install a disk, then boot it

```text
YOU             ec2-install-boot workflow deploy i-1 --disk 2 --definition web-v42
GO UTILITY      writes disk2/definition.env, boot/disk0, disk2/nextboot, disk2/install. Reboots
STAGE 1         of the disk that ran: points GRUB at disk0, reboots. Not needed when the memory OS ran
MEMORY OS       installs OS 2, removes disk2/install
MEMORY OS       writes boot/disk2, removes disk2/nextboot, points GRUB at disk2, reboots
STAGE 1         of disk 2 starts OS 2
GO UTILITY      sees OS 2 online, says done
```

The same with `--disk 1`. To roll back: `workflow boot` to the other disk while it still has the old version, else `workflow deploy` with the old definition.

## Less common: OS 1 or OS 2 is broken

```text
YOU             ec2-install-boot workflow repair i-1
GO UTILITY      writes hold, reboots through EC2. SSM is not needed
STAGE 1         of the disk that ran: sees hold, points GRUB at disk0, reboots
MEMORY OS       sees hold, stays. SSM is online
GO UTILITY      says what can come next. Each of these removes hold:
                  boot the other disk          ec2-install-boot workflow boot i-1 --disk 2
                  install the broken disk      ec2-install-boot workflow deploy i-1 --disk 1 --definition web-v42
                  go on with what S3 says      ec2-install-boot workflow resume i-1
```

# All permutations

## Start: disk 0 (the memory OS runs)

### 1. From disk 0: only reboot, stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 0 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 0
GO UTILITY, on your computer
  2. S3: nothing to change
  3. reads S3 again: it is state 2. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and stays
END: boot/disk0, no install, no nextboot
```

### 2. From disk 0: boot disk 1

Needs: disk 1 must already have an OS.

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 1 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 1
GO UTILITY, on your computer
  2. S3: removes boot/disk0, writes boot/disk1
  3. reads S3 again: it is state 3. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3, points GRUB at disk1, reboots
  6. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 3. From disk 0: boot disk 2

Needs: disk 2 must already have an OS.

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 2 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 2
GO UTILITY, on your computer
  2. S3: removes boot/disk0, writes boot/disk2
  3. reads S3 again: it is state 4. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3, points GRUB at disk2, reboots
  6. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 4. From disk 0: install disk 1, then stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --reboot
GO UTILITY, on your computer
  2. S3: writes disk1/install
  3. reads S3 again: it is state 5. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 1, then removes disk1/install
  7. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 5. From disk 0: install disk 1, then boot disk 1

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --boot 1 --reboot
     common, the same as: ec2-install-boot workflow deploy i-1 --disk 1
GO UTILITY, on your computer
  2. S3: writes disk1/nextboot, writes disk1/install
  3. reads S3 again: it is state 6. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 1, then removes disk1/install
  7. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  8. the memory OS points GRUB at disk1, reboots
  9. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 6. From disk 0: install disk 1, then boot disk 2

Needs: disk 2 must already have an OS.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --boot 2 --reboot
GO UTILITY, on your computer
  2. S3: writes disk2/nextboot, writes disk1/install
  3. reads S3 again: it is state 7. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 1, then removes disk1/install
  7. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  8. the memory OS points GRUB at disk2, reboots
  9. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 7. From disk 0: install disk 2, then stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --reboot
GO UTILITY, on your computer
  2. S3: writes disk2/install
  3. reads S3 again: it is state 8. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 2, then removes disk2/install
  7. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 8. From disk 0: install disk 2, then boot disk 1

Needs: disk 1 must already have an OS.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --boot 1 --reboot
GO UTILITY, on your computer
  2. S3: writes disk1/nextboot, writes disk2/install
  3. reads S3 again: it is state 9. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 2, then removes disk2/install
  7. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  8. the memory OS points GRUB at disk1, reboots
  9. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 9. From disk 0: install disk 2, then boot disk 2

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --boot 2 --reboot
     common, the same as: ec2-install-boot workflow deploy i-1 --disk 2
GO UTILITY, on your computer
  2. S3: writes disk2/nextboot, writes disk2/install
  3. reads S3 again: it is state 10. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 2, then removes disk2/install
  7. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  8. the memory OS points GRUB at disk2, reboots
  9. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 10. From disk 0: install both disks, then stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --reboot
GO UTILITY, on your computer
  2. S3: writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 11. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 1, then removes disk1/install
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 11. From disk 0: install both disks, then boot disk 1

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --boot 1 --reboot
     common, the same as: ec2-install-boot workflow setup i-1
GO UTILITY, on your computer
  2. S3: writes disk1/nextboot, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 12. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 1, then removes disk1/install
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  9. the memory OS points GRUB at disk1, reboots
  10. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 12. From disk 0: install both disks, then boot disk 2

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --boot 2 --reboot
GO UTILITY, on your computer
  2. S3: writes disk2/nextboot, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 13. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  6. the memory OS installs OS 1, then removes disk1/install
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  9. the memory OS points GRUB at disk2, reboots
  10. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

## Start: disk 1 (OS 1 runs)

### 13. From disk 1: stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 0 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 0
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0
  3. reads S3 again: it is state 2. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and stays
END: boot/disk0, no install, no nextboot
```

### 14. From disk 1: only reboot, boot disk 1

Needs: disk 1 must already have an OS.

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 1 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 1
GO UTILITY, on your computer
  2. S3: nothing to change
  3. reads S3 again: it is state 3. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 15. From disk 1: boot disk 2

Needs: disk 2 must already have an OS.

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 2 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 2
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk2
  3. reads S3 again: it is state 4. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk2, reboots
  6. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 16. From disk 1: install disk 1, then stay in the memory OS (disk 0)

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk1/install
  3. reads S3 again: it is state 5. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 17. From disk 1: install disk 1, then boot disk 1

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --boot 1 --reboot
     common, the same as: ec2-install-boot workflow deploy i-1 --disk 1
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk1/nextboot, writes disk1/install
  3. reads S3 again: it is state 6. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  9. the memory OS points GRUB at disk1, reboots
  10. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 18. From disk 1: install disk 1, then boot disk 2

Needs: disk 2 must already have an OS; this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --boot 2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk2/nextboot, writes disk1/install
  3. reads S3 again: it is state 7. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  9. the memory OS points GRUB at disk2, reboots
  10. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 19. From disk 1: install disk 2, then stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk2/install
  3. reads S3 again: it is state 8. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 20. From disk 1: install disk 2, then boot disk 1

Needs: disk 1 must already have an OS.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --boot 1 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk1/nextboot, writes disk2/install
  3. reads S3 again: it is state 9. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  9. the memory OS points GRUB at disk1, reboots
  10. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 21. From disk 1: install disk 2, then boot disk 2

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --boot 2 --reboot
     common, the same as: ec2-install-boot workflow deploy i-1 --disk 2
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk2/nextboot, writes disk2/install
  3. reads S3 again: it is state 10. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  9. the memory OS points GRUB at disk2, reboots
  10. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 22. From disk 1: install both disks, then stay in the memory OS (disk 0)

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 11. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS installs OS 2, then removes disk2/install
  9. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 23. From disk 1: install both disks, then boot disk 1

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --boot 1 --reboot
     common, the same as: ec2-install-boot workflow setup i-1
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk1/nextboot, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 12. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS installs OS 2, then removes disk2/install
  9. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  10. the memory OS points GRUB at disk1, reboots
  11. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 24. From disk 1: install both disks, then boot disk 2

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --boot 2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk1, writes boot/disk0, writes disk2/nextboot, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 13. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 1 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS installs OS 2, then removes disk2/install
  9. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  10. the memory OS points GRUB at disk2, reboots
  11. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

## Start: disk 2 (OS 2 runs)

### 25. From disk 2: stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 0 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 0
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0
  3. reads S3 again: it is state 2. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and stays
END: boot/disk0, no install, no nextboot
```

### 26. From disk 2: boot disk 1

Needs: disk 1 must already have an OS.

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 1 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 1
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk1
  3. reads S3 again: it is state 3. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk1, reboots
  6. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 27. From disk 2: only reboot, boot disk 2

Needs: disk 2 must already have an OS.

```text
YOU
  1. ec2-install-boot instance boot i-1 --disk 2 --reboot
     common, the same as: ec2-install-boot workflow boot i-1 --disk 2
GO UTILITY, on your computer
  2. S3: nothing to change
  3. reads S3 again: it is state 4. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 28. From disk 2: install disk 1, then stay in the memory OS (disk 0)

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk1/install
  3. reads S3 again: it is state 5. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 29. From disk 2: install disk 1, then boot disk 1

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --boot 1 --reboot
     common, the same as: ec2-install-boot workflow deploy i-1 --disk 1
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk1/nextboot, writes disk1/install
  3. reads S3 again: it is state 6. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  9. the memory OS points GRUB at disk1, reboots
  10. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 30. From disk 2: install disk 1, then boot disk 2

Needs: disk 2 must already have an OS.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1 --boot 2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk2/nextboot, writes disk1/install
  3. reads S3 again: it is state 7. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  9. the memory OS points GRUB at disk2, reboots
  10. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 31. From disk 2: install disk 2, then stay in the memory OS (disk 0)

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk2/install
  3. reads S3 again: it is state 8. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 32. From disk 2: install disk 2, then boot disk 1

Needs: disk 1 must already have an OS; this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --boot 1 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk1/nextboot, writes disk2/install
  3. reads S3 again: it is state 9. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  9. the memory OS points GRUB at disk1, reboots
  10. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 33. From disk 2: install disk 2, then boot disk 2

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 2 --boot 2 --reboot
     common, the same as: ec2-install-boot workflow deploy i-1 --disk 2
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk2/nextboot, writes disk2/install
  3. reads S3 again: it is state 10. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 2, then removes disk2/install
  8. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  9. the memory OS points GRUB at disk2, reboots
  10. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

### 34. From disk 2: install both disks, then stay in the memory OS (disk 0)

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 11. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS installs OS 2, then removes disk2/install
  9. the memory OS stays
END: boot/disk0, no install, no nextboot
```

### 35. From disk 2: install both disks, then boot disk 1

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --boot 1 --reboot
     common, the same as: ec2-install-boot workflow setup i-1
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk1/nextboot, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 12. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS installs OS 2, then removes disk2/install
  9. the memory OS removes boot/disk0, writes boot/disk1, removes disk1/nextboot
  10. the memory OS points GRUB at disk1, reboots
  11. stage 1 of disk 1 reads S3 and starts OS 1
END: boot/disk1, no install, no nextboot
```

### 36. From disk 2: install both disks, then boot disk 2

Note: this wipes the OS that is running, so the utility asks for --yes.

```text
YOU
  1. ec2-install-boot instance install i-1 --disk 1,2 --boot 2 --reboot
GO UTILITY, on your computer
  2. S3: removes boot/disk2, writes boot/disk0, writes disk2/nextboot, writes disk1/install, writes disk2/install
  3. reads S3 again: it is state 13. If it matches no state: error, no reboot
  4. reboots the machine through EC2
MACHINE
  5. stage 1 of disk 2 reads S3, points GRUB at disk0, reboots
  6. the memory OS reads S3 and checks the definition, the image and the disks. Nothing is wiped yet
  7. the memory OS installs OS 1, then removes disk1/install
  8. the memory OS installs OS 2, then removes disk2/install
  9. the memory OS removes boot/disk0, writes boot/disk2, removes disk2/nextboot
  10. the memory OS points GRUB at disk2, reboots
  11. stage 1 of disk 2 reads S3 and starts OS 2
END: boot/disk2, no install, no nextboot
```

## The other cases

### A new machine, nothing on disk 1 or disk 2

```text
It starts on disk 0 with no files, which is state 2: the memory OS stays.
Use a scenario from "Start: disk 0" that boots a disk it installs. The others fail before anything is wiped, because the disk to boot has no OS.
```

### Hold, from any disk

```text
YOU             ec2-install-boot instance hold i-1 --reboot
GO UTILITY      writes hold, reboots the machine through EC2, even when S3 has an error
STAGE 1         if the machine ran OS 1 or OS 2: sees hold, points GRUB at disk0, reboots
MEMORY OS       sees hold, stays, touches no disk
END             hold, and every other file as it was
```

### Leave hold

```text
YOU             ec2-install-boot instance clear-hold i-1 --reboot
GO UTILITY      checks what the other files say without hold. No state: error, hold stays
                removes hold, reboots the machine through EC2
MEMORY OS       does what the other files say: stay, boot a disk, or install
```

### Cancel an install before the reboot

```text
YOU             ec2-install-boot instance boot i-1 --disk 1        (the disk that runs)
GO UTILITY      removes install and nextboot, then sets boot/disk1
END             as if the install was never asked for
```

### An install failed

```text
MEMORY OS       leaves install and nextboot, writes the reason to status, stays
YOU             read it: ec2-install-boot instance show i-1. Fix the cause
YOU             ec2-install-boot instance reboot i-1
MEMORY OS       tries again, only the disks that still have install
                Or give up: ec2-install-boot instance boot i-1 --disk 0, 1 or 2 --reboot
```

### The OS does not start, or runs and is broken (no SSM)

```text
STAGE 1         if it cannot start the OS: leaves a note on disk 0, points GRUB at disk0, reboots
MEMORY OS       reads the note, writes status, stays
                if the OS starts and then hangs, nobody on the machine sees it
YOU             go back to the other disk, or hold. The reboot goes through EC2, so it needs no SSM
```

### S3 cannot be read

```text
STAGE 1         tries for 5 minutes, points GRUB at disk0, reboots
MEMORY OS       keeps trying. When S3 answers it goes on
```
