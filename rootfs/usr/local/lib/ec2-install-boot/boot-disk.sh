# Disk 0 helpers shared by the memory OS and stage 1. The caller mounts disk 0 at $disk0
# and defines die(). Paths are $disk0/disk1/ and $disk0/disk2/ for stage 1 payloads,
# and $disk0/grub-disk1 and $disk0/grub-disk2 for which stage 1 GRUB starts.

# Both stages use the current self show. Emergency handover may have no state.
current_owner() {
  local instance role
  [ -n "${state:-}" ] || return 1
  instance=$(value INSTANCE_ID) || return 1
  role=$(value ROLE_ID) || return 1
  [[ $instance =~ ^i-[^[:space:]]+$ && $role =~ ^role-[^[:space:]]+$ ]] || return 1
  printf 'INSTANCE_ID=%s\nROLE_ID=%s\n' "$instance" "$role"
}

disk_owner_matches() {
  local file=$disk0/$1/owner expected actual
  [ -f "$file" ] && [ -r "$file" ] || return 1
  expected=$(current_owner) || return 1
  # Read to EOF, preserving the final newline and rejecting embedded NULs.
  if IFS= read -r -d '' actual < "$file"; then return 1; fi
  [[ $actual = "$expected"$'\n' ]]
}

# Only report images installed for the current instance and role.
boot_disk_status_images() {
  local img1= img2=
  if [ -s "$disk0/disk1/image" ] && disk_owner_matches disk1; then
    img1=$(< "$disk0/disk1/image") || say "cannot read the image name for disk 1"
  fi
  if [ -s "$disk0/disk2/image" ] && disk_owner_matches disk2; then
    img2=$(< "$disk0/disk2/image") || say "cannot read the image name for disk 2"
  fi
  printf -v "$1" '%s' "$img1"
  printf -v "$2" '%s' "$img2"
}

# boot_status_write <word> <boot> [flag]: publish status from disk 0 image names.
# Returns whether S3 accepted the write. Touches flag only on success; removes flag on failure.
boot_status_write() {
  local word=$1 boot=$2 flag=${3:-} d1= d2=
  boot_disk_status_images d1 d2
  if ec2-install-boot self status "$word" "$boot" "$d1" "$d2"; then
    if [ -n "$flag" ]; then
      : >"$flag" || say "cannot write $flag, going on"
    fi
    return 0
  fi
  if [ -n "$flag" ]; then
    rm -f "$flag"
  fi
  return 1
}

# boot_status <word> <boot> [flag]: best-effort publish for stage 1 and ordinary paths.
boot_status() {
  boot_status_write "$@" || say "cannot write the status to S3, going on"
}

# Only the memory OS writes image, after the install has succeeded.
complete_os() {
  local file
  [[ $1 = disk1 || $1 = disk2 ]] || return 1
  disk_owner_matches "$1" || return 1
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
