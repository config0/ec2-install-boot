# The memory OS selects a whole disk before installation. Only a disk without
# signatures can be selected by EBS name. The kernel's NVMe order can change.
find_os_disk() {
  local n=$1 suffix boot_part boot others disk signatures name match=""
  local labelled=() blank=() used=()
  case $n in
    1) suffix=b ;;
    2) suffix=c ;;
    *) die "find_os_disk takes 1 or 2" ;;
  esac
  udevadm settle || die "cannot wait for the disks"
  boot_part=$(blkid -L BOOT_CTRL) && [ -n "$boot_part" ] ||
    die "cannot find the disk of the BOOT_CTRL partition"
  boot=$(lsblk -npo PKNAME "$boot_part") && [ -n "$boot" ] ||
    die "cannot find the disk of the BOOT_CTRL partition"
  others=$(lsblk -dnpo NAME,TYPE,MODEL |
    awk -v boot="$boot" '$1 ~ /nvme/ && $2 == "disk" && $1 != boot && !/NVMe Instance Storage/ {print $1}') ||
    die "cannot list the disks"
  [ -n "$others" ] || die "there is no disk $n"

  for disk in $others; do
    # Read from the disk, not from udev. A failed read must never count as blank.
    signatures=$(wipefs -n -i -O TYPE,LABEL "$disk") || die "cannot read the signatures of $disk"
    if [ -z "$signatures" ]; then
      blank+=("$disk")
    elif [[ $signatures =~ ^[^[:space:]]+[[:blank:]]+DISK$n[[:blank:]]*$ ]]; then
      labelled+=("$disk")
    else
      used+=("$disk")
    fi
  done

  if [ "${#labelled[@]}" -gt 1 ]; then
    die "more than one disk has the label DISK$n: ${labelled[*]}"
  fi
  if [ "${#labelled[@]}" = 1 ]; then
    echo "${labelled[0]}"
    return
  fi
  [ "${#blank[@]}" != 0 ] ||
    die "no disk $n to install on: ${used[*]} has data and not the label DISK$n. It is never wiped."

  for disk in "${blank[@]}"; do
    # The EBS mapping starts at byte 3072 in the NVMe controller data.
    nvme id-ctrl --raw-binary "$disk" > "$work/nvme-id" &&
      [ "$(stat -c %s "$work/nvme-id")" = 4096 ] ||
      die "cannot read the EBS name of $disk"
    name=$(dd if="$work/nvme-id" bs=1 skip=3072 count=32 status=none | tr -d ' \0') ||
      die "cannot read the EBS name of $disk"
    case ${name#/dev/} in
      sd"$suffix"|xvd"$suffix")
        [ -z "$match" ] || die "more than one blank disk has the EBS name for disk $n: $match $disk"
        match=$disk ;;
      "")
        # QEMU has no EBS names. Only disk 1 may be the sole blank disk.
        [ "$n" = 1 ] && [ "${#blank[@]}" = 1 ] ||
          die "cannot tell which disk is disk $n: $disk has no EBS device name"
        match=$disk ;;
    esac
  done
  [ -n "$match" ] || die "no blank disk has the EBS name sd$suffix or xvd$suffix for disk $n"
  echo "$match"
}
