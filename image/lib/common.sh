# shellcheck shell=sh
# shellcheck disable=SC2034  # the settings below are used by the files that source this one
# AshikaVM: shared settings and helpers for the host side (runs in the container, outside the guest Linux).
# Everything here is POSIX sh so it runs on BusyBox ash with no extra runtime (keeps memory use near zero).

AVM_VERSION=2.0.0

# Where AshikaVM itself lives (read-only image) and where the server's data lives (writable volume).
AVM_ROOT=${ASHIKAVM_ROOT:-/opt/ashikavm}
AVM_DATA=${ASHIKAVM_DATA:-/home/container}
AVM_STATE=$AVM_DATA/.ashikavm
AVM_ROOTFS=$AVM_DATA/rootfs
AVM_BACKUPS=$AVM_DATA/backups

# Root file systems come from the official LXC/Incus image server (signed builds, many distributions).
AVM_IMAGES_URL=${ASHIKAVM_IMAGES_URL:-https://images.linuxcontainers.org}
AVM_INDEX_URL=$AVM_IMAGES_URL/meta/1.0/index-system

# Language of messages: ja (default) or en. Set with the AVM_LANG variable.
case ${AVM_LANG:-ja} in en*) AVM_LANG=en ;; *) AVM_LANG=ja ;; esac

# t "日本語" "English" -> prints the one for the current language
t() { if [ "$AVM_LANG" = en ]; then printf '%s' "$2"; else printf '%s' "$1"; fi; }
say() { printf '\033[1;36m[AshikaVM]\033[0m %s\n' "$(t "$1" "$2")"; }
warn() { printf '\033[1;33m[AshikaVM]\033[0m %s\n' "$(t "$1" "$2")" >&2; }
die() { printf '\033[1;31m[AshikaVM]\033[0m %s\n' "$(t "$1" "$2")" >&2; exit 1; }

# CPU architecture in the naming used by the image server
avm_arch() {
  case $(uname -m) in
    x86_64 | amd64) echo amd64 ;;
    aarch64 | arm64) echo arm64 ;;
    riscv64) echo riscv64 ;;
    *) uname -m ;;
  esac
}

# fetch URL FILE: download to FILE.part, then move into place only when complete
fetch() {
  _url=$1 _out=$2
  rm -f "$_out.part"
  if command -v curl >/dev/null 2>&1; then
    curl -fL --retry 3 --connect-timeout 15 -sS -o "$_out.part" "$_url" || { rm -f "$_out.part"; return 1; }
  else
    wget -q -T 30 -O "$_out.part" "$_url" || { rm -f "$_out.part"; return 1; }
  fi
  mv "$_out.part" "$_out"
}

# file modification time in seconds (BusyBox and GNU stat)
mtime() { stat -c %Y "$1" 2>/dev/null || echo 0; }

# Read one key from a simple KEY=VALUE file
conf_get() { [ -f "$1" ] && sed -n "s/^$2=//p" "$1" | head -n 1; }

# Make every file and folder writable by us again (needed before deleting a root file system,
# because some distributions ship read-only folders and we are not real root).
make_removable() { [ -e "$1" ] && chmod -R u+rwX "$1" 2>/dev/null; return 0; }
