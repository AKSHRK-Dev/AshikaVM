#!/usr/bin/env bash
# The KVM test's speed numbers, measured in the proot mode (same limits), to compare.
set -uo pipefail
IMG=$1 DISTRO=$2 RELEASE=${3:-auto}
NAME=avm-speed
work=$(mktemp -d)
mkdir -p "$work/data"
mkfifo "$work/in"
docker run --name "$NAME" -i --user "$(id -u):$(id -g)" \
  --cap-drop ALL --security-opt no-new-privileges --read-only \
  --tmpfs /tmp:rw,exec,nosuid,nodev,size=256m,mode=1777 \
  -m 2048m --memory-swap 2048m --cpus 2 -v "$work/data:/home/container" \
  -e OS_DISTRO="$DISTRO" -e OS_RELEASE="$RELEASE" -e AVM_LANG=en -e HOME=/home/container \
  --entrypoint "" "$IMG" /bin/sh -c /opt/ashikavm/bin/ashikavm-start <"$work/in" >"$work/out" 2>&1 &
exec 9>"$work/in"
for _ in $(seq 600); do grep -q "AshikaVM is ready" "$work/out" && break; sleep 1; done
sleep 3
printf '%s\n' 'start=$(date +%s%N); i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done; echo CPU_T=$(( ($(date +%s%N)-start)/1000000 ))' >&9
printf '%s\n' 'rm -rf /root/f; mkdir /root/f; start=$(date +%s%N); i=0; while [ $i -lt 3000 ]; do echo $i > /root/f/$i; i=$((i+1)); done; sync; echo FILES_T=$(( ($(date +%s%N)-start)/1000000 ))' >&9
printf '%s\n' 'start=$(date +%s%N); i=0; while [ $i -lt 1000 ]; do /bin/true; i=$((i+1)); done; echo EXEC_T=$(( ($(date +%s%N)-start)/1000000 ))' >&9
printf '%s\n' 'start=$(date +%s%N); find /usr -type f 2>/dev/null | wc -l >/dev/null; echo TAR_T=$(( ($(date +%s%N)-start)/1000000 ))' >&9
for _ in $(seq 600); do grep -q "TAR_T=[0-9]" "$work/out" && break; sleep 1; done
CPU_T=$(sed -n 's/^CPU_T=\([0-9]*\).*/\1/p' "$work/out" | tail -1)
FILES_T=$(sed -n 's/^FILES_T=\([0-9]*\).*/\1/p' "$work/out" | tail -1)
EXEC_T=$(sed -n 's/^EXEC_T=\([0-9]*\).*/\1/p' "$work/out" | tail -1)
TAR_T=$(sed -n 's/^TAR_T=\([0-9]*\).*/\1/p' "$work/out" | tail -1)
docker rm -f "$NAME" >/dev/null 2>&1
echo "proot: shell loop ${CPU_T:-?}ms, 3000 files ${FILES_T:-?}ms, 1000 programs ${EXEC_T:-?}ms, walk /usr ${TAR_T:-?}ms"
echo "### proot ($DISTRO $RELEASE, same limits): shell loop ${CPU_T:-?}ms, 3000 files ${FILES_T:-?}ms, 1000 programs ${EXEC_T:-?}ms, walk /usr ${TAR_T:-?}ms" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
[ -n "$CPU_T" ] && [ -n "$FILES_T" ]
