# Per-disk boot files on disk 0 during install. Caller mounts disk 0 at $disk0, sources
# boot-disk.sh, and defines die(), say() and unpack().

check_install_disk() {
  [[ $1 = disk1 || $1 = disk2 ]] || die "unknown OS disk $1"
}

# Read the stage 1 files back from disk for the checksum.
drop_disk_caches() { echo 1 > /proc/sys/vm/drop_caches; }

# begin_install <diskN>: drop the completion marker before any other install write.
begin_install() {
  local diskN=$1 dir
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  rm -f "$dir/image" && sync -f "$disk0" ||
    die "cannot clear the completion marker for $diskN"
}

stage1_boot_files_ready() {
  local diskN=$1 dir file
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  for file in stage1-vmlinuz stage1-initrd.img; do
    [ -f "$dir/$file" ] && [ -s "$dir/$file" ] || return 1
  done
}

# write_disk_stage1 <diskN> <stage1_image>: stage 1 payload for one OS disk on disk 0.
write_disk_stage1() {
  local diskN=$1 image=$2 dir new
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  new=$dir/stage1.new
  say "writing the stage 1 files of $image to $diskN on disk 0"
  rm -rf "$new" && mkdir "$new" || die "cannot prepare $new"
  unpack "$image" "disk 0 ($diskN)" : "$new" stage1-vmlinuz stage1-initrd.img stage1.sha256 ||
    die "cannot unpack $image onto disk 0 ($diskN)"
  sync -f "$disk0" && drop_disk_caches || die "cannot prepare to verify the stage 1 files on $diskN"
  (cd "$new" && sha256sum --quiet -c stage1.sha256) ||
    die "the stage 1 files of $image on disk 0 ($diskN) do not match stage1.sha256"
  mv -fT "$new/stage1-initrd.img" "$dir/stage1-initrd.img" &&
    mv -fT "$new/stage1-vmlinuz" "$dir/stage1-vmlinuz" &&
    rm -rf "$new" && sync -f "$disk0" || die "cannot install the stage 1 files on $diskN"
  say "wrote the stage 1 files of $image to $diskN on disk 0"
}

# finish_install <diskN> <stage2_image> <transition> <kernel_options>: after stage 2 succeeded.
finish_install() {
  local diskN=$1 stage2_image=$2 transition=$3 kernel_options=$4 dir
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  stage1_boot_files_ready "$diskN" ||
    die "cannot finish install on $diskN: stage 1 files are missing or empty"
  printf '%s\n' "$transition" > "$dir/transition.new" &&
    mv -fT "$dir/transition.new" "$dir/transition" ||
    die "cannot write $dir/transition"
  write_kernel_options "$diskN" "$kernel_options"
  # Persist the boot files and image name before the final rename makes the OS bootable.
  printf '%s\n' "$stage2_image" > "$dir/image.new" &&
    sync -f "$disk0" &&
    mv -fT "$dir/image.new" "$dir/image" ||
    die "cannot write $dir/image"
  sync -f "$disk0" || die "cannot sync $dir/image"
  say "finished install on $diskN: $stage2_image"
}
