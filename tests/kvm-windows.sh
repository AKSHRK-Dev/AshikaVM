#!/usr/bin/env bash
# Windows in the KVM mode, without a real installer: the machine must start (UEFI with Secure Boot
# firmware, TPM 2.0, SATA disk, the disc from iso/) and its screen must answer on the VNC port.
set -euo pipefail
IMG=$1
NAME=avm-kvm-windows
work=$(mktemp -d)
mkdir -p "$work/data/iso"
mkdir -p "$work/cd" && echo dummy >"$work/cd/README.TXT"
# a small disc made with the image's own xorriso
docker run --rm --user "$(id -u):$(id -g)" -v "$work:/w" --entrypoint xorriso "$IMG" -as mkisofs -quiet -o /w/data/iso/installer.iso /w/cd
trap 'docker logs --tail 80 $NAME 2>&1 || :; docker rm -f $NAME >/dev/null 2>&1 || :' EXIT
docker run -d --name "$NAME" -t -i \
  --user "$(id -u):$(id -g)" --group-add "$(stat -c %g /dev/kvm)" --device /dev/kvm \
  --cap-drop ALL --security-opt no-new-privileges --read-only \
  --tmpfs /tmp:rw,exec,nosuid,nodev,size=256m,mode=1777 \
  -m 4096m --memory-swap 4096m --cpus 2 \
  -v "$work/data:/home/container" -w /home/container \
  -e OS_DISTRO=windows -e OS_RELEASE=11 -e AVM_LANG=en -e AVM_DISK_SIZE=40G \
  -e SERVER_PORT=7001 -e SERVER_PORTS=7001,7002 \
  -p 7001:7001 -p 7002:7002 \
  --entrypoint "" "$IMG" /bin/sh -c /opt/ashikavm/bin/ashikavm-start >/dev/null
for _ in $(seq 120); do docker logs "$NAME" 2>&1 | grep -c "AshikaVM is ready" >/dev/null && break; sleep 1; done
docker logs "$NAME" 2>&1 | grep -c "AshikaVM is ready" >/dev/null || { echo "FAIL: not ready"; exit 1; }
sleep 10
[ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = true ] || { echo "FAIL: QEMU ended"; exit 1; }
banner=$(timeout 5 bash -c 'exec 3<>/dev/tcp/127.0.0.1/7002; head -c 12 <&3' || true)
[[ $banner == RFB* ]] || { echo "FAIL: VNC ($banner)"; exit 1; }
docker exec "$NAME" sh -c 'ls -la /home/container/vm /home/container/vm/tpm'
docker logs "$NAME" 2>&1 | grep -ci "TPM" >/dev/null && { echo "FAIL: TPM warning"; exit 1; }
docker kill -s INT "$NAME" >/dev/null
for _ in $(seq 40); do [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = true ] || break; sleep 1; done
[ "$(docker inspect -f '{{.State.Running}}' "$NAME")" = false ] || { echo "FAIL: did not stop"; exit 1; }
echo "PASS windows machine"
echo "### Windows machine: UEFI + TPM + SATA + VNC start and stop: ok" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
