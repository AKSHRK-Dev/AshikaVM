package main

import (
	"crypto/des"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// vm: one run of QEMU.
type vm struct {
	c       *config
	st      osState
	windows bool
	cmd     *exec.Cmd
	swtpm   *exec.Cmd
	exited  chan struct{}
	q       *qmp
	agent   *lineChannel
	vncLn   net.Listener

	mu          sync.Mutex
	stopping    bool
	busy        string // a backup in progress
	agentReady  bool
	restartWant bool // a request was left for the next start: power off, handle it, start again
	qgaFrozen   *lineChannel
}

func (v *vm) sock(name string) string { return filepath.Join(v.c.runDir, name+".sock") }

func (v *vm) alive() bool {
	select {
	case <-v.exited:
		return false
	default:
		return true
	}
}

// directIO: the disk is opened with O_DIRECT when the file system allows it (no second cache in the
// container's memory, which would count against the plan's memory).
func directIO(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECT, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func (v *vm) args(seed string) ([]string, error) {
	c := v.c
	mem := c.guestMemory(v.windows)
	a := []string{
		"-name", "ashikavm,debug-threads=on",
		"-nodefaults", "-no-user-config",
		"-m", strconv.Itoa(mem),
		"-smp", strconv.Itoa(c.cpus),
		"-display", "none",
		"-vnc", "unix:" + v.sock("vnc") + ",password=on",
		"-chardev", "socket,id=qmp,path=" + v.sock("qmp") + ",server=on,wait=off",
		"-mon", "chardev=qmp,mode=control",
		"-device", "virtio-serial-pci,id=vser0",
		"-chardev", "socket,id=qga,path=" + v.sock("qga") + ",server=on,wait=off",
		"-device", "virtserialport,bus=vser0.0,chardev=qga,name=org.qemu.guest_agent.0",
		"-chardev", "socket,id=avmagent,path=" + v.sock("agent") + ",server=on,wait=off",
		"-device", "virtserialport,bus=vser0.0,chardev=avmagent,name=org.ashikavm.agent",
		"-chardev", "socket,id=avmcmd,path=" + v.sock("cmd") + ",server=on,wait=off",
		"-device", "virtserialport,bus=vser0.0,chardev=avmcmd,name=org.ashikavm.cmd",
		"-object", "iothread,id=io0",
		"-device", "virtio-rng-pci",
		"-device", "virtio-balloon-pci,free-page-reporting=on",
		"-device", "qemu-xhci,id=usb", "-device", "usb-tablet,bus=usb.0",
		"-rtc", "base=utc",
		"-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny",
	}
	// the panel console is the first serial port; Ctrl+C goes to the guest (signal=off)
	a = append(a, "-chardev", "stdio,id=con0,signal=off", "-serial", "chardev:con0")

	direct := directIO(c.disk())
	cache := `"cache":{"direct":false,"no-flush":false},"aio":"threads"`
	if direct {
		cache = `"cache":{"direct":true,"no-flush":false},"aio":"native"`
	}
	a = append(a,
		"-blockdev", fmt.Sprintf(`{"driver":"file","node-name":"disk0-file","filename":%q,%s,"discard":"unmap"}`, c.disk(), cache),
		"-blockdev", `{"driver":"qcow2","node-name":"disk0","file":"disk0-file","discard":"unmap","detect-zeroes":"unmap"}`,
	)

	netdev := "user,id=net0" + v.forwards()
	if v.windows {
		code, _ := firmware(c, true)
		if code == "" {
			return nil, errors.New(t("UEFI のファームウェアが見つかりません", "UEFI firmware not found"))
		}
		secure := strings.Contains(code, "secure") || strings.Contains(code, "secboot")
		machine := "q35,accel=kvm"
		if secure {
			machine += ",smm=on"
			a = append(a, "-global", "driver=cfi.pflash01,property=secure,value=on")
		}
		a = append(a,
			"-machine", machine,
			"-cpu", "host,hv-relaxed,hv-vapic,hv-spinlocks=0x1fff,hv-time,hv-vpindex,hv-synic,hv-stimer,hv-frequencies",
			"-drive", "if=pflash,format=raw,unit=0,readonly=on,file="+code,
			"-drive", "if=pflash,format=raw,unit=1,file="+c.efivars(),
			"-device", "VGA,vgamem_mb=64",
			"-device", "ide-hd,drive=disk0,bus=ide.0,bootindex=1",
			"-netdev", netdev, "-device", "e1000e,netdev=net0",
		)
		if v.swtpm != nil {
			a = append(a, "-chardev", "socket,id=chrtpm,path="+v.sock("swtpm"), "-tpmdev", "emulator,id=tpm0,chardev=chrtpm", "-device", "tpm-tis,tpmdev=tpm0")
		}
		for i, iso := range isoFiles(c) {
			if i > 3 {
				break
			}
			a = append(a,
				"-drive", fmt.Sprintf("id=cd%d,if=none,media=cdrom,readonly=on,format=raw,file=%s", i, iso),
				"-device", fmt.Sprintf("ide-cd,drive=cd%d,bus=ide.%d,bootindex=%d", i, i+1, i+2))
		}
		return a, nil
	}

	if c.arch == "arm64" {
		code, _ := firmware(c, false)
		if code == "" {
			return nil, errors.New(t("UEFI のファームウェアが見つかりません", "UEFI firmware not found"))
		}
		a = append(a,
			"-machine", "virt,accel=kvm,gic-version=host",
			"-cpu", "host",
			"-drive", "if=pflash,format=raw,unit=0,readonly=on,file="+code,
			"-drive", "if=pflash,format=raw,unit=1,file="+c.efivars(),
			"-device", "ramfb",
		)
	} else {
		a = append(a, "-machine", "q35,accel=kvm", "-cpu", "host", "-device", "VGA,vgamem_mb=16")
	}
	queues := c.cpus
	if queues > 8 {
		queues = 8
	}
	a = append(a,
		"-device", fmt.Sprintf("virtio-blk-pci,drive=disk0,iothread=io0,num-queues=%d,bootindex=0", queues),
		"-drive", "id=seed,if=none,format=raw,readonly=on,file="+seed,
		"-device", "virtio-blk-pci,drive=seed",
		"-netdev", netdev, "-device", "virtio-net-pci,netdev=net0",
	)
	return a, nil
}

// forwards: the panel's ports. The first is SSH (RDP on Windows), the second is VNC (served here,
// not by the guest), the others reach the same port inside, TCP and UDP.
func (v *vm) forwards() string {
	p := v.c.ports
	var b strings.Builder
	if len(p) > 0 {
		inner := 22
		if v.windows {
			inner = 3389
			fmt.Fprintf(&b, ",hostfwd=udp::%d-:%d", p[0], inner)
		}
		fmt.Fprintf(&b, ",hostfwd=tcp::%d-:%d", p[0], inner)
	}
	for i := 2; i < len(p); i++ {
		fmt.Fprintf(&b, ",hostfwd=tcp::%d-:%d,hostfwd=udp::%d-:%d", p[i], p[i], p[i], p[i])
	}
	return b.String()
}

// vncPassword: the one the panel set (vncpasswd -f form, hex), else one made once and kept in .ashikavm.
func (v *vm) vncPassword() string {
	if b, err := hex.DecodeString(v.c.vncHex); err == nil && len(b) == 8 {
		// VNC's fixed DES key, with the bits of each byte reversed as the VNC protocol does
		key := []byte{0xe8, 0x4a, 0xd6, 0x60, 0xc4, 0x72, 0x1a, 0xe0}
		if blk, err := des.NewCipher(key); err == nil {
			out := make([]byte, 8)
			blk.Decrypt(out, b)
			if pw := strings.TrimRight(string(out), "\x00"); pw != "" {
				return pw
			}
		}
	}
	path := filepath.Join(v.c.state, "vnc-password")
	if pw := readTrim(path); pw != "" {
		return pw
	}
	const letters = "abcdefghijkmnpqrstuvwxyzACDEFGHJKLMNPQRSTUVWXYZ23456789"
	raw := randomHex(8)
	pw := make([]byte, 8)
	for i := range pw {
		n, _ := strconv.ParseUint(raw[i*2:i*2+2], 16, 8)
		pw[i] = letters[int(n)%len(letters)]
	}
	_ = os.WriteFile(path, append(pw, '\n'), 0o600)
	return string(pw)
}

func (v *vm) startSwtpm() error {
	dir := v.c.tpmDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := v.sock("swtpm")
	os.Remove(path)
	v.swtpm = exec.Command("swtpm", "socket", "--tpm2", "--tpmstate", "dir="+dir,
		"--ctrl", "type=unixio,path="+path, "--terminate", "--flags", "startup-clear")
	v.swtpm.Stdout, v.swtpm.Stderr = io.Discard, os.Stderr
	if err := v.swtpm.Start(); err != nil {
		v.swtpm = nil
		return err
	}
	go func() { _ = v.swtpm.Wait() }()
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("swtpm did not start")
}

// vncProxy: the panel's second port → QEMU's VNC socket.
func (v *vm) vncProxy() {
	if len(v.c.ports) < 2 {
		return
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", v.c.ports[1]))
	if err != nil {
		warn("VNC のポートを開けません: %v", "Cannot open the VNC port: %v", err)
		return
	}
	v.vncLn = ln
	// the port is public and VNC passwords are short: at most 20 new connections a minute from one address
	var mu sync.Mutex
	recent := map[string][]time.Time{}
	allow := func(addr net.Addr) bool {
		host, _, _ := net.SplitHostPort(addr.String())
		now := time.Now()
		mu.Lock()
		defer mu.Unlock()
		keep := recent[host][:0]
		for _, at := range recent[host] {
			if now.Sub(at) < time.Minute {
				keep = append(keep, at)
			}
		}
		if len(keep) >= 20 {
			recent[host] = keep
			return false
		}
		recent[host] = append(keep, now)
		if len(recent) > 4096 { // forget everyone rather than grow without end
			recent = map[string][]time.Time{}
		}
		return true
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if !allow(conn.RemoteAddr()) {
				conn.Close()
				continue
			}
			go func() {
				defer conn.Close()
				up, err := net.Dial("unix", v.sock("vnc"))
				if err != nil {
					return
				}
				defer up.Close()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
				<-done
			}()
		}
	}()
}

// start: QEMU (and swtpm for Windows), the control socket, the VNC port, the guest channels.
func (v *vm) start() error {
	c := v.c
	for _, n := range []string{"qmp", "qga", "agent", "cmd", "vnc"} {
		os.Remove(v.sock(n))
	}
	var seed string
	if !v.windows {
		var err error
		if seed, err = makeSeed(c, v.st); err != nil {
			return err
		}
	} else if err := v.startSwtpm(); err != nil {
		warn("TPM を用意できませんでした（Windows 11 は入りません）: %v", "Could not start the TPM (Windows 11 will not install): %v", err)
		v.swtpm = nil
	}
	args, err := v.args(seed)
	if err != nil {
		return err
	}
	bin := "qemu-system-x86_64"
	if c.arch == "arm64" {
		bin = "qemu-system-aarch64"
	}
	v.cmd = exec.Command(bin, args...)
	v.cmd.Stdin, v.cmd.Stdout, v.cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	v.cmd.Dir = c.data
	v.exited = make(chan struct{})
	if err := v.cmd.Start(); err != nil {
		return err
	}
	go func() { _ = v.cmd.Wait(); close(v.exited) }()

	if v.q, err = dialQMP(v.sock("qmp"), v.alive); err != nil {
		v.kill()
		return fmt.Errorf("QMP: %w", err)
	}
	if _, err := v.q.call("set_password", map[string]any{"protocol": "vnc", "password": v.vncPassword()}); err != nil {
		warn("VNC のパスワードを設定できませんでした: %v", "Could not set the VNC password: %v", err)
	}
	v.vncProxy()
	if !v.windows {
		go v.agentLoop()
		go v.cmdLoop()
		go v.watchSize()
	}
	return nil
}

func (v *vm) kill() {
	if v.cmd != nil && v.cmd.Process != nil {
		_ = v.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-v.exited:
		case <-time.After(5 * time.Second):
			_ = v.cmd.Process.Kill()
			<-v.exited
		}
	}
}

// powerdown: ask the guest to shut down (the agent, then ACPI). The caller waits.
func (v *vm) powerdown() {
	v.mu.Lock()
	ready := v.agentReady
	v.mu.Unlock()
	if ready {
		if _, err := v.agent.agentCall("shutdown", 5*time.Second); err == nil {
			return
		}
	}
	if v.q != nil {
		_, _ = v.q.call("system_powerdown", nil)
	}
}

// stop: shut the guest down cleanly, waiting at most wait; then end QEMU.
func (v *vm) stop(wait time.Duration) {
	v.mu.Lock()
	already := v.stopping
	v.stopping = true
	v.mu.Unlock()
	if !already {
		v.powerdown()
	}
	select {
	case <-v.exited:
		return
	case <-time.After(wait):
	}
	warn("止まらないので終了します。", "The guest did not stop in time; ending it.")
	if v.q != nil {
		_, _ = v.q.call("quit", nil)
	}
	select {
	case <-v.exited:
	case <-time.After(5 * time.Second):
		v.kill()
	}
}

func (v *vm) cleanup() {
	if v.vncLn != nil {
		v.vncLn.Close()
	}
	if v.q != nil {
		v.q.close()
	}
	if v.swtpm != nil && v.swtpm.Process != nil {
		_ = v.swtpm.Process.Kill()
	}
	os.Remove(filepath.Join(v.c.runDir, "seed.iso"))
}

// agentLoop: talk to the AshikaVM agent inside once it is up (it starts with the guest);
// then keep the panel's copy of root's SSH keys current.
func (v *vm) agentLoop() {
	ch, err := dialChannel(v.sock("agent"), v.alive)
	if err != nil {
		return
	}
	v.agent = ch
	for v.alive() {
		if _, err := ch.agentCall("ping", 3*time.Second); err == nil {
			break
		}
		time.Sleep(5 * time.Second)
	}
	if !v.alive() {
		return
	}
	// pings sent before the agent listened are answered late: let them come, then they are dropped
	time.Sleep(2 * time.Second)
	_, _ = ch.agentCall("ping", 5*time.Second)
	v.mu.Lock()
	v.agentReady = true
	v.mu.Unlock()
	v.sendSize()
	v.syncKeys(false)
	v.watchPanel()
}

// ---- the console's size ----
//
// The panel sets the size of the container's terminal (docker resize). The guest's console is its own
// serial terminal, which does not learn that by itself: pass it to the agent, which sets it there
// (stty), so programs that draw on the whole screen (apt's progress bar, top, fastfetch) fit.

type winsize struct{ Row, Col, X, Y uint16 }

func termSize() (rows, cols int, ok bool) {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdin.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 || ws.Row == 0 || ws.Col == 0 {
		return 0, 0, false
	}
	return int(ws.Row), int(ws.Col), true
}

func (v *vm) sendSize() {
	v.mu.Lock()
	ready := v.agentReady
	v.mu.Unlock()
	if !ready {
		return
	}
	if rows, cols, ok := termSize(); ok {
		_, _ = v.agent.agentCall(fmt.Sprintf("resize %d %d", rows, cols), 5*time.Second)
	}
}

func (v *vm) watchSize() {
	winch := make(chan os.Signal, 4)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	for {
		select {
		case <-winch:
			v.sendSize()
		case <-v.exited:
			return
		}
	}
}
