// ashikavm-kvm: AshikaVM's KVM mode. The OS runs as a real virtual machine (QEMU with KVM),
// started from the distribution's official cloud image. ashikavm-start hands over to this when the
// server can use /dev/kvm (see there); everything else about AshikaVM stays the same: the panel's
// variables, the console, SSH on the main port, VNC on the second, backups and reinstalls.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const version = "0.2.0"

func main() {
	initLang()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "supports": // supports DISTRO: exit 0 when it runs as a KVM virtual machine on this CPU
			if len(os.Args) > 2 && supported(os.Args[2]) {
				os.Exit(0)
			}
			os.Exit(1)
		case "available": // exit 0 when /dev/kvm works here
			if err := kvmUsable(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		case "version":
			fmt.Println(version)
			return
		}
	}
	c, err := loadConfig()
	if err != nil {
		die("設定を読めません: %v", "Cannot read the settings: %v", err)
	}
	os.Exit(start(c))
}

func start(c *config) int {
	fmt.Printf("\r\n\033[1;36m  AshikaVM\033[0m v%s (%s, KVM)\r\n\r\n", version, c.arch)
	if err := kvmUsable(); err != nil {
		die("KVM を使えません（/dev/kvm）: %v", "KVM is not available (/dev/kvm): %v", err)
	}
	if c.limitMB < 512 {
		warn("メモリが %d MB しかありません。KVM の仮想マシンには 1GB 以上をおすすめします。", "Only %d MB of memory. 1 GB or more is recommended for a KVM virtual machine.", c.limitMB)
	}

	// signals from the panel (stop = ^C = SIGINT) while installing or between runs
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	for {
		if err := handleRequest(c); err != nil {
			warn("%v", "%v", err)
		}
		st, ok := readOS(c)
		if !ok || !exists(c.disk()) {
			d, rel := c.distro, c.release
			if d == "" {
				d, rel = "ubuntu", "auto"
			}
			if err := install(c, d, rel); err != nil {
				die("OS を入れられませんでした: %v", "Could not install the OS: %v", err)
			}
			st, _ = readOS(c)
		} else if c.distro != "" && c.distro != st.Distro {
			warn("設定の OS（%s）と今の OS（%s）が違います。切り替えるにはパネルの「OS の再インストール」か、中で: ashikavm reinstall %s",
				"The OS in the settings (%s) differs from the installed one (%s). Switch with the panel's OS reinstall, or inside: ashikavm reinstall %s",
				c.distro, st.Distro, c.distro)
		}
		growDisk(c)
		cleanParts(c)

		v := &vm{c: c, st: st, windows: st.Distro == windowsDistro}
		if v.windows {
			iso, err := windowsISO(c)
			if err != nil {
				warn("%v", "%v", err)
			}
			if iso == "" && !windowsInstalled(c) {
				die("Windows のインストーラー（ISO）がありません。ファイルの iso フォルダに Windows の ISO を置くか、変数 AVM_ISO_URL に ISO の URL を入れてから起動してください。",
					"There is no Windows installer (ISO). Put a Windows ISO in the iso folder, or set AVM_ISO_URL to its URL, then start again.")
			}
		}
		if err := v.start(); err != nil {
			v.cleanup()
			die("仮想マシンを起動できませんでした: %v", "Could not start the virtual machine: %v", err)
		}
		greet(v)
		say("AshikaVM is ready", "AshikaVM is ready")

		rc := waitVM(v, sigs)
		v.cleanup()
		v.mu.Lock()
		again := v.restartWant
		v.mu.Unlock()
		if again && exists(c.requestFile()) {
			say("もう一度起動します…", "Starting again…")
			continue
		}
		say("停止しました。", "Stopped.")
		return rc
	}
}

// waitVM: until QEMU ends. A stop from the panel shuts the guest down cleanly
// (the panel waits 30 seconds before it stops the container the hard way).
func waitVM(v *vm, sigs chan os.Signal) int {
	for {
		select {
		case <-v.exited:
			if st := v.cmd.ProcessState; st != nil {
				return st.ExitCode()
			}
			return 0
		case s := <-sigs:
			v.mu.Lock()
			first := !v.stopping
			v.mu.Unlock()
			if first {
				say("仮想マシンをシャットダウン中…", "Shutting down the virtual machine…")
				wait := 25 * time.Second
				if s == syscall.SIGTERM {
					wait = 8 * time.Second
				}
				go v.stop(wait)
			} else if s == syscall.SIGTERM {
				go func() {
					if v.q != nil {
						_, _ = v.q.call("quit", nil)
					}
				}()
			}
		}
	}
}

func greet(v *vm) {
	c := v.c
	def := distros[v.st.Distro]
	say("%s %s / CPU %d / メモリ %d MB", "%s %s / %d CPUs / %d MB memory", def.label, v.st.Release, c.cpus, c.guestMemory(v.windows))
	if len(c.ports) > 0 {
		if v.windows {
			say("リモートデスクトップ: ポート %d", "Remote Desktop: port %d", c.ports[0])
		} else {
			say("SSH: ポート %d（root）", "SSH: port %d (root)", c.ports[0])
		}
	}
	if len(c.ports) > 1 {
		say("画面（VNC）: ポート %d", "Screen (VNC): port %d", c.ports[1])
		if c.vncHex == "" {
			say("VNC のパスワード: .ashikavm/vnc-password", "VNC password: .ashikavm/vnc-password")
		}
	}
	if v.windows {
		say("Windows はパネルの「画面」（VNC）で操作してください。インストールのあと、リモートデスクトップを有効にするとポート %d で使えます。",
			"Use Windows through the panel's screen (VNC). After installing, turn on Remote Desktop to use it on port %d.", firstPort(c))
	}
}

func firstPort(c *config) int {
	if len(c.ports) > 0 {
		return c.ports[0]
	}
	return 0
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// windowsInstalled: the disk has something on it (after the install the ISO may be removed).
func windowsInstalled(c *config) bool {
	info, err := imageInfo(c.disk())
	return err == nil && info.ActualSize > 1*gib
}

// cleanParts: a backup or install cut off by a stop leaves a half-written file.
func cleanParts(c *config) {
	m, _ := filepath.Glob(filepath.Join(c.backups, "*.qcow2.part"))
	for _, p := range m {
		os.Remove(p)
	}
	os.Remove(c.disk() + ".part")
	os.RemoveAll(c.cache)
	_ = os.MkdirAll(c.cache, 0o755)
}

// handleRequest: work left in .ashikavm/request that needs the guest stopped:
//   reinstall DISTRO [RELEASE]   (also written by the panel's OS reinstall)
//   restore NAME / backup NAME / backup-delete NAME
func handleRequest(c *config) error {
	b, err := os.ReadFile(c.requestFile())
	if err != nil {
		return nil
	}
	os.Remove(c.requestFile())
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return nil
	}
	get := func(i int) string {
		if i < len(f) {
			return f[i]
		}
		return ""
	}
	switch f[0] {
	case "reinstall":
		rel := get(2)
		if rel == "" {
			rel = "auto"
		}
		return install(c, get(1), rel)
	case "restore":
		return restoreBackup(c, get(1))
	case "backup":
		return offlineBackup(c, get(1))
	case "backup-delete":
		if nameRe.MatchString(get(1)) {
			os.Remove(filepath.Join(c.backups, get(1)+".qcow2"))
			os.Remove(filepath.Join(c.backups, get(1)+".json"))
		}
	case "reboot":
	default:
		return fmt.Errorf(t("わからない依頼です: %s", "unknown request: %s"), f[0])
	}
	return nil
}

func restoreBackup(c *config, name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("restore: %q", name)
	}
	src := filepath.Join(c.backups, name+".qcow2")
	if !exists(src) {
		return fmt.Errorf(t("%s というバックアップはありません", "there is no backup called %s"), name)
	}
	say("%s に戻しています…", "Restoring %s…", name)
	keep := "before-restore-" + time.Now().Format("20060102-150405")
	if exists(c.disk()) {
		// the current disk is kept as a backup as it is (a rename: no copying, no extra space)
		if err := os.Rename(c.disk(), filepath.Join(c.backups, keep+".qcow2")); err != nil {
			return err
		}
	}
	tmp := c.disk() + ".part"
	if err := run("qemu-img", "convert", "-O", "qcow2", src, tmp); err != nil {
		os.Remove(tmp)
		_ = os.Rename(filepath.Join(c.backups, keep+".qcow2"), c.disk())
		return err
	}
	if err := os.Rename(tmp, c.disk()); err != nil {
		return err
	}
	say("戻しました（直前の状態は %s として残しています）。", "Restored (the state before is kept as %s).", keep)
	return nil
}

func offlineBackup(c *config, name string) error {
	if name == "" {
		name = "backup-" + time.Now().Format("20060102-150405")
	}
	if !nameRe.MatchString(name) {
		return fmt.Errorf("backup: %q", name)
	}
	dst := filepath.Join(c.backups, name+".qcow2")
	say("バックアップ中: %s", "Backing up: %s", name)
	cmd := exec.Command("qemu-img", "convert", "-c", "-O", "qcow2", c.disk(), dst+".part")
	if out, err := cmd.CombinedOutput(); err != nil {
		os.Remove(dst + ".part")
		return fmt.Errorf("qemu-img: %v: %s", err, out)
	}
	return os.Rename(dst+".part", dst)
}
