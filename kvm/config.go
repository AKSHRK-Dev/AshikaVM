package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// config: everything one start needs, read from the panel's variables and the container's limits.
type config struct {
	data    string // the server's folder (/home/container)
	state   string // .ashikavm: AshikaVM's own files (os, request, ...)
	vmDir   string // vm: the disk, UEFI variables, TPM
	runDir  string // sockets of the running QEMU (in /tmp: gone when the container stops)
	backups string
	isoDir  string
	cache   string // downloads in progress

	arch    string // amd64 / arm64
	distro  string
	release string

	ports    []int // panel ports: [0] main (SSH / RDP), [1] VNC, the rest forwarded as they are
	limitMB  int   // the container's memory limit
	memMB    int   // memory given to the virtual machine
	cpus     int
	diskSize int64 // bytes; 0 = decide from the free space

	pwHash    string
	sshKeys   string
	vncHex    string
	gui       bool
	autologin bool
	hostname  string
	isoURL    string
}

const (
	mib = int64(1) << 20
	gib = int64(1) << 30
)

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func goArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	}
	return runtime.GOARCH
}

func loadConfig() (*config, error) {
	c := &config{data: env("ASHIKAVM_DATA", "/home/container")}
	c.state = filepath.Join(c.data, ".ashikavm")
	c.vmDir = filepath.Join(c.data, "vm")
	c.backups = filepath.Join(c.data, "backups")
	c.isoDir = filepath.Join(c.data, "iso")
	c.cache = filepath.Join(c.state, "cache")
	c.runDir = env("ASHIKAVM_RUN", "/tmp/ashikavm")
	for _, d := range []string{c.state, c.vmDir, c.backups, c.cache} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(c.runDir, 0o700); err != nil {
		return nil, err
	}
	c.arch = goArch()
	c.distro = strings.ToLower(strings.TrimSpace(os.Getenv("OS_DISTRO")))
	c.release = strings.TrimSpace(env("OS_RELEASE", "auto"))

	for _, p := range strings.Split(env("SERVER_PORTS", os.Getenv("SERVER_PORT")), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 && n < 65536 {
			c.ports = append(c.ports, n)
		}
	}
	if len(c.ports) == 0 {
		if n, err := strconv.Atoi(os.Getenv("SERVER_PORT")); err == nil && n > 0 {
			c.ports = []int{n}
		}
	}

	c.limitMB = memoryLimitMB()
	c.cpus = cpuCount()
	c.pwHash = strings.TrimSpace(os.Getenv("AVM_ROOT_PASSWORD_HASH"))
	c.sshKeys = os.Getenv("AVM_SSH_KEYS")
	c.vncHex = strings.ToLower(strings.TrimSpace(os.Getenv("AVM_VNC_PASSWD_HEX")))
	c.gui = os.Getenv("AVM_GUI") == "1"
	c.autologin = env("AVM_CONSOLE_AUTOLOGIN", "1") == "1"
	c.isoURL = strings.TrimSpace(os.Getenv("AVM_ISO_URL"))
	c.hostname = hostnameFor(env("AVM_HOSTNAME", ""))

	if s := strings.TrimSpace(env("AVM_DISK_SIZE", "auto")); s != "auto" {
		n, err := parseSize(s)
		if err != nil {
			return nil, fmt.Errorf("AVM_DISK_SIZE: %w", err)
		}
		c.diskSize = n
	}
	return c, nil
}

// guestMemory: what is left for the virtual machine after QEMU's own use (its devices, VNC, network).
// AVM_VM_MEMORY (MB) overrides it.
func (c *config) guestMemory(windows bool) int {
	if n, err := strconv.Atoi(os.Getenv("AVM_VM_MEMORY")); err == nil && n >= 128 {
		return n
	}
	over := 128 + c.limitMB/16
	if windows {
		over += 128
	}
	m := c.limitMB - over
	if m < 256 {
		m = 256
	}
	return m &^ 7 // a multiple of 8 MB
}

var hostRe = regexp.MustCompile(`[^a-z0-9-]+`)

func hostnameFor(want string) string {
	h := want
	if h == "" {
		h, _ = os.Hostname()
	}
	h = strings.Trim(hostRe.ReplaceAllString(strings.ToLower(h), "-"), "-")
	if len(h) > 63 {
		h = h[:63]
	}
	if h == "" || h == "localhost" {
		h = "ashikavm"
	}
	return h
}

// parseSize: "20G", "20480M", "21474836480"
func parseSize(s string) (int64, error) {
	s = strings.ToUpper(strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(s)), "B"))
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "T"):
		mult, s = gib*1024, strings.TrimSuffix(s, "T")
	case strings.HasSuffix(s, "G"):
		mult, s = gib, strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		mult, s = mib, strings.TrimSuffix(s, "M")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("%q", s)
	}
	return int64(f * float64(mult)), nil
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// memoryLimitMB: the container's memory limit (cgroup v2, then v1), else SERVER_MEMORY, else half the host.
func memoryLimitMB() int {
	host := hostMemoryMB()
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		if n, err := strconv.ParseInt(readTrim(p), 10, 64); err == nil && n > 0 {
			mb := int(n / mib)
			if host == 0 || mb < host {
				return mb
			}
		}
	}
	if n, err := strconv.Atoi(os.Getenv("SERVER_MEMORY")); err == nil && n > 0 {
		return n
	}
	if host > 0 {
		return host / 2
	}
	return 1024
}

func hostMemoryMB() int {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemTotal:" {
			n, _ := strconv.Atoi(f[1])
			return n / 1024
		}
	}
	return 0
}

// cpuCount: the CPU limit rounded up (cgroup v2 cpu.max, then v1), at most the CPUs this process may use.
func cpuCount() int {
	max := runtime.NumCPU()
	if n, err := strconv.Atoi(os.Getenv("AVM_VM_CPUS")); err == nil && n > 0 {
		return n
	}
	quota, period := -1.0, 0.0
	if f := strings.Fields(readTrim("/sys/fs/cgroup/cpu.max")); len(f) == 2 && f[0] != "max" {
		quota, _ = strconv.ParseFloat(f[0], 64)
		period, _ = strconv.ParseFloat(f[1], 64)
	} else if q, err := strconv.ParseFloat(readTrim("/sys/fs/cgroup/cpu/cpu.cfs_quota_us"), 64); err == nil && q > 0 {
		quota = q
		period, _ = strconv.ParseFloat(readTrim("/sys/fs/cgroup/cpu/cpu.cfs_period_us"), 64)
	}
	if quota > 0 && period > 0 {
		n := int(math.Ceil(quota / period))
		if n < 1 {
			n = 1
		}
		if n < max {
			return n
		}
	}
	return max
}

// fsSpace: total and free bytes of the file system holding path.
func fsSpace(path string) (total, free int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize)
}

// kvmUsable: /dev/kvm can be opened and answers (KVM_GET_API_VERSION = 12).
func kvmUsable() error {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	const kvmGetAPIVersion = 0xAE00
	r, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), kvmGetAPIVersion, uintptr(unsafe.Pointer(nil)))
	if errno != 0 {
		return errno
	}
	if r != 12 {
		return fmt.Errorf("KVM API %d", r)
	}
	return nil
}
