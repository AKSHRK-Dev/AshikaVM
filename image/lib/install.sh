# shellcheck shell=sh
# AshikaVM: download, check and unpack a root file system, then adjust it so it works under proot.

# install_os DISTRO RELEASE  -> installs into $AVM_ROOTFS (replacing what is there)
install_os() {
  _distro=$1 _release=$2
  catalog_refresh || die "OS の一覧を取得できませんでした（ネットワークを確認してください）。" "Could not download the OS list (check the network)."
  [ -n "$_release" ] && [ "$_release" != auto ] || _release=$(catalog_auto_release "$_distro")
  _path=$(catalog_path "$_distro" "$_release")
  [ -n "$_path" ] || die "「$_distro $_release」はこの CPU（$(avm_arch)）向けにありません。ashikavm os list で一覧を見られます。" "\"$_distro $_release\" is not available for this CPU ($(avm_arch)). See: ashikavm os list"

  _dl=$AVM_STATE/download
  mkdir -p "$_dl"
  say "$_distro $_release（$(avm_arch)）をダウンロードしています…" "Downloading $_distro $_release ($(avm_arch))…"
  fetch "$AVM_IMAGES_URL$_path""SHA256SUMS" "$_dl/SHA256SUMS" || die "ダウンロードに失敗しました。" "Download failed."
  fetch "$AVM_IMAGES_URL$_path""rootfs.tar.xz" "$_dl/rootfs.tar.xz" || die "ダウンロードに失敗しました。" "Download failed."

  # The image server publishes a checksum for every file. Refuse anything that does not match.
  _want=$(awk '$2 == "rootfs.tar.xz" || $2 == "*rootfs.tar.xz" { print $1 }' "$_dl/SHA256SUMS")
  _got=$(sha256sum "$_dl/rootfs.tar.xz" | cut -d' ' -f1)
  [ -n "$_want" ] && [ "$_want" = "$_got" ] || { rm -f "$_dl/rootfs.tar.xz"; die "ダウンロードしたファイルが壊れています（チェックサムが合いません）。もう一度お試しください。" "The download is corrupted (checksum mismatch). Please try again."; }

  say "展開しています…" "Unpacking…"
  _new=$AVM_DATA/rootfs.new
  make_removable "$_new"
  rm -rf "$_new"
  mkdir -p "$_new"
  # We are not root: owners cannot be kept and device files cannot be created (proot provides /dev).
  # -p keeps the permission bits as they are in the image, set-user-ID included (sudo, su, passwd):
  # without it they are dropped, and proot can then not let those programs act as root.
  tar -xJpf "$_dl/rootfs.tar.xz" -C "$_new" --no-same-owner --exclude='./dev/*' --exclude='dev/*' 2>"$_dl/tar.log" || {
    tail -n 5 "$_dl/tar.log" >&2
    die "展開に失敗しました。ディスクの空きを確認してください。" "Unpacking failed. Check the free disk space."
  }
  rm -f "$_dl/rootfs.tar.xz"
  # Some files are shipped without read/write permission for their owner (for example /etc/shadow on some
  # distributions). As a normal user we could then never read them, even as proot's fake root.
  chmod -R u+rwX "$_new"

  adjust_rootfs "$_new" "$_distro"

  if [ -d "$AVM_ROOTFS" ]; then
    make_removable "$AVM_ROOTFS"
    rm -rf "$AVM_ROOTFS"
  fi
  mv "$_new" "$AVM_ROOTFS"
  # switching from the KVM mode: its disk is replaced by this OS (backups are kept)
  rm -rf "$AVM_DATA/vm"
  {
    echo "DISTRO=$_distro"
    echo "RELEASE=$_release"
    echo "MODE=proot"
    echo "ARCH=$(avm_arch)"
    echo "INSTALLED=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "SOURCE=$_path"
  } >"$AVM_STATE/os"
  say "$_distro $_release を入れました。" "Installed $_distro $_release."
}

# Changes that make a normal root file system behave inside proot (fake root, no init system).
adjust_rootfs() {
  _r=$1 _distro=$2
  # /etc/systemd/system: where unit files go, also on distributions without systemd (Alpine, Void, Slackware…)
  mkdir -p "$_r/dev" "$_r/proc" "$_r/sys" "$_r/tmp" "$_r/run" "$_r/root" "$_r/var/log/ashikavm" "$_r/etc/ashikavm/enabled" \
    "$_r/etc/systemd/system" "$_r/usr/local/bin" "$_r/usr/sbin"
  chmod 1777 "$_r/tmp"

  # Networking: the container's DNS settings are copied in at every start (see start); hosts only once.
  rm -f "$_r/etc/resolv.conf"
  printf '127.0.0.1\tlocalhost ashikavm\n::1\tlocalhost ip6-localhost ip6-loopback\n' >"$_r/etc/hosts"
  echo ashikavm >"$_r/etc/hostname"

  # Debian, Ubuntu and relatives
  if [ -d "$_r/etc/apt" ]; then
    mkdir -p "$_r/etc/apt/apt.conf.d"
    cat >"$_r/etc/apt/apt.conf.d/99ashikavm" <<'EOF'
// AshikaVM: apt drops privileges to the _apt user for downloads, which a fake root cannot do.
APT::Sandbox::User "root";
// Do not download translations of package descriptions (less traffic, less memory).
Acquire::Languages "none";
EOF
    # Do not start services by themselves when a package is installed (start them with systemctl).
    printf '#!/bin/sh\nexit 101\n' >"$_r/usr/sbin/policy-rc.d"
    chmod 755 "$_r/usr/sbin/policy-rc.d"
  fi

  # Arch Linux and relatives: pacman's download sandbox and disk-space check need real root/mounts.
  if [ -f "$_r/etc/pacman.conf" ]; then
    sed -i -e 's/^[#[:space:]]*CheckSpace/#CheckSpace/' "$_r/etc/pacman.conf"
    grep -q '^DisableSandbox' "$_r/etc/pacman.conf" || sed -i '/^\[options\]/a DisableSandbox' "$_r/etc/pacman.conf"
  fi

  # Things to do once, inside the guest, on the first start (see guest/firstboot).
  : >"$_r/etc/ashikavm/firstboot"

  # The start-up script people can edit (runs in the background at every start).
  [ -f "$_r/etc/ashikavm/boot.sh" ] || cat >"$_r/etc/ashikavm/boot.sh" <<'EOF'
#!/bin/sh
# AshikaVM: this runs in the background every time the server starts.
# Output goes to /var/log/ashikavm/boot.log. For services, "systemctl enable --now NAME" is usually better.
# Example:
#   cd /root/app && ./run.sh
EOF
  chmod 755 "$_r/etc/ashikavm/boot.sh"
  return 0
}
