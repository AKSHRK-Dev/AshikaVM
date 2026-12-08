#!/usr/bin/env bash
# AshikaVM end-to-end test for one distribution.
#
#   tests/smoke.sh IMAGE DISTRO
#
# Runs the image with the same restrictions as the ASHIKA panel (stricter than Pterodactyl's defaults):
# not root, every capability dropped, no-new-privileges, read-only image, 256 MB /tmp, 512 processes,
# 512 MB memory, 1 CPU. The console is driven through stdin, like the panel's console.
set -uo pipefail

IMAGE=$1
DISTRO=$2
# Slow machines (the emulated RISC-V test) multiply every wait by this
SCALE=${TIME_SCALE:-1}
ARCH=$(uname -m)
case $ARCH in x86_64) LXC_ARCH=amd64 ;; aarch64) LXC_ARCH=arm64 ;; riscv64) LXC_ARCH=riscv64 ;; *) LXC_ARCH=$ARCH ;; esac

WORK=$(mktemp -d)
DATA=$WORK/data
mkdir -p "$DATA"
chmod 777 "$DATA"
NAME=avm-test-$DISTRO-$$
FAILS=()
declare -A R

log() { printf '\n==> %s\n' "$*"; }
fail() { FAILS+=("$1"); printf '::error::%s: %s\n' "$DISTRO" "$1"; }

# Skip distributions the image server does not build for this CPU
if ! curl -fsSL https://images.linuxcontainers.org/meta/1.0/index-system | awk -F';' -v d="$DISTRO" -v a="$LXC_ARCH" '$1 == d && $3 == a && $4 == "default" { f = 1 } END { exit !f }'; then
  echo "| $DISTRO | $LXC_ARCH | not built for this CPU (skipped) |||||||||" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
  exit 0
fi

ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
# The panel's settings (guest/provision): root password (hashed), SSH key, and with AUTO_SSH=1 SSH on by itself
ROOT_PASS=ci-pass-$RANDOM
ROOT_HASH=$(openssl passwd -6 -salt "$(openssl rand -hex 8)" "$ROOT_PASS")
command -v sshpass >/dev/null 2>&1 || sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq sshpass >/dev/null 2>&1 || true

RUN=0
start() {
  RUN=$((RUN + 1))
  OUT=$WORK/out.$RUN
  rm -f "$WORK/in"
  mkfifo "$WORK/in"
  docker rm -f "$NAME" >/dev/null 2>&1
  docker run --name "$NAME" -i \
    --user 1000:1000 --cap-drop ALL --security-opt no-new-privileges --read-only \
    --tmpfs /tmp:rw,exec,nosuid,nodev,size=256m --pids-limit 512 \
    --memory 512m --memory-swap 512m --cpus 1 \
    -e OS_DISTRO="$DISTRO" -e OS_RELEASE=auto -e SERVER_PORT=2222 -e SERVER_PORTS=2222 -e AVM_LANG=en -e HOME=/home/container \
    -e AVM_ROOT_PASSWORD_HASH="$ROOT_HASH" -e AVM_SSH_KEYS="$(cat "$WORK/key.pub")" -e AVM_SSH="${AUTO_SSH:-0}" \
    -v "$DATA:/home/container" \
    --entrypoint "" "$IMAGE" /bin/sh -c '/opt/ashikavm/bin/ashikavm-start' <"$WORK/in" >"$OUT" 2>&1 &
  DOCKER_PID=$!
  exec 9>"$WORK/in"
}
send() { printf '%s\n' "$*" >&9; }
# wait_for PATTERN SECONDS [COUNT]  -> waits until PATTERN appears COUNT times in the current output
wait_for() {
  local pat=$1 secs=$(($2 * SCALE)) count=${3:-1} i=0
  while [ "$i" -lt "$secs" ]; do
    [ "$(grep -c -- "$pat" "$OUT" 2>/dev/null)" -ge "$count" ] && return 0
    if ! kill -0 "$DOCKER_PID" 2>/dev/null; then return 1; fi
    sleep 1
    i=$((i + 1))
  done
  return 1
}
stop_container() {
  docker kill --signal INT "$NAME" >/dev/null 2>&1
  local i=0
  while kill -0 "$DOCKER_PID" 2>/dev/null && [ $i -lt $((60 * SCALE)) ]; do sleep 1; i=$((i + 1)); done
  exec 9>&-
  [ $i -lt $((60 * SCALE)) ]
}

# ---------------------------------------------------------------- first start (download + install)
log "first start: $DISTRO ($LXC_ARCH)"
t0=$(date +%s)
start
if wait_for 'AshikaVM is ready' 900; then
  R[install]="$(($(date +%s) - t0)) s"
else
  fail "did not become ready on the first start"
  tail -n 40 "$OUT"
  docker rm -f "$NAME" >/dev/null 2>&1
  exit 1
fi

# idle resources right after start (nothing of ours running yet)
sleep 8
R[mem]=$(docker stats --no-stream --format '{{.MemUsage}}' "$NAME" | cut -d/ -f1 | xargs)
R[cpu]=$(docker stats --no-stream --format '{{.CPUPerc}}' "$NAME")
R[procs]=$(docker top "$NAME" -o pid | tail -n +2 | wc -l)
log "idle: memory ${R[mem]}, cpu ${R[cpu]}, processes ${R[procs]}"
docker top "$NAME" -o pid,rss,args

# ---------------------------------------------------------------- the panel's settings (guest/provision)
log "provision"
send "[ \"\$(grep -h '^root:' /etc/shadow /etc/passwd 2>/dev/null | head -n 1 | cut -d: -f2)\" = '$ROOT_HASH' ] && echo PROV-HASH-OK; grep -qxF '$(cat "$WORK/key.pub")' /root/.ssh/authorized_keys && echo PROV-KEY-OK; echo PROV-END"
if wait_for 'PROV-END' 30 && grep -q PROV-HASH-OK "$OUT" && grep -q PROV-KEY-OK "$OUT"; then R[prov]=ok; else R[prov]=FAIL; fail "root password or SSH key from the panel not applied"; fi
# SSH turned on by itself (in the background): wait for it before anything else uses the package manager
if [ "${AUTO_SSH:-0}" = 1 ]; then
  wait_for 'SSH is running\|Could not install dropbear' $((600 * ${TIME_SCALE:-1})) || true
fi

# ---------------------------------------------------------------- packages
log "package manager"
send 'for pm in apt-get apk pacman dnf yum zypper xbps-install emerge; do command -v $pm >/dev/null 2>&1 && break; done; echo "PM=$pm"'
send 'case $pm in apt-get) apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq nano ;; apk) apk add -q nano ;; pacman) pacman -Sy --noconfirm --needed nano ;; dnf) dnf install -y -q nano ;; yum) yum install -y -q nano ;; zypper) zypper -n -q install nano ;; xbps-install) xbps-install -Syu xbps; xbps-install -Sy nano ;; *) echo PKG-SKIP ;; esac >/tmp/pkg.log 2>&1; command -v nano >/dev/null && echo PKG-OK || { echo PKG-FAIL; tail -n 15 /tmp/pkg.log; }'
if wait_for 'PKG-OK\|PKG-FAIL\|PKG-SKIP' 600; then
  if grep -q PKG-OK "$OUT"; then R[pkg]=ok; elif grep -q PKG-SKIP "$OUT"; then R[pkg]=skip; else R[pkg]=FAIL; fail "package install failed"; fi
else
  R[pkg]=FAIL; fail "package install timed out"
  echo "--- processes while waiting for the package manager ---"; docker top "$NAME" -o pid,ppid,stat,wchan:24,etime,args
  echo "--- /tmp/pkg.log ---"; tail -n 30 "$DATA/rootfs/tmp/pkg.log" 2>/dev/null
fi
grep -m1 '^PM=' "$OUT"

# ---------------------------------------------------------------- systemctl stand-in
log "systemctl"
send "printf '[Unit]\nDescription=AshikaVM test\n[Service]\nExecStart=/bin/sh -c \"while :; do date > /tmp/avmtest; sleep 2; done\"\nRestart=always\n' > /etc/systemd/system/avmtest.service"
send 'systemctl enable --now avmtest >/dev/null; sleep 3; echo "SVC=$(systemctl is-active avmtest) FILE=$(test -s /tmp/avmtest && echo yes)"'
if wait_for 'SVC=' 30 && grep -q 'SVC=active FILE=yes' "$OUT"; then R[systemctl]=ok; else
  R[systemctl]=FAIL; fail "systemctl service did not run"
  send 'systemctl status avmtest; echo "--- unit log"; cat /var/log/ashikavm/avmtest.service.log; ls -la /run/ashikavm /etc/ashikavm/enabled; echo DIAG-END'
  wait_for 'DIAG-END' 30
fi

# ---------------------------------------------------------------- ashikavm commands
log "ashikavm status / ports"
send 'ashikavm status; echo STATUS-END'
wait_for 'STATUS-END' 60
grep -q '^Memory' "$OUT" && R[status]=ok || { R[status]=FAIL; fail "ashikavm status shows no memory line"; }
send 'ashikavm ports; echo PORTS-END'
wait_for 'PORTS-END' 30 && R[ports]=ok || { R[ports]=FAIL; fail "ashikavm ports"; }

# ---------------------------------------------------------------- /proc shows this server, not the host (lib/procfs.sh)
log "/proc"
send 'echo "PROCFS mem=$(awk "/^MemTotal/ { print \$2 }" /proc/meminfo) cpus=$(grep -c "^cpu[0-9]" /proc/stat) swap=$(awk "/^SwapTotal/ { print \$2 }" /proc/meminfo) up=$(cut -d. -f1 /proc/uptime) online=$(cat /sys/devices/system/cpu/online) load=$(cut -d" " -f1 /proc/loadavg) END"'
if wait_for 'PROCFS mem=.* END' 30; then
  PROCLINE=$(grep -m1 'PROCFS mem=' "$OUT" | tr -d '\r')
  echo "$PROCLINE"
  # 512 MB, 1 CPU (the limits given to docker run), up for less than an hour
  case $PROCLINE in *"mem=524288 cpus=1 swap=0 "*"online=0 "*) ;; *) fail "/proc does not show this server's own memory and CPUs: $PROCLINE" ;; esac
  _up=$(printf '%s\n' "$PROCLINE" | sed -n 's/.* up=\([0-9]*\) .*/\1/p')
  [ "${_up:-99999}" -lt 3600 ] || fail "/proc/uptime shows the host's uptime: $PROCLINE"
else
  fail "/proc check did not answer"
fi

# ---------------------------------------------------------------- SSH (dropbear) with a key
log "ssh"
# The key was put in place by provision; with AUTO_SSH=1, SSH is already running
if [ "${AUTO_SSH:-0}" = 1 ]; then send 'echo SSH-STEP-END'; else send 'ashikavm ssh on 2222; echo SSH-STEP-END'; fi
if wait_for 'SSH-STEP-END' 600 && grep -q 'SSH is running' "$OUT"; then
  IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")
  sleep 2
  if ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -i "$WORK/key" -p 2222 "root@$IP" 'echo SSH-OK-$(id -u)' 2>&1 | grep -q 'SSH-OK-0'; then R[ssh]=ok; else R[ssh]=FAIL; fail "ssh login failed"; fi
  # the root password from the panel works for SSH too
  if command -v sshpass >/dev/null 2>&1; then
    if sshpass -p "$ROOT_PASS" ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o PubkeyAuthentication=no -o PreferredAuthentications=password -p 2222 "root@$IP" 'echo SSH-PW-$(id -u)' 2>&1 | grep -q 'SSH-PW-0'; then R[ssh]="${R[ssh]}+pw"; else R[ssh]=FAIL; fail "ssh password login failed"; fi
  fi
elif grep -q 'Cannot install automatically\|Could not install dropbear' "$OUT"; then
  R[ssh]="no dropbear"
else
  R[ssh]=FAIL; fail "ssh did not start"
fi

# ---------------------------------------------------------------- set-user-ID programs (sudo for users made with adduser)
log "sudo / su"
send 'p=$(readlink -f "$(command -v su)" 2>/dev/null); [ -n "$p" ] && [ -u "$p" ] && echo SUID-OK || echo "SUID-MISSING $p"; if command -v sudo >/dev/null && command -v useradd >/dev/null && command -v chpasswd >/dev/null; then useradd -m avmuser 2>/dev/null; echo "avmuser:Ci-pass-123" | chpasswd; getent group sudo >/dev/null || getent group wheel >/dev/null || groupadd wheel; usermod -aG sudo avmuser 2>/dev/null || usermod -aG wheel avmuser 2>/dev/null; printf "%%sudo ALL=(ALL:ALL) NOPASSWD: ALL\n%%wheel ALL=(ALL:ALL) NOPASSWD: ALL\n" >/etc/sudoers.d/avm-ci; chmod 440 /etc/sudoers.d/avm-ci; echo "SUDO-AS-USER=$(su avmuser -c "sudo -n id -u" 2>&1 | tr "\n" " ")END"; else echo "SUDO-AS-USER=skip END"; fi; echo SUID-END'
if wait_for 'SUID-END' 120; then
  grep -q 'SUID-OK\|SUID-MISSING $' "$OUT" || fail "su lost its set-user-ID bit: $(grep -m1 SUID-MISSING "$OUT")"
  # The group (sudo or wheel) is allowed by a rule of its own, since distributions differ in what they allow
  # by default; what is checked is that the group is seen and sudo really runs as root. Ends in "0", with none of
  # the warnings this was about. Skipped: Plamo (its su refuses on its own; not offered on the panel).
  SUDOLINE=$(grep -m1 SUDO-AS-USER "$OUT" | tr -d '\r')
  case $DISTRO in
    plamo) ;;
    *)
      case $SUDOLINE in *"SUDO-AS-USER=skip END"* | *" 0 END"* | *"=0 END"*) ;; *) fail "sudo does not work for a user in the sudo/wheel group: $SUDOLINE" ;; esac
      case $SUDOLINE in *"audit message"* | *"unable to resolve"* | *"no new privileges"* | *"not in the sudoers"*) fail "sudo warned: $SUDOLINE" ;; esac
      ;;
  esac
else
  fail "sudo check did not answer"
fi

# ---------------------------------------------------------------- backup without stopping
log "live backup"
send 'ashikavm backup ci-live; echo "LIVE-RC=$?"'
if wait_for 'LIVE-RC=' 600 && grep -q 'LIVE-RC=0' "$OUT" && compgen -G "$DATA/backups/ci-live.tar.*" >/dev/null; then
  R[live]="ok ($(du -h "$DATA"/backups/ci-live.tar.* | cut -f1))"
  # it did not restart: still the first boot
  [ "$(grep -c 'AshikaVM is ready' "$OUT")" -eq 1 ] || fail "the live backup restarted the guest"
else
  fail "live backup"
fi

# ---------------------------------------------------------------- backup with a stop (restarts the guest by itself)
log "backup --stop"
send 'ashikavm backup --stop ci-test'
if wait_for 'AshikaVM is ready' 600 2 && compgen -G "$DATA/backups/ci-test.tar.*" >/dev/null; then
  R[backup]="ok ($(du -h "$DATA"/backups/ci-test.tar.* | cut -f1)), live ${R[live]:-FAIL}"
else
  R[backup]=FAIL; fail "backup"
  echo "--- processes while waiting for the backup ---"; docker top "$NAME" -o pid,ppid,stat,wchan:24,etime,args
  echo "--- ashikavm.log ---"; cat "$DATA/rootfs/var/log/ashikavm/ashikavm.log" 2>/dev/null
fi
send 'echo "AFTER-BACKUP=$(systemctl is-active avmtest)"'
if ! { wait_for 'AFTER-BACKUP=' 30 && grep -q 'AFTER-BACKUP=active' "$OUT"; }; then
  fail "enabled service did not come back after the backup restart"
  send 'systemctl status avmtest; echo "--- unit log"; tail -n 20 /var/log/ashikavm/avmtest.service.log; ls -la /run/ashikavm; echo DIAG2-END'
  wait_for 'DIAG2-END' 30
fi

# ---------------------------------------------------------------- clean stop (^C from the panel)
log "stop"
if stop_container && grep -q 'Stopping services' "$OUT"; then R[stop]=ok; else R[stop]=FAIL; fail "clean stop"; fi

# ---------------------------------------------------------------- second start (no download) + enabled service
log "second start"
t0=$(date +%s)
start
if wait_for 'AshikaVM is ready' 120; then
  R[restart]="$(($(date +%s) - t0)) s"
  send 'echo "BOOT-SVC=$(systemctl is-active avmtest)"'
  wait_for 'BOOT-SVC=' 30 && grep -q 'BOOT-SVC=active' "$OUT" || fail "enabled service was not started at boot"
else
  R[restart]=FAIL; fail "second start"
fi
stop_container
docker rm -f "$NAME" >/dev/null 2>&1

# the panel walks the server folder (disk usage, backups): a folder it cannot open counts as "over the limit"
LOCKED=$(find "$DATA" -xdev -type d ! -perm -u=rx 2>/dev/null | head -n 5)
[ -z "$LOCKED" ] || fail "folders the panel cannot read: $LOCKED"

# the line just before the help hint is the OS name (PRETTY_NAME)
OSNAME=$(sed 's/\x1b\[[0-9;]*m//g' "$WORK/out.1" | grep -m1 -B1 'Help: ashikavm help' | head -n 1 | sed 's/^\[AshikaVM\] //')
echo "| $DISTRO | $LXC_ARCH | ${OSNAME:-?} | ${R[install]:-} | ${R[restart]:-} | ${R[mem]:-} | ${R[cpu]:-} | ${R[procs]:-} | ${R[pkg]:-} | ${R[systemctl]:-} | ${R[ssh]:-} | ${R[backup]:-} | ${R[stop]:-} | ${R[prov]:-} |" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"

if [ ${#FAILS[@]} -gt 0 ]; then
  printf '\nFAILED:\n'; printf ' - %s\n' "${FAILS[@]}"
  for f in "$WORK"/out.*; do
    echo "--- console output: $f ---"
    sed 's/\x1b\[[0-9;]*m//g' "$f" | tail -n 150
  done
  exit 1
fi
echo "all checks passed"
