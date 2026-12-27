# Disk 0 helpers shared by the memory OS and stage 1. The caller mounts disk 0 at $disk0
# and defines die(). Paths are $disk0/disk1/ and $disk0/disk2/ for stage 1 payloads,
# and $disk0/grub-disk1 and $disk0/grub-disk2 for which stage 1 GRUB starts.

# boot_status <word> <boot> [flag]: write instances/<id>/status with image names read from disk 0.
# When flag is set, touch that file only after S3 accepts the write.
boot_status() {
  local word=$1 boot=$2 flag=${3:-} d1= d2=
  if [ -s "$disk0/disk1/image" ]; then
    d1=$(< "$disk0/disk1/image") || say "cannot read the image name for disk 1"
  fi
  if [ -s "$disk0/disk2/image" ]; then
    d2=$(< "$disk0/disk2/image") || say "cannot read the image name for disk 2"
  fi
  if ec2-install-boot self status "$word" "$boot" "$d1" "$d2"; then
    if [ -n "$flag" ]; then
      : >"$flag" || say "cannot write $flag, going on"
    fi
  else
    say "cannot write the status to S3, going on"
  fi
}

# Only the memory OS writes image, after the install has succeeded.
complete_os() {
  local file
  [[ $1 = disk1 || $1 = disk2 ]] || return 1
  for file in "$disk0/$1"/{image,stage1-vmlinuz,stage1-initrd.img}; do
    [ -f "$file" ] && [ -s "$file" ] || return 1
    [ -r "$file" ] || die "cannot read $file"
  done
}

# Check before changing either marker. The caller unmounts disk 0 before reboot.
point_grub() {
  local target=$1 other
  case $target in
    disk0)
      rm -f "$disk0/grub-disk1" "$disk0/grub-disk2" || die "cannot update GRUB boot markers on disk 0"
      return ;;
    disk1) other=disk2 ;;
    disk2) other=disk1 ;;
    *) return 1 ;;
  esac
  complete_os "$target" || return 1
  : > "$disk0/grub-$target" && rm -f "$disk0/grub-$other" ||
    die "cannot update GRUB boot markers on disk 0"
}

# The Go utility checks the option string before handing it to the memory OS.
write_kernel_options() {
  local file=$disk0/$1/options.cfg
  [[ $1 = disk1 || $1 = disk2 ]] || die "unknown OS disk $1"
  printf 'set kernel_options="%s"\n' "$2" > "$file.new" &&
    mv -fT "$file.new" "$file" || die "cannot write $file"
}

# Read the option string for kexec as data. Only GRUB runs options.cfg.
read_kernel_options() {
  local file=$disk0/$1/options.cfg line
  [[ $1 = disk1 || $1 = disk2 ]] || die "unknown OS disk $1"
  IFS= read -r line < "$file" || die "cannot read $file"
  [[ $line =~ ^set[[:space:]]+kernel_options=\"(.*)\"$ ]] || die "invalid $file"
  printf '%s' "${BASH_REMATCH[1]}"
}
