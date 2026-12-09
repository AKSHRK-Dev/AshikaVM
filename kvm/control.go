package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ---- root's SSH keys, for the panel ----
//
// The panel cannot reach the guest's disk, so it works with two files in .ashikavm:
//   authorized_keys       a copy of the guest's /root/.ssh/authorized_keys (written here)
//   authorized_keys.set   the panel's new list: sent into the guest, then removed
//   authorized_keys.get   the panel asks for a fresh copy (removed when done)

func (v *vm) keysFile(suffix string) string {
	return filepath.Join(v.c.state, "authorized_keys"+suffix)
}

func (v *vm) syncKeys(set bool) {
	if set {
		b, err := os.ReadFile(v.keysFile(".set"))
		if err == nil {
			if _, err := v.agent.agentCall("keys-set "+base64.StdEncoding.EncodeToString(b), 10*time.Second); err != nil {
				warn("SSH の鍵を反映できませんでした: %v", "Could not apply the SSH keys: %v", err)
				return
			}
			os.Remove(v.keysFile(".set"))
		}
	}
	out, err := v.agent.agentCall("keys-get", 10*time.Second)
	if err != nil {
		return
	}
	var text []byte
	for _, l := range out {
		if l == "pong" || l == "ok" {
			continue
		}
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(l)); err == nil {
			text = b
		}
	}
	_ = writeFileAtomic(v.keysFile(""), text, 0o644)
	os.Remove(v.keysFile(".get"))
}

// watchPanel: wait (inotify, no polling) for the panel's files in .ashikavm.
func (v *vm) watchPanel() {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
	if err != nil {
		return
	}
	var once sync.Once
	closeFD := func() { once.Do(func() { syscall.Close(fd) }) }
	defer closeFD()
	if _, err := syscall.InotifyAddWatch(fd, v.c.state, syscall.IN_CLOSE_WRITE|syscall.IN_MOVED_TO); err != nil {
		return
	}
	// anything the panel left while the guest was starting
	if _, err := os.Stat(v.keysFile(".set")); err == nil {
		v.syncKeys(true)
	}
	go func() { <-v.exited; closeFD() }()
	buf := make([]byte, 64*1024)
	for v.alive() {
		n, err := syscall.Read(fd, buf)
		if err != nil || n <= 0 {
			return
		}
		set, get := false, false
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
			name := strings.TrimRight(string(buf[off+syscall.SizeofInotifyEvent:off+syscall.SizeofInotifyEvent+int(ev.Len)]), "\x00")
			off += syscall.SizeofInotifyEvent + int(ev.Len)
			switch name {
			case "authorized_keys.set":
				set = true
			case "authorized_keys.get":
				get = true
			}
		}
		if set || get {
			v.syncKeys(set)
		}
	}
}

// ---- the "ashikavm" command inside the guest ----

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type reply struct {
	ch *lineChannel
}

func (r reply) out(ja, en string, a ...any) {
	for _, l := range strings.Split(fmt.Sprintf(t(ja, en), a...), "\n") {
		_ = r.ch.writeLine(l)
	}
}

// ask: a yes/no question answered inside the guest.
func (r reply) ask(ja, en string, a ...any) bool {
	_ = r.ch.writeLine(".ASK " + fmt.Sprintf(t(ja, en), a...))
	ans, err := r.ch.readLine(5 * time.Minute)
	return err == nil && strings.EqualFold(strings.TrimSpace(ans), "yes")
}

func (v *vm) cmdLoop() {
	ch, err := dialChannel(v.sock("cmd"), v.alive)
	if err != nil {
		return
	}
	go func() { <-v.exited; ch.conn.Close() }()
	for v.alive() {
		s, err := ch.readLine(0)
		if err != nil {
			return
		}
		r := reply{ch}
		ok := v.command(r, strings.Fields(s))
		if ok {
			_ = ch.writeLine(".END")
		} else {
			_ = ch.writeLine(".FAIL")
		}
	}
}

func (v *vm) command(r reply, f []string) bool {
	if len(f) == 0 {
		f = []string{"help"}
	}
	arg := func(i int) string {
		if i < len(f) {
			return f[i]
		}
		return ""
	}
	switch f[0] {
	case "status":
		v.status(r)
	case "ports":
		v.portsInfo(r)
	case "backups", "backup-list":
		v.listBackups(r)
	case "backup":
		name := arg(1)
		if name == "" {
			name = "backup-" + time.Now().Format("20060102-150405")
		}
		return v.liveBackup(r, name)
	case "backup-delete":
		p, ok := v.backupPath(r, arg(1))
		if !ok {
			return false
		}
		if err := os.Remove(p); err != nil {
			r.out("削除できませんでした: %v", "Could not delete: %v", err)
			return false
		}
		os.Remove(strings.TrimSuffix(p, ".qcow2") + ".json")
		r.out("%s を削除しました。", "Deleted %s.", arg(1))
	case "restore":
		if _, ok := v.backupPath(r, arg(1)); !ok {
			return false
		}
		if !r.ask("いまのディスクを %s に戻します（今の状態は before-restore-… として残します）。よければ yes:",
			"The disk goes back to %s (the current state is kept as before-restore-…). Type yes to go on:", arg(1)) {
			r.out("やめました。", "Cancelled.")
			return false
		}
		return v.request(r, "restore "+arg(1))
	case "reinstall":
		d, rel := arg(1), arg(2)
		if d == "" {
			d = v.st.Distro
		}
		if rel == "" {
			rel = "auto"
		}
		if !supported(d) {
			r.out("使える OS: %s", "Available: %s", strings.Join(supportedNames(), " "))
			return false
		}
		if !r.ask("%s %s を入れ直します。ディスクの中身はすべて消えます（バックアップは残ります）。よければ yes:",
			"Reinstall %s %s. Everything on the disk is erased (backups are kept). Type yes to go on:", d, rel) {
			r.out("やめました。", "Cancelled.")
			return false
		}
		return v.request(r, fmt.Sprintf("reinstall %s %s", d, rel))
	case "os":
		r.out("使える OS: %s", "Available: %s", strings.Join(supportedNames(), " "))
	case "vnc":
		if len(v.c.ports) < 2 {
			r.out("VNC 用のポート（2つ目）がありません。", "There is no second port for VNC.")
		} else {
			r.out("VNC: ポート %d（パスワードはパネルで設定したもの）", "VNC: port %d (the password set in the panel)", v.c.ports[1])
		}
	default:
		r.out(`使い方: ashikavm <コマンド>
  status              状態（OS・CPU・メモリ・ディスク・ポート）
  ports               ポートの割り当て
  backup [名前]       止めずにバックアップ
  backups             バックアップの一覧
  restore 名前        バックアップに戻す（再起動します）
  backup-delete 名前  バックアップを削除
  reinstall [OS [版]] OS を入れ直す（中身は消えます）
  os                  入れられる OS
  vnc                 VNC のポート`,
			`Usage: ashikavm <command>
  status              OS, CPUs, memory, disk and ports
  ports               which port goes where
  backup [name]       back up without stopping
  backups             list the backups
  restore NAME        go back to a backup (restarts)
  backup-delete NAME  delete a backup
  reinstall [OS [release]]  reinstall (erases the disk)
  os                  the OS you can install
  vnc                 the VNC port`)
	}
	return true
}

// request: leave work for the next start (it needs the guest stopped), then shut the guest down.
// The start loop handles it and starts the guest again.
func (v *vm) request(r reply, line string) bool {
	if err := writeFileAtomic(v.c.requestFile(), []byte(line+"\n"), 0o644); err != nil {
		r.out("依頼を書けませんでした: %v", "Could not write the request: %v", err)
		return false
	}
	v.mu.Lock()
	v.restartWant = true
	v.mu.Unlock()
	r.out("止めてから行い、そのあと起動します。", "Stopping the machine to do it; it starts again afterwards.")
	go func() {
		time.Sleep(time.Second)
		v.stop(60 * time.Second)
	}()
	return true
}

func (v *vm) status(r reply) {
	def := distros[v.st.Distro]
	r.out("OS: %s %s（KVM）", "OS: %s %s (KVM)", def.label, v.st.Release)
	r.out("CPU: %d / メモリ: %d MB", "CPUs: %d / memory: %d MB", v.c.cpus, v.c.guestMemory(v.windows))
	if info, err := imageInfo(v.c.disk()); err == nil {
		r.out("ディスク: %s（使用 %s）", "Disk: %s (%s used on the host)", humanSize(info.VirtualSize), humanSize(info.ActualSize))
	}
	_, free := fsSpace(v.c.data)
	r.out("サーバーのディスクの空き: %s", "Free space on the server: %s", humanSize(free))
	v.portsInfo(r)
}

func (v *vm) portsInfo(r reply) {
	p := v.c.ports
	if len(p) == 0 {
		r.out("ポートがありません。", "No ports.")
		return
	}
	inner := "22 (SSH)"
	if v.windows {
		inner = "3389 (RDP)"
	}
	r.out("ポート %d → %s", "Port %d → %s", p[0], inner)
	if len(p) > 1 {
		r.out("ポート %d → VNC（画面）", "Port %d → VNC (screen)", p[1])
	}
	for _, n := range p[min(2, len(p)):] {
		r.out("ポート %d → %d（TCP・UDP）", "Port %d → %d (TCP and UDP)", n, n)
	}
}

type backupMeta struct {
	Distro  string `json:"distro"`
	Release string `json:"release"`
	Created string `json:"created"`
	Live    bool   `json:"live"`
}

func (v *vm) backupPath(r reply, name string) (string, bool) {
	if !nameRe.MatchString(name) {
		r.out("バックアップの名前を指定してください（ashikavm backups で一覧）。", "Give a backup name (see: ashikavm backups).")
		return "", false
	}
	p := filepath.Join(v.c.backups, name+".qcow2")
	if _, err := os.Stat(p); err != nil {
		r.out("%s というバックアップはありません。", "There is no backup called %s.", name)
		return "", false
	}
	return p, true
}

func (v *vm) listBackups(r reply) {
	m, _ := filepath.Glob(filepath.Join(v.c.backups, "*.qcow2"))
	if len(m) == 0 {
		r.out("バックアップはありません。", "No backups.")
		return
	}
	sort.Strings(m)
	for _, p := range m {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		r.out("%-40s %8s  %s", "%-40s %8s  %s", strings.TrimSuffix(filepath.Base(p), ".qcow2"), humanSize(fi.Size()), fi.ModTime().Format("2006-01-02 15:04"))
	}
}

// liveBackup: a copy of the disk as it was at one moment, taken while the guest keeps running.
// The guest's file systems are frozen for that moment when its QEMU agent is there (else synced).
func (v *vm) liveBackup(r reply, name string) bool {
	if !nameRe.MatchString(name) {
		r.out("名前は英数字と . _ - で、64文字までです。", "Names use letters, digits, . _ - (up to 64).")
		return false
	}
	v.mu.Lock()
	if v.busy != "" {
		v.mu.Unlock()
		r.out("別のバックアップ（%s）を作成中です。", "Another backup (%s) is in progress.", v.busy)
		return false
	}
	v.busy = name
	v.mu.Unlock()
	defer func() { v.mu.Lock(); v.busy = ""; v.mu.Unlock() }()

	dst := filepath.Join(v.c.backups, name+".qcow2")
	if _, err := os.Stat(dst); err == nil {
		r.out("%s はもうあります。", "%s already exists.", name)
		return false
	}
	info, err := imageInfo(v.c.disk())
	if err != nil {
		r.out("ディスクを読めません: %v", "Cannot read the disk: %v", err)
		return false
	}
	if _, free := fsSpace(v.c.data); free < info.ActualSize+256*mib {
		r.out("空きが足りません（要る目安 %s、空き %s）。", "Not enough free space (about %s needed, %s free).", humanSize(info.ActualSize), humanSize(free))
		return false
	}
	part := dst + ".part"
	os.Remove(part)
	for len(v.q.events) > 0 { // old events, so the job's own end is not missed
		<-v.q.events
	}
	if err := run("qemu-img", "create", "-q", "-f", "qcow2", part, fmt.Sprint(info.VirtualSize)); err != nil {
		r.out("作成できませんでした: %v", "Could not create it: %v", err)
		return false
	}
	fail := func(err error) bool {
		_, _ = v.q.call("blockdev-del", map[string]any{"node-name": "bk0"})
		os.Remove(part)
		r.out("バックアップに失敗しました: %v", "The backup failed: %v", err)
		return false
	}
	if _, err := v.q.call("blockdev-add", map[string]any{
		"driver": "qcow2", "node-name": "bk0",
		"file": map[string]any{"driver": "file", "filename": part},
	}); err != nil {
		os.Remove(part)
		r.out("バックアップに失敗しました: %v", "The backup failed: %v", err)
		return false
	}
	frozen := v.freeze()
	_, err = v.q.call("blockdev-backup", map[string]any{
		"job-id": "bk0", "device": "disk0", "target": "bk0", "sync": "full", "compress": true,
	})
	if frozen {
		v.thaw()
	}
	if err != nil {
		return fail(err)
	}
	r.out("バックアップ中: %s", "Backing up: %s", name)
	if err := v.waitJob(r, "bk0"); err != nil {
		return fail(err)
	}
	_, _ = v.q.call("blockdev-del", map[string]any{"node-name": "bk0"})
	if err := os.Rename(part, dst); err != nil {
		return fail(err)
	}
	meta, _ := json.Marshal(backupMeta{v.st.Distro, v.st.Release, time.Now().UTC().Format(time.RFC3339), true})
	_ = os.WriteFile(strings.TrimSuffix(dst, ".qcow2")+".json", meta, 0o644)
	fi, _ := os.Stat(dst)
	r.out("できました: %s（%s）", "Done: %s (%s)", name, humanSize(fi.Size()))
	return true
}

// freeze: the QEMU guest agent's fsfreeze when it answers, else a sync through the AshikaVM agent.
// A frozen guest must always be thawed again: thaw() keeps the same connection (qemu-ga thaws when
// the one that froze asks), and tries a new one if that fails.
func (v *vm) freeze() bool {
	ch, err := dialChannel(v.sock("qga"), v.alive)
	if err == nil {
		id := time.Now().UnixNano() % 1000000
		_ = ch.writeLine(fmt.Sprintf(`{"execute":"guest-sync","arguments":{"id":%d}}`, id))
		if l, err := ch.readLine(2 * time.Second); err == nil && strings.Contains(l, fmt.Sprint(id)) {
			_ = ch.writeLine(`{"execute":"guest-fsfreeze-freeze"}`)
			if l, err := ch.readLine(20 * time.Second); err == nil && strings.Contains(l, `"return"`) {
				v.qgaFrozen = ch
				return true
			}
			// it may have frozen some file systems before failing
			_ = ch.writeLine(`{"execute":"guest-fsfreeze-thaw"}`)
			_, _ = ch.readLine(10 * time.Second)
		}
		ch.conn.Close()
	}
	v.mu.Lock()
	ready := v.agentReady
	v.mu.Unlock()
	if ready {
		_, _ = v.agent.agentCall("sync", 30*time.Second)
	}
	return false
}

func (v *vm) thaw() {
	ch := v.qgaFrozen
	if ch == nil {
		return
	}
	v.qgaFrozen = nil
	defer ch.conn.Close()
	for i := 0; i < 5; i++ {
		if ch == nil {
			c, err := dialChannel(v.sock("qga"), v.alive)
			if err != nil {
				time.Sleep(time.Second)
				continue
			}
			ch = c
			defer c.conn.Close()
		}
		if ch.writeLine(`{"execute":"guest-fsfreeze-thaw"}`) == nil {
			if l, err := ch.readLine(10 * time.Second); err == nil && strings.Contains(l, `"return"`) {
				return
			}
		}
		ch = nil
	}
	warn("仮想マシンのファイルの一時停止を解除できませんでした。", "Could not thaw the guest's file systems.")
}

// waitJob: until the block job ends, telling how far it is every few seconds.
func (v *vm) waitJob(r reply, id string) error {
	last := -1
	for {
		select {
		case ev := <-v.q.events:
			if ev.Name == "BLOCK_JOB_COMPLETED" || ev.Name == "BLOCK_JOB_CANCELLED" {
				var d struct {
					Device string `json:"device"`
					Error  string `json:"error"`
				}
				_ = json.Unmarshal(ev.Data, &d)
				if d.Device != id {
					continue
				}
				if ev.Name == "BLOCK_JOB_CANCELLED" {
					return fmt.Errorf("cancelled")
				}
				if d.Error != "" {
					return fmt.Errorf("%s", d.Error)
				}
				return nil
			}
		case <-time.After(5 * time.Second):
			raw, err := v.q.call("query-block-jobs", nil)
			if err != nil {
				return err
			}
			var jobs []struct {
				Device string `json:"device"`
				Len    int64  `json:"len"`
				Offset int64  `json:"offset"`
			}
			_ = json.Unmarshal(raw, &jobs)
			for _, j := range jobs {
				if j.Device == id && j.Len > 0 {
					if pct := int(j.Offset * 100 / j.Len); pct != last {
						last = pct
						r.out("  %d%%", "  %d%%", pct)
					}
				}
			}
		case <-v.exited:
			return fmt.Errorf("QEMU stopped")
		}
	}
}
