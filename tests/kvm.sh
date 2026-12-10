#!/usr/bin/env bash
# KVM mode end-to-end test, with the ASHIKA panel's restrictions (not root, no capabilities,
# no-new-privileges, read-only image, /tmp as a small tmpfs) plus /dev/kvm.
#   tests/kvm.sh IMAGE DISTRO [RELEASE]
# Checks: install from the cloud image, console ready, SSH with the panel's key and password hash,
# CPU / memory / disk as the plan, a forwarded extra port, VNC, the agent (panel SSH keys),
# a live backup, a clean stop from the panel (SIGINT), a second start, restore, speed numbers.
set -euo pipefail

IMG=$1
DISTRO=$2
RELEASE=${3:-auto}
NAME=avm-kvm-$DISTRO
P1=7001 P2=7002 P3=7003
MEM=2048 CPUS=2

work=$(mktemp -d)
data=$work/data
mkdir -p "$data"
ssh-keygen -q -t ed25519 -N '' -f "$work/key"
ssh-keygen -q -t ed25519 -N '' -f "$work/key2"
HASH=$(openssl passwd -6 'Test-pass-1')
# "vncpasswd -f" form of "vnc12345" (DES with VNC's fixed key)
VNCHEX=$(printf 'vnc12345' | openssl enc -des-ecb -nopad -K e84ad660c4721ae0 -provider legacy -provider default 2>/dev/null | od -An -tx1 | tr -d ' \n')

# the same measurements run in the proot mode (tests/speed-proot.sh)
SPEED_EXEC='start=$(date +%s%N); i=0; while [ $i -lt 1000 ]; do /bin/true; i=$((i+1)); done; echo $(( ($(date +%s%N)-start)/1000000 ))'
SPEED_TAR='start=$(date +%s%N); find /usr -type f 2>/dev/null | wc -l >/dev/null; echo $(( ($(date +%s%N)-start)/1000000 ))'

ssh_g() { ssh -i "${KEY:-$work/key}" -p "$P1" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -o BatchMode=yes -o LogLevel=ERROR root@127.0.0.1 "$@"; }
fail() { echo "FAIL: $*"; docker logs --tail 200 "$NAME" 2>&1 | tail -n 200; exit 1; }
note() { echo "== $*"; }

cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || :; }
trap cleanup EXIT

run_container() {
  docker run -d --name "$NAME" -t -i \
    --user "$(id -u):$(id -g)" --group-add "$(stat -c %g /dev/kvm)" --device /dev/kvm \
    --cap-drop ALL --security-opt no-new-privileges --read-only \
    --tmpfs /tmp:rw,exec,nosuid,nodev,size=256m,mode=1777 \
    -m "${MEM}m" --memory-swap "${MEM}m" --cpus "$CPUS" --pids-limit 512 \
    -v "$data:/home/container" -w /home/container --hostname "test-$DISTRO" \
    -e OS_DISTRO="$DISTRO" -e OS_RELEASE="$RELEASE" -e AVM_LANG=en \
    -e SERVER_PORT=$P1 -e SERVER_PORTS=$P1,$P2,$P3 -e SERVER_MEMORY=$MEM \
    -e AVM_SSH_KEYS="$(cat "$work/key.pub")" -e AVM_ROOT_PASSWORD_HASH="$HASH" -e AVM_VNC_PASSWD_HEX="$VNCHEX" \
    -e AVM_DISK_SIZE=12G \
    -p $P1:$P1 -p $P2:$P2 -p $P3:$P3 -p $P3:$P3/udp \
    --entrypoint "" "$IMG" /bin/sh -c /opt/ashikavm/bin/ashikavm-start >/dev/null
}

wait_log() { # wait_log TEXT SECONDS
  local i=0
  until docker logs "$NAME" 2>&1 | grep -c "$1" >/dev/null; do
    [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = true ] || fail "container stopped while waiting for: $1"
    i=$((i + 1)); [ $i -lt "$2" ] || fail "timeout waiting for: $1"
    sleep 1
  done
}

wait_ssh() { # wait_ssh SECONDS
  local i=0
  until ssh_g true 2>/dev/null; do
    [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = true ] || fail "container stopped while waiting for SSH"
    i=$((i + 2)); [ $i -lt "$1" ] || fail "timeout waiting for SSH"
    sleep 2
  done
}

note "first start: $DISTRO $RELEASE"
t0=$(date +%s)
run_container
wait_log "AshikaVM is ready" 1500
t1=$(date +%s)
wait_ssh 600
t2=$(date +%s)
note "install ${t1}-${t0}=$((t1 - t0))s, boot to SSH $((t2 - t1))s"
OS=$(ssh_g '. /etc/os-release; echo "$PRETTY_NAME"')
note "OS: $OS"

# cloud-init finishes its first boot (packages, the agent)
ssh_g 'command -v cloud-init >/dev/null && cloud-init status --wait >/dev/null 2>&1; true'
ssh_g 'test -x /usr/local/bin/ashikavm && test -x /usr/local/sbin/ashikavm-agent' || fail "AshikaVM agent not installed in the guest"

note "resources"
GCPU=$(ssh_g nproc)
GMEM=$(ssh_g "awk '/MemTotal/ {print int(\$2/1024)}' /proc/meminfo")
GDISK=$(ssh_g "df -Pk / | awk 'NR==2 { print int(\$2/1048576 + 0.5) }'")
note "guest: $GCPU CPUs, $GMEM MB, / ${GDISK}G"
[ "$GCPU" = "$CPUS" ] || fail "guest has $GCPU CPUs, expected $CPUS"
[ "$GMEM" -gt 1400 ] && [ "$GMEM" -lt "$MEM" ] || fail "guest memory $GMEM MB"
[ "$GDISK" -ge 10 ] || fail "root file system ${GDISK}G (expected the disk grown to about 12G)"
ssh_g 'grep -q "^flags.*\(vmx\|svm\|hypervisor\)" /proc/cpuinfo' || :

note "password from the panel"
[ "$(ssh_g "getent shadow root | cut -d: -f2")" = "$HASH" ] || fail "root password hash not applied"

note "extra port forwarded ($P3)"
ssh_g "cd /tmp && echo avm-port-ok > index.html && (nohup python3 -m http.server $P3 >/dev/null 2>&1 &) ; sleep 2"
curl -fsS --max-time 10 "http://127.0.0.1:$P3/index.html" | grep -c avm-port-ok >/dev/null || fail "port $P3 not forwarded"

note "VNC ($P2)"
banner=$(timeout 5 bash -c "exec 3<>/dev/tcp/127.0.0.1/$P2; head -c 12 <&3" || true)
[[ $banner == RFB* ]] || fail "VNC did not answer ($banner)"

note "ashikavm command inside"
ssh_g ashikavm status | tee "$work/status.txt"
grep -q "KVM" "$work/status.txt" || fail "ashikavm status"

note "panel SSH keys through the agent"
: >"$data/.ashikavm/authorized_keys.get"
for _ in $(seq 30); do [ -f "$data/.ashikavm/authorized_keys.get" ] || break; sleep 1; done
if ! grep -qF "$(cut -d' ' -f2 "$work/key.pub")" "$data/.ashikavm/authorized_keys" 2>/dev/null; then
  ssh_g 'systemctl status ashikavm-agent --no-pager -l; journalctl -u ashikavm-agent --no-pager | tail -n 30; ls -l /dev/virtio-ports; cat /var/log/ashikavm-firstboot.log; ls -l /etc/systemd/system/ashikavm-agent.service; ps ax | grep -i ashikavm' || :
  fail "panel copy of authorized_keys"
fi
cat "$work/key.pub" "$work/key2.pub" >"$data/.ashikavm/authorized_keys.set"
for _ in $(seq 30); do [ -f "$data/.ashikavm/authorized_keys.set" ] || break; sleep 1; done
KEY=$work/key2 ssh_g true || fail "key set from the panel does not work"

note "console size reaches the guest"
curl -fsS --unix-socket /var/run/docker.sock -X POST "http://localhost/containers/$NAME/resize?h=41&w=133" >/dev/null || fail "docker resize"
sz=""
for _ in $(seq 10); do sz=$(ssh_g "stty -F /dev/ttyS0 size 2>/dev/null || stty -F /dev/ttyAMA0 size"); [ "$sz" = "41 133" ] && break; sleep 1; done
[ "$sz" = "41 133" ] || fail "guest console size is '$sz', expected '41 133'"

note "speed"
CPU_T=$(ssh_g 'start=$(date +%s%N); i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done; echo $(( ($(date +%s%N)-start)/1000000 ))')
FILES_T=$(ssh_g 'rm -rf /root/f; mkdir /root/f; start=$(date +%s%N); i=0; while [ $i -lt 3000 ]; do echo $i > /root/f/$i; i=$((i+1)); done; sync; echo $(( ($(date +%s%N)-start)/1000000 ))')
DD=$(ssh_g 'dd if=/dev/zero of=/root/dd.bin bs=1M count=512 oflag=direct 2>&1 | tail -1; rm -f /root/dd.bin')
EXEC_T=$(ssh_g "$SPEED_EXEC")
TAR_T=$(ssh_g "$SPEED_TAR")
note "shell loop ${CPU_T}ms, 3000 files ${FILES_T}ms, 1000 programs ${EXEC_T}ms, walk /usr ${TAR_T}ms, dd: $DD"

note "live backup"
ssh_g 'echo before-backup > /root/marker; sync'
ssh_g ashikavm backup b1 | tee "$work/backup.txt"
grep -q "Done" "$work/backup.txt" || fail "live backup"
[ -s "$data/backups/b1.qcow2" ] || fail "no backup file"
docker exec "$NAME" qemu-img check -q "/home/container/backups/b1.qcow2" || fail "backup image is broken"
ssh_g 'echo after-backup > /root/marker; sync'

note "idle"
sleep 20
STATS=$(docker stats --no-stream --format '{{.MemUsage}} {{.CPUPerc}}' "$NAME")
note "idle: $STATS"

note "stop from the panel (SIGINT)"
s0=$(date +%s)
docker kill -s INT "$NAME" >/dev/null
for _ in $(seq 40); do [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = true ] || break; sleep 1; done
[ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = false ] || fail "did not stop within 40s"
STOP_T=$(($(date +%s) - s0))
docker logs "$NAME" 2>&1 | grep -c "Stopped" >/dev/null || fail "no clean stop"
note "stopped in ${STOP_T}s"

note "second start"
s0=$(date +%s)
docker start "$NAME" >/dev/null
wait_ssh 300
BOOT2=$(($(date +%s) - s0))
[ "$(ssh_g cat /root/marker)" = after-backup ] || fail "data lost across a restart"
note "second start to SSH: ${BOOT2}s"

note "restore (asked inside)"
printf 'yes\n' | ssh_g ashikavm restore b1 || :
sleep 5
wait_ssh 300
[ "$(ssh_g cat /root/marker)" = before-backup ] || fail "restore did not bring the backup back"
compgen -G "$data/backups/before-restore-*" >/dev/null || fail "the disk before restore was not kept"

docker kill -s INT "$NAME" >/dev/null
for _ in $(seq 40); do [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = true ] || break; sleep 1; done

echo "| $DISTRO | $RELEASE | $OS | $((t1 - t0))s | $((t2 - t1))s | ${BOOT2}s | ${GCPU} CPU / ${GMEM} MB / ${GDISK}G | $STATS | ${CPU_T}ms | ${FILES_T}ms | ${EXEC_T}ms | ${TAR_T}ms | ${DD##*, } | ${STOP_T}s | ok |" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
note "PASS $DISTRO $RELEASE"
