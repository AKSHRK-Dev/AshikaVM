# AshikaVM: /proc as the server sees it (like LXCFS).
#
# The guest reads the host's /proc: top, free, uptime and htop would show the whole machine's memory, CPUs,
# uptime and load. Instead, files made from this container's own limits and usage (cgroup v2) are put over
# /proc/meminfo, /proc/stat, /proc/uptime, /proc/loadavg, /proc/cpuinfo and /sys/devices/system/cpu/online
# (proot binds, see in_guest). They are rewritten every few seconds by a small loop out here, outside proot.
# Without cgroup v2, nothing is replaced.
#
#   memory   MemTotal = memory.max; used, cache, available from memory.current and memory.stat;
#            swap from memory.swap.max (0 on the panel, where swap is off)
#   CPUs     as many as the CPU limit (cpu.max, rounded up); usage from cpu.stat, idle = the rest of the time
#   uptime   since this container started; load = runnable processes here, averaged like the kernel does

PROC_DIR=
PROC_BINDS=
PROC_LOOP=
PROC_EVERY=3 # the load average factors in procfs_update assume 3

CG_ROOT=${ASHIKAVM_CGROUP:-/sys/fs/cgroup}
cg() { cat "$CG_ROOT/$1" 2>/dev/null; }

procfs_prepare() {
  [ -r "$CG_ROOT/memory.max" ] && [ -r "$CG_ROOT/cpu.stat" ] || return 0
  _tmp=${ASHIKAVM_PROC_TMP:-/tmp/ashikavm-proc}
  if mkdir -p "$_tmp" 2>/dev/null && [ -w "$_tmp" ]; then
    PROC_DIR=$_tmp
  else
    PROC_DIR=$AVM_STATE/proc
    mkdir -p "$PROC_DIR" || return 0
  fi

  _host_cpus=$(grep -c '^processor' /proc/cpuinfo 2>/dev/null)
  [ "${_host_cpus:-0}" -gt 0 ] || _host_cpus=1
  # (split on purpose (numbers only))
  # shellcheck disable=SC2046
  set -- $(cg cpu.max)
  if [ "${1:-max}" = max ] || [ "${2:-0}" -le 0 ]; then
    PROC_CPUS=$_host_cpus
  else
    PROC_CPUS=$((($1 + $2 - 1) / $2))
    [ "$PROC_CPUS" -ge 1 ] || PROC_CPUS=1
    [ "$PROC_CPUS" -le "$_host_cpus" ] || PROC_CPUS=$_host_cpus
  fi
  # this container's start, in clock ticks after the host's boot (field 22 of /proc/1/stat, after the name)
  PROC_START=$(sed 's/.*) //' /proc/1/stat 2>/dev/null | awk '{ print $20 }')
  [ -n "$PROC_START" ] || PROC_START=0

  awk -v n="$PROC_CPUS" '/^processor/ { c++ } c > n { exit } { if (/^processor/) print "processor\t: " c - 1; else print }' \
    /proc/cpuinfo >"$PROC_DIR/cpuinfo"
  if [ "$PROC_CPUS" -gt 1 ]; then echo "0-$((PROC_CPUS - 1))" >"$PROC_DIR/online"; else echo 0 >"$PROC_DIR/online"; fi

  PROC_L1=0 PROC_L5=0 PROC_L15=0
  procfs_update || { PROC_DIR=; return 0; }
  # (used by in_guest (bin/ashikavm-start))
  # shellcheck disable=SC2034
  PROC_BINDS="-b $PROC_DIR/meminfo:/proc/meminfo -b $PROC_DIR/stat:/proc/stat -b $PROC_DIR/uptime:/proc/uptime -b $PROC_DIR/loadavg:/proc/loadavg -b $PROC_DIR/cpuinfo:/proc/cpuinfo -b $PROC_DIR/online:/sys/devices/system/cpu/online"

  # The loop ends by itself when this script ends ($$ is this script, also inside the loop).
  _me=$$
  (
    trap - TERM INT HUP USR1
    while kill -0 "$_me" 2>/dev/null; do
      sleep "$PROC_EVERY"
      procfs_update
    done
  ) </dev/null >/dev/null 2>&1 &
  PROC_LOOP=$!
}

procfs_stop() {
  [ -n "$PROC_LOOP" ] && kill "$PROC_LOOP" 2>/dev/null
  PROC_LOOP=
}

# Write a file in one step (readers never see half a file).
put() { cat >"$PROC_DIR/$1.new" && mv -f "$PROC_DIR/$1.new" "$PROC_DIR/$1"; }

procfs_update() {
  _hostup=$(awk '{ print $1 }' /proc/uptime)
  _up=$(awk -v h="$_hostup" -v s="$PROC_START" 'BEGIN { u = h - s / 100; if (u < 0) u = 0; printf "%.2f", u }')
  # processes here: runnable now, all, and the highest pid. The state is the field after the name (which may
  # hold spaces). This counting itself (cat and awk, children of the same shell) is left out.
  # (split on purpose (numbers only))
  # shellcheck disable=SC2046
  set -- $(cat /proc/[0-9]*/stat 2>/dev/null | awk '
    BEGIN { getline me < "/proc/self/stat"; sub(/.*\) /, "", me); split(me, f, " "); us = f[2] }
    { pid = $1 + 0; sub(/.*\) /, ""); if ($2 == us) next; n++; if ($1 == "R") r++; if (pid > last) last = pid }
    END { print r + 0, n + 0, last + 0 }')
  _run=${1:-0} _all=${2:-0} _last=${3:-1}

  # CPU time used (microseconds)
  _usage=$(awk '$1 == "usage_usec" { u = $2 } $1 == "user_usec" { us = $2 } $1 == "system_usec" { sy = $2 } END { print u + 0, us + 0, sy + 0 }' "$CG_ROOT/cpu.stat")

  printf '%s\n' "$_usage" | awk -v up="$_up" -v n="$PROC_CPUS" '{
      idle = up * n - $1 / 1000000; if (idle < 0) idle = 0
      printf "%s %.2f\n", up, idle }' | put uptime || return 1

  # load average: the kernel's formula, sampled every 3 seconds (PROC_EVERY). The factors are
  # exp(-3/60), exp(-3/300), exp(-3/900), written out because BusyBox awk may lack exp().
  # (split on purpose (numbers only))
  # shellcheck disable=SC2046
  set -- $(awk -v a="$PROC_L1" -v b="$PROC_L5" -v c="$PROC_L15" -v r="$_run" 'BEGIN {
      e1 = 0.951229; e5 = 0.990050; e15 = 0.996672
      printf "%.5f %.5f %.5f", a * e1 + r * (1 - e1), b * e5 + r * (1 - e5), c * e15 + r * (1 - e15) }')
  PROC_L1=$1 PROC_L5=$2 PROC_L15=$3
  printf '%.2f %.2f %.2f %s/%s %s\n' "$PROC_L1" "$PROC_L5" "$PROC_L15" "$_run" "$_all" "$_last" | put loadavg || return 1

  # /proc/stat: CPU lines from this container's usage (USER_HZ = 100), the rest from the host
  _now=$(date +%s)
  printf '%s\n' "$_usage" | awk -v up="$_up" -v n="$PROC_CPUS" -v run="$_run" -v boot="$_now" '
    NR == 1 { us = int($2 / 10000); sy = int($3 / 10000); id = int(up * n * 100) - us - sy; if (id < 0) id = 0; next }
    /^cpu/ { next }
    /^btime/ { next }
    /^procs_running/ { next }
    { rest = rest $0 "\n" }
    END {
      printf "cpu  %d 0 %d %d 0 0 0 0 0 0\n", us, sy, id
      for (i = 0; i < n; i++) printf "cpu%d %d 0 %d %d 0 0 0 0 0 0\n", i, us / n, sy / n, id / n
      printf "%s", rest
      printf "btime %d\nprocs_running %d\n", boot - up, run
    }' - /proc/stat | put stat || return 1

  # /proc/meminfo
  {
    echo "@max $(cg memory.max)"
    echo "@cur $(cg memory.current)"
    echo "@swapmax $(cg memory.swap.max)"
    echo "@swapcur $(cg memory.swap.current)"
    cg memory.stat | sed 's/^/@stat /'
    cat /proc/meminfo
  } | awk '
    $1 == "@max" { max = $2; next }
    $1 == "@cur" { cur = $2 / 1024; next }
    $1 == "@swapmax" { swapmax = $2; next }
    $1 == "@swapcur" { swapcur = $2 / 1024; next }
    $1 == "@stat" { st[$2] = $3 / 1024; next }
    {
      key = $1; sub(/:$/, "", key)
      if (key == "MemTotal") {
        total = (max ~ /^[0-9]+$/) ? max / 1024 : $2
        if (total > $2) total = $2
      }
      order[++lines] = key; host[key] = $2; unit[key] = $3
    }
    END {
      free = total - cur; if (free < 0) free = 0
      avail = free + st["active_file"] + st["inactive_file"] + st["slab_reclaimable"]; if (avail > total) avail = total
      stotal = (swapmax ~ /^[0-9]+$/) ? swapmax / 1024 : 0
      sfree = stotal - swapcur; if (sfree < 0) sfree = 0
      v["MemTotal"] = total; v["MemFree"] = free; v["MemAvailable"] = avail; v["Buffers"] = 0
      v["Cached"] = st["file"] < total ? st["file"] : total; v["SwapCached"] = 0; v["SwapTotal"] = stotal; v["SwapFree"] = sfree
      v["Active"] = st["active_anon"] + st["active_file"]; v["Inactive"] = st["inactive_anon"] + st["inactive_file"]
      v["Active(anon)"] = st["active_anon"]; v["Inactive(anon)"] = st["inactive_anon"]
      v["Active(file)"] = st["active_file"]; v["Inactive(file)"] = st["inactive_file"]
      v["Unevictable"] = st["unevictable"]; v["Dirty"] = st["file_dirty"]; v["Writeback"] = st["file_writeback"]
      v["AnonPages"] = st["anon"]; v["Mapped"] = st["file_mapped"]; v["Shmem"] = st["shmem"]
      v["Slab"] = st["slab"]; v["SReclaimable"] = st["slab_reclaimable"]; v["SUnreclaim"] = st["slab_unreclaimable"]
      v["KernelStack"] = st["kernel_stack"]; v["PageTables"] = st["pagetables"]
      v["CommitLimit"] = total + stotal; v["Committed_AS"] = cur
      for (i = 1; i <= lines; i++) {
        k = order[i]
        if (k in v) val = v[k]; else val = host[k]
        if (unit[k] == "kB") printf "%-16s%8d kB\n", k ":", val
        else printf "%-16s%8d\n", k ":", val
      }
    }' | put meminfo || return 1
}
