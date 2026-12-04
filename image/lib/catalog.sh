# shellcheck shell=sh
# AshikaVM: the list of operating systems, read from the image server's index.
# Index lines: distro;release;arch;variant;timestamp;path   (we use variant "default")

AVM_INDEX=$AVM_STATE/index-system

# Distributions that cannot work without a real init system or kernel features proot does not provide.
AVM_UNSUPPORTED="nixos openwrt"

# Refresh the index at most every 6 hours (or when forced with "force").
catalog_refresh() {
  mkdir -p "$AVM_STATE"
  if [ "${1:-}" = force ] || [ ! -s "$AVM_INDEX" ] || [ $(($(date +%s) - $(mtime "$AVM_INDEX"))) -gt 21600 ]; then
    fetch "$AVM_INDEX_URL" "$AVM_INDEX" || [ -s "$AVM_INDEX" ] || return 1
  fi
}

# All distributions available for this CPU
catalog_distros() {
  _arch=$(avm_arch)
  awk -F';' -v a="$_arch" '$3 == a && $4 == "default" { print $1 }' "$AVM_INDEX" | sort -u | while read -r _d; do
    case " $AVM_UNSUPPORTED " in *" $_d "*) ;; *) echo "$_d" ;; esac
  done
}

# Releases of one distribution for this CPU, newest first where the names are numbers
catalog_releases() {
  _arch=$(avm_arch)
  awk -F';' -v d="$1" -v a="$_arch" '$1 == d && $3 == a && $4 == "default" { print $2 }' "$AVM_INDEX" | sort -u | sort -t. -k1,1nr -k2,2nr -k3,3nr
}

# The release to use when the setting says "auto" (or is empty):
#  - Ubuntu: the newest long-term-support release; Debian and Devuan: the newest stable release
#  - otherwise: the highest version number, leaving out development lines (edge, sid, rawhide…)
catalog_auto_release() {
  _all=$(catalog_releases "$1")
  case $1 in
    ubuntu) _prefer="resolute noble jammy" ;;
    debian) _prefer="trixie bookworm" ;;
    devuan) _prefer="excalibur daedalus" ;;
    *) _prefer="" ;;
  esac
  for _r in $_prefer; do
    if printf '%s\n' "$_all" | grep -qx "$_r"; then echo "$_r"; return 0; fi
  done
  _num=$(printf '%s\n' "$_all" | grep -E '^[0-9]' | head -n 1)
  if [ -n "$_num" ]; then echo "$_num"; return 0; fi
  printf '%s\n' "$_all" | grep -vxE 'edge|sid|rawhide|tumbleweed|testing|unstable|devel' | head -n 1 | grep . || printf '%s\n' "$_all" | head -n 1
}

# Path on the image server of the newest build of DISTRO RELEASE for this CPU
catalog_path() {
  _arch=$(avm_arch)
  awk -F';' -v d="$1" -v r="$2" -v a="$_arch" '$1 == d && $2 == r && $3 == a && $4 == "default" { print $5 ";" $6 }' "$AVM_INDEX" | sort | tail -n 1 | cut -d';' -f2
}
