# shellcheck shell=sh
# AshikaVM: whole-system backups of the guest Linux. Made while it is stopped (consistent), or with "live"
# while it keeps running (ashikavm backup): files being written at that moment may be caught half-way, so
# databases are safest with the stopped kind (ashikavm backup --stop).
# Stored in $AVM_BACKUPS as NAME.tar.zst (or .tar.gz when zstd is missing). Single-threaded on purpose,
# so a backup never takes more CPU than the server is allowed.

backup_create() { # backup_create [NAME] [live]
  _live=${2:-}
  _name=$(printf '%s' "${1:-}" | tr -cd 'A-Za-z0-9._-' | cut -c1-60)
  [ -n "$_name" ] || _name="$(conf_get "$AVM_STATE/os" DISTRO)-$(date +%Y%m%d-%H%M%S)"
  mkdir -p "$AVM_BACKUPS"
  [ -d "$AVM_ROOTFS" ] || die "バックアップするものがありません。" "There is nothing to back up."
  if command -v zstd >/dev/null 2>&1; then _ext=tar.zst; else _ext=tar.gz; fi
  _file=$AVM_BACKUPS/$_name.$_ext
  [ -e "$_file" ] && die "同じ名前のバックアップがあります: $_name" "A backup with this name already exists: $_name"
  say "バックアップを作っています（$_name）…" "Creating backup ($_name)…"
  # The OS record goes in too, so a restore knows what it is.
  cp "$AVM_STATE/os" "$AVM_ROOTFS/etc/ashikavm/os.backup" 2>/dev/null
  # Running: files may change or go away while they are read; that is expected, not a failure.
  # Runtime-only folders are left out. Low priority, so the server's own programs come first.
  _opts=
  [ "$_live" = live ] && _opts="--ignore-failed-read --warning=no-file-changed --warning=no-file-removed --exclude=./tmp/* --exclude=./var/tmp/* --exclude=./run/*"
  if [ "$_ext" = tar.zst ]; then
    { nice -n 10 tar -C "$AVM_ROOTFS" $_opts -cf - . 2>/dev/null; [ $? -le 1 ]; } | nice -n 10 zstd -q -T1 -3 -o "$_file.part"
  else
    { nice -n 10 tar -C "$AVM_ROOTFS" $_opts -czf "$_file.part" . 2>/dev/null; [ $? -le 1 ]; }
  fi || { rm -f "$_file.part"; die "バックアップに失敗しました。ディスクの空きを確認してください。" "The backup failed. Check the free disk space."; }
  mv "$_file.part" "$_file"
  say "バックアップしました: $(basename "$_file")（$(du -h "$_file" | cut -f1)）" "Backup created: $(basename "$_file") ($(du -h "$_file" | cut -f1))"
}

backup_restore() {
  _file=$AVM_BACKUPS/$(basename "$1")
  [ -f "$_file" ] || die "バックアップが見つかりません: $1" "Backup not found: $1"
  say "$(basename "$_file") から戻しています…" "Restoring from $(basename "$_file")…"
  _new=$AVM_DATA/rootfs.new
  make_removable "$_new"
  rm -rf "$_new"
  mkdir -p "$_new"
  case $_file in
    *.tar.zst) zstd -dc "$_file" | tar -C "$_new" -xpf - --no-same-owner ;;
    *) tar -C "$_new" -xzpf "$_file" --no-same-owner ;;
  esac || { make_removable "$_new"; rm -rf "$_new"; die "戻せませんでした（ファイルが壊れているか、ディスクが足りません）。" "Could not restore (the file is damaged or the disk is full)."; }
  chmod -R u+rwX "$_new"
  make_removable "$AVM_ROOTFS"
  rm -rf "$AVM_ROOTFS"
  mv "$_new" "$AVM_ROOTFS"
  [ -f "$AVM_ROOTFS/etc/ashikavm/os.backup" ] && cp "$AVM_ROOTFS/etc/ashikavm/os.backup" "$AVM_STATE/os"
  say "戻しました。" "Restored."
}

backup_delete() {
  _file=$AVM_BACKUPS/$(basename "$1")
  [ -f "$_file" ] || die "バックアップが見つかりません: $1" "Backup not found: $1"
  rm -f "$_file"
  say "削除しました: $(basename "$_file")" "Deleted: $(basename "$_file")"
}
