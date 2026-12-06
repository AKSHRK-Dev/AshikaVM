#!/usr/bin/env bash
# AshikaVM desktop test: the panel's "GUI on" purchase (AVM_GUI=1) for one distribution.
#
#   tests/gui.sh IMAGE DISTRO
#
# Same restrictions as tests/smoke.sh (not root, no capabilities, read-only image), 1 GB memory.
# Checks that provision installs Xfce + VNC by itself, that the VNC port answers with the password from
# the panel, and that the desktop (window manager, panel, desktop) is really running.
set -uo pipefail

IMAGE=$1
DISTRO=$2
WORK=$(mktemp -d)
DATA=$WORK/data
mkdir -p "$DATA"
chmod 777 "$DATA"
NAME=avm-gui-$DISTRO-$$
OUT=$WORK/out
FAILS=()
fail() { FAILS+=("$1"); printf '::error::%s: %s\n' "$DISTRO" "$1"; }

# VNC password "ci-vnc1", in the form of "vncpasswd -f" (DES with the fixed VNC key)
VNC_PASS=ci-vnc1
VNC_HEX=$(printf '%s\0' "$VNC_PASS" | head -c 8 | openssl enc -des-ecb -nopad -K e84ad660c4721ae0 -provider legacy -provider default | od -An -tx1 | tr -d ' \n')
[ ${#VNC_HEX} = 16 ] || { echo "could not make the VNC password"; exit 1; }

docker run --name "$NAME" -d \
  --user 1000:1000 --cap-drop ALL --security-opt no-new-privileges --read-only \
  --tmpfs /tmp:rw,exec,nosuid,nodev,size=256m --pids-limit 512 \
  --memory 1g --memory-swap 1g --cpus 2 \
  -e OS_DISTRO="$DISTRO" -e OS_RELEASE=auto -e SERVER_PORT=2222 -e SERVER_PORTS=2222,5901 -e AVM_LANG=en -e HOME=/home/container \
  -e AVM_GUI=1 -e AVM_VNC_PASSWD_HEX="$VNC_HEX" \
  -v "$DATA:/home/container" \
  --entrypoint "" "$IMAGE" /bin/sh -c 'sleep 100000 | /opt/ashikavm/bin/ashikavm-start' >/dev/null

i=0
while [ $i -lt 1500 ]; do
  docker logs "$NAME" >"$OUT" 2>&1
  grep -q 'The desktop is running\|Could not install the desktop' "$OUT" && break
  docker inspect -f '{{.State.Running}}' "$NAME" 2>/dev/null | grep -q true || break
  sleep 5
  i=$((i + 5))
done
sed 's/\x1b\[[0-9;]*m//g' "$OUT" | grep '\[AshikaVM\]'
grep -q 'The desktop is running' "$OUT" || fail "the desktop was not installed and started (${i}s)"

IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")
# give the session time to come up (proot is slow at starting programs)
sleep 60
if ! python3 - "$IP" "$VNC_PASS" <<'EOF'
import socket, subprocess, sys
ip, pw = sys.argv[1], sys.argv[2].encode()[:8].ljust(8, b'\0')
key = bytes(int('{:08b}'.format(b)[::-1], 2) for b in pw)
s = socket.create_connection((ip, 5901), 10)
def rx(n):
    b = b''
    while len(b) < n:
        c = s.recv(n - len(b))
        if not c: sys.exit('closed')
        b += c
    return b
rx(12); s.sendall(b'RFB 003.008\n'); n = rx(1)[0]
assert 2 in rx(n), 'no VNC password auth'
s.sendall(b'\x02')
r = subprocess.run(['openssl', 'enc', '-des-ecb', '-nopad', '-K', key.hex(), '-provider', 'legacy', '-provider', 'default'], input=rx(16), capture_output=True, check=True).stdout
s.sendall(r)
sys.exit(0 if rx(4) == b'\0\0\0\0' else 'wrong password')
EOF
then
  fail "VNC did not accept the password from the panel"
fi

PROCS=$(docker top "$NAME" -o args 2>/dev/null)
for p in xfwm4 xfce4-panel xfdesktop; do
  grep -q "$p" <<<"$PROCS" || fail "$p is not running"
done
grep -q 'Error sending credentials\|Refusing to initialize GTK' "$DATA/rootfs/var/log/ashikavm/ashikavm-desktop.service.log" 2>/dev/null &&
  fail "the desktop session hit the pretend-root problems"
MEM=$(docker stats --no-stream --format '{{.MemUsage}}' "$NAME" | cut -d/ -f1 | xargs)
USERLINE=$(grep -o 'user [a-z_][a-z0-9_-]*)' "$DATA/rootfs/etc/systemd/system/ashikavm-desktop.service" 2>/dev/null)
echo "| $DISTRO | desktop ${USERLINE:-?} | memory $MEM | ${#FAILS[@]} problem(s) |" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"

if [ ${#FAILS[@]} -gt 0 ]; then
  printf '\nFAILED:\n'; printf ' - %s\n' "${FAILS[@]}"
  echo "--- processes"; echo "$PROCS" | cut -c1-160
  echo "--- provision.log"; tail -n 40 "$DATA/rootfs/var/log/ashikavm/provision.log" 2>/dev/null
  echo "--- desktop log"; tail -n 40 "$DATA/rootfs/var/log/ashikavm/ashikavm-desktop.service.log" 2>/dev/null
fi
docker rm -f "$NAME" >/dev/null 2>&1
[ ${#FAILS[@]} -eq 0 ] && echo "all checks passed"
[ ${#FAILS[@]} -eq 0 ]
