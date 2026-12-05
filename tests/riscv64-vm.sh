#!/usr/bin/env bash
# AshikaVM RISC-V test: boots Ubuntu 26.04 (riscv64, Linux 7.x) in a full-system QEMU virtual machine
# on an x86 GitHub runner, installs Docker in it, loads the riscv64 AshikaVM image and runs
# tests/smoke.sh inside, with the same container restrictions as on amd64/arm64.
# (User-mode QEMU cannot be used: it does not support ptrace, which proot needs.)
#
#   tests/riscv64-vm.sh IMAGE_TAR DISTRO...
set -euo pipefail

IMAGE_TAR=$1
shift
DISTROS=("$@")
WORK=$(mktemp -d)
BASE=https://cloud-images.ubuntu.com/resolute/current
IMG=resolute-server-cloudimg-riscv64.img

log() { printf '\n==> %s\n' "$*"; }

log "packages"
sudo apt-get update -qq
# qemu-system-riscv64 is in qemu-system-riscv on Ubuntu 26.04 (qemu-system-misc before).
QEMU_PKG=qemu-system-riscv
apt-cache show "$QEMU_PKG" >/dev/null 2>&1 || QEMU_PKG=qemu-system-misc
sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$QEMU_PKG" opensbi cloud-image-utils qemu-utils zstd >/dev/null
qemu-system-riscv64 --version | head -n 1

log "Ubuntu riscv64 cloud image (checked against the published SHA256SUMS)"
curl -fsSL -o "$WORK/$IMG" "$BASE/$IMG"
curl -fsSL -o "$WORK/SHA256SUMS" "$BASE/SHA256SUMS"
(cd "$WORK" && grep " \*$IMG\$" SHA256SUMS | sha256sum -c -)
qemu-img create -q -f qcow2 -F qcow2 -b "$WORK/$IMG" "$WORK/disk.qcow2" 30G

# The kernel is booted directly (no U-Boot); Ubuntu 25.10+ is built for RVA23, hence -cpu rva23s64 (QEMU 10+).
# fw_dynamic, not fw_jump: fw_jump moves the device tree to 32 MB past the kernel, inside this 48 MB kernel.
log "kernel and initrd (checked against the published SHA256SUMS)"
KBASE=$BASE/unpacked
KER=resolute-server-cloudimg-riscv64-vmlinuz-generic
INI=resolute-server-cloudimg-riscv64-initrd-generic
curl -fsSL -o "$WORK/$KER" "$KBASE/$KER"
curl -fsSL -o "$WORK/$INI" "$KBASE/$INI"
curl -fsSL -o "$WORK/SHA256SUMS.unpacked" "$KBASE/SHA256SUMS"
(cd "$WORK" && grep -E " \*($KER|$INI)\$" SHA256SUMS.unpacked | sha256sum -c -)
# QEMU needs the plain Image: unpack a gzip file or an EFI zboot image.
k=$WORK/$KER
if [ "$(head -c 2 "$k" | od -An -tx1 | tr -d ' ')" = 1f8b ]; then
  gunzip -c "$k" >"$WORK/Image"
elif [ "$(dd if="$k" bs=1 skip=4 count=4 2>/dev/null)" = zimg ]; then
  off=$(od -An -tu4 -j8 -N4 "$k" | tr -d ' ')
  size=$(od -An -tu4 -j12 -N4 "$k" | tr -d ' ')
  comp=$(dd if="$k" bs=1 skip=24 count=32 2>/dev/null | tr -d '\0')
  case $comp in
    gzip) dec=(gunzip -c) ;;
    zstd22 | zstd) dec=(zstd -dc) ;;
    xz) dec=(xz -dc) ;;
    lzma) dec=(xz --format=lzma -dc) ;;
    *) echo "unknown zboot compression: $comp"; exit 1 ;;
  esac
  dd if="$k" bs=1M iflag=skip_bytes,count_bytes skip="$off" count="$size" status=none | "${dec[@]}" >"$WORK/Image"
else
  cp "$k" "$WORK/Image"
fi
file "$WORK/Image" || true

ssh-keygen -q -t ed25519 -N '' -f "$WORK/vmkey"
cat >"$WORK/user-data" <<EOF
#cloud-config
ssh_authorized_keys:
  - $(cat "$WORK/vmkey.pub")
package_update: false
EOF
printf 'instance-id: ashikavm-riscv64\nlocal-hostname: ashikavm-riscv64\n' >"$WORK/meta-data"
cloud-localds "$WORK/seed.img" "$WORK/user-data" "$WORK/meta-data"

log "boot (emulated, takes a few minutes)"
qemu-system-riscv64 -machine virt -cpu rva23s64 -smp 4 -m 6G -display none \
  -bios /usr/lib/riscv64-linux-gnu/opensbi/generic/fw_dynamic.bin \
  -kernel "$WORK/Image" -initrd "$WORK/$INI" \
  -append "root=LABEL=cloudimg-rootfs ro console=ttyS0 earlycon=sbi" \
  -drive if=virtio,format=qcow2,file="$WORK/disk.qcow2" \
  -drive if=virtio,format=raw,file="$WORK/seed.img" \
  -device virtio-rng-pci \
  -netdev user,id=net0,hostfwd=tcp:127.0.0.1:2222-:22 -device virtio-net-pci,netdev=net0 \
  -serial file:"$WORK/console.log" &
QEMU=$!
trap 'kill $QEMU 2>/dev/null || true' EXIT

SSH=(ssh -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o ServerAliveInterval=30 -i "$WORK/vmkey" -p 2222 ubuntu@127.0.0.1)
for i in $(seq 1 270); do
  if "${SSH[@]}" true 2>/dev/null; then break; fi
  if ! kill -0 "$QEMU" 2>/dev/null; then echo "QEMU exited"; tail -n 50 "$WORK/console.log" 2>/dev/null; exit 1; fi
  if [ "$i" = 270 ]; then echo "the VM did not come up"; tail -n 50 "$WORK/console.log"; exit 1; fi
  if [ $((i % 30)) = 0 ]; then echo "--- console after $((i / 6)) min ---"; tail -n 5 "$WORK/console.log" 2>/dev/null; fi
  sleep 10
done
"${SSH[@]}" 'uname -a; nproc; free -m | head -2'

log "docker in the VM"
"${SSH[@]}" 'sudo cloud-init status --wait >/dev/null 2>&1; sudo apt-get update -qq && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker.io >/dev/null && sudo docker version --format "{{.Server.Version}}"'

log "load the riscv64 image"
scp -q -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "$WORK/vmkey" -P 2222 "$IMAGE_TAR" tests/smoke.sh ubuntu@127.0.0.1:
"${SSH[@]}" "sudo docker load -i $(basename "$IMAGE_TAR") | tail -n 1"

# /tmp is a tmpfs on Ubuntu 26.04: files unpacked there would count against the container's
# 512 MB memory limit (and could not be reclaimed), so the test's data lives on disk instead.
"${SSH[@]}" 'df -h / /tmp /var/tmp; free -m | head -2'

rc=0
for d in "${DISTROS[@]}"; do
  log "smoke test: $d"
  if "${SSH[@]}" "sudo env TMPDIR=/var/tmp TIME_SCALE=6 bash smoke.sh ashikavm:riscv64 $d" | tee "$WORK/out-$d.txt"; then :; else rc=1; fi
  grep '^| ' "$WORK/out-$d.txt" >>"${GITHUB_STEP_SUMMARY:-/dev/null}" || true
done
exit $rc
