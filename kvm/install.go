package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (c *config) disk() string       { return filepath.Join(c.vmDir, "disk.qcow2") }
func (c *config) efivars() string    { return filepath.Join(c.vmDir, "efivars.fd") }
func (c *config) tpmDir() string     { return filepath.Join(c.vmDir, "tpm") }
func (c *config) osFile() string     { return filepath.Join(c.state, "os") }
func (c *config) requestFile() string { return filepath.Join(c.state, "request") }

// osState: .ashikavm/os, the same KEY=VALUE file the proot mode writes (the panel reads DISTRO and RELEASE).
type osState struct {
	Distro, Release, Mode, Instance, Installed string
}

func readOS(c *config) (osState, bool) {
	b, err := os.ReadFile(c.osFile())
	if err != nil {
		return osState{}, false
	}
	var s osState
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch k {
		case "DISTRO":
			s.Distro = v
		case "RELEASE":
			s.Release = v
		case "MODE":
			s.Mode = v
		case "INSTANCE":
			s.Instance = v
		case "INSTALLED":
			s.Installed = v
		}
	}
	return s, s.Mode == "kvm"
}

func writeOS(c *config, s osState) error {
	text := fmt.Sprintf("DISTRO=%s\nRELEASE=%s\nMODE=kvm\nINSTANCE=%s\nINSTALLED=%s\n", s.Distro, s.Release, s.Instance, s.Installed)
	return writeFileAtomic(c.osFile(), []byte(text), 0o644)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

type imgInfo struct {
	VirtualSize int64 `json:"virtual-size"`
	ActualSize  int64 `json:"actual-size"`
	Format      string `json:"format"`
}

// imageInfo works on a disk that is in use, too (-U).
func imageInfo(path string) (imgInfo, error) {
	out, err := exec.Command("qemu-img", "info", "-U", "--output=json", path).Output()
	if err != nil {
		return imgInfo{}, err
	}
	var i imgInfo
	err = json.Unmarshal(out, &i)
	return i, err
}

// targetDiskSize: AVM_DISK_SIZE, or most of the server's disk (the rest is for backups and the panel).
func (c *config) targetDiskSize() int64 {
	if c.diskSize > 0 {
		return c.diskSize &^ (mib - 1)
	}
	total, _ := fsSpace(c.data)
	size := total * 85 / 100
	if size < 3*gib {
		size = 3 * gib
	}
	return size &^ (gib - 1)
}

// install: put a fresh OS on the disk. Backups are kept.
func install(c *config, distro, release string) error {
	if !supported(distro) {
		return fmt.Errorf("%s: %s", distro, t("この OS は KVM では使えません", "this OS is not available with KVM"))
	}
	def := distros[distro]
	if release == "" || release == "auto" {
		release = def.auto
	}
	say("%s %s を入れます。", "Installing %s %s.", def.label, release)
	removeVM(c)
	_ = os.MkdirAll(c.vmDir, 0o755)
	size := c.targetDiskSize()

	if distro == windowsDistro {
		if err := run("qemu-img", "create", "-q", "-f", "qcow2", c.disk(), fmt.Sprint(size)); err != nil {
			return err
		}
	} else {
		img, err := def.resolve(release, c.arch)
		if err != nil {
			return err
		}
		src, err := download(c, img)
		if err != nil {
			return err
		}
		say("ディスクを作成中…", "Creating the disk…")
		tmp := c.disk() + ".part"
		if err := run("qemu-img", "convert", "-O", "qcow2", src, tmp); err != nil {
			os.Remove(tmp)
			return err
		}
		os.Remove(src)
		info, err := imageInfo(tmp)
		if err != nil {
			return err
		}
		if size < info.VirtualSize {
			size = info.VirtualSize
		}
		if size > info.VirtualSize {
			if err := run("qemu-img", "resize", "-q", "-f", "qcow2", tmp, fmt.Sprint(size)); err != nil {
				return err
			}
		}
		if err := os.Rename(tmp, c.disk()); err != nil {
			return err
		}
	}
	if needsUEFI(c, distro) {
		if err := newEFIVars(c); err != nil {
			return err
		}
	}
	err := writeOS(c, osState{Distro: distro, Release: release, Instance: "avm-" + randomHex(8), Installed: time.Now().UTC().Format(time.RFC3339)})
	if err == nil {
		say("ディスク %s で入れました。", "Installed, with a %s disk.", humanSize(size))
	}
	return err
}

// removeVM: the old disk, UEFI variables and TPM go; the proot mode's files too when switching from it.
func removeVM(c *config) {
	for _, p := range []string{c.disk(), c.disk() + ".part", c.efivars(), c.tpmDir()} {
		os.RemoveAll(p)
	}
	if fi, err := os.Stat(filepath.Join(c.data, "rootfs")); err == nil && fi.IsDir() {
		say("前の OS（proot）のファイルを削除中…", "Removing the previous (proot) OS files…")
		_ = filepath.Walk(filepath.Join(c.data, "rootfs"), func(p string, info os.FileInfo, err error) error {
			if err == nil && info.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
		os.RemoveAll(filepath.Join(c.data, "rootfs"))
	}
	os.Remove(c.osFile())
}

// download: fetch the image into .ashikavm/cache, checking the published checksum on the way.
func download(c *config, img osImage) (string, error) {
	file := filepath.Base(img.url)
	sums, err := fetchText(img.sumURL)
	if err != nil {
		return "", err
	}
	want, err := expectedSum(sums, file)
	if err != nil {
		return "", err
	}
	var h hash.Hash = sha256.New()
	if len(want) == 128 {
		h = sha512.New()
	}
	dst := filepath.Join(c.cache, "image")
	os.Remove(dst)
	part := dst + ".part"

	say("ダウンロード中: %s", "Downloading %s", img.url)
	f, err := os.Create(part)
	if err != nil {
		return "", err
	}
	pr := &progress{}
	// a dropped connection continues where it stopped (Range), up to 6 tries
	for try := 1; ; try++ {
		err = fetchInto(c, img.url, f, h, pr)
		if err == nil {
			break
		}
		if try >= 6 {
			f.Close()
			os.Remove(part)
			return "", err
		}
		warn("ダウンロードが途切れました（%v）。続きから取り直します…", "The download broke off (%v). Continuing…", err)
		time.Sleep(time.Duration(try*3) * time.Second)
	}
	if err := f.Close(); err != nil {
		os.Remove(part)
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(part)
		return "", fmt.Errorf(t("チェックサムが合いません（%s）", "checksum mismatch (%s)"), file)
	}
	say("チェックサムを確認しました。", "Checksum verified.")
	if err := os.Rename(part, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// fetchInto: GET url into f from where f ends now (Range), feeding the hash on the way.
// A server that ignores Range sends everything again: then f and the hash start over.
func fetchInto(c *config, url string, f *os.File, h hash.Hash, pr *progress) error {
	client := *httpClient
	client.Timeout = 2 * time.Hour
	req, err := newRequest(url)
	if err != nil {
		return err
	}
	if pr.done > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", pr.done))
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusPartialContent && pr.done > 0:
	case res.StatusCode == http.StatusOK:
		if pr.done > 0 { // no Range: start over
			if err := f.Truncate(0); err != nil {
				return err
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			h.Reset()
			pr.done = 0
		}
		pr.total = res.ContentLength
		if _, free := fsSpace(c.data); res.ContentLength > 0 && free > 0 && res.ContentLength*3 > free {
			return errors.New(t("ディスクの空きが足りません", "not enough free disk space"))
		}
	default:
		return fmt.Errorf("%s: HTTP %d", url, res.StatusCode)
	}
	_, err = io.Copy(io.MultiWriter(f, h, pr), res.Body)
	if err == nil && pr.total > 0 && pr.done < pr.total {
		err = io.ErrUnexpectedEOF
	}
	return err
}

type progress struct {
	total, done int64
	last        time.Time
}

func (p *progress) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if time.Since(p.last) > 3*time.Second || (p.total > 0 && p.done == p.total) {
		p.last = time.Now()
		if p.total > 0 {
			fmt.Printf("  %3d%%  %s / %s\r\n", p.done*100/p.total, humanSize(p.done), humanSize(p.total))
		} else {
			fmt.Printf("  %s\r\n", humanSize(p.done))
		}
	}
	return len(b), nil
}

func humanSize(n int64) string {
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%d MB", n/mib)
	}
	return fmt.Sprintf("%d KB", n/1024)
}

// growDisk: when the plan's disk got bigger, make the virtual disk bigger too (never smaller).
// cloud-init grows the partition and file system on the next boot.
func growDisk(c *config) {
	info, err := imageInfo(c.disk())
	if err != nil {
		return
	}
	want := c.targetDiskSize()
	if want > info.VirtualSize+gib {
		if err := run("qemu-img", "resize", "-q", "-f", "qcow2", c.disk(), fmt.Sprint(want)); err == nil {
			say("ディスクを %s に広げました。", "Disk grown to %s.", humanSize(want))
		}
	}
}

// firmware files: QEMU's own edk2 builds, then the distribution's OVMF / AAVMF packages.
func firmware(c *config, secure bool) (code, vars string) {
	var codes, varss []string
	if c.arch == "arm64" {
		codes = []string{"/usr/share/qemu/edk2-aarch64-code.fd", "/usr/share/AAVMF/AAVMF_CODE.fd"}
		varss = []string{"/usr/share/qemu/edk2-arm-vars.fd", "/usr/share/AAVMF/AAVMF_VARS.fd"}
	} else {
		if secure {
			codes = append(codes, "/usr/share/qemu/edk2-x86_64-secure-code.fd", "/usr/share/OVMF/OVMF_CODE.secboot.fd")
		}
		codes = append(codes, "/usr/share/qemu/edk2-x86_64-code.fd", "/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/OVMF/OVMF_CODE_4M.fd")
		varss = []string{"/usr/share/qemu/edk2-i386-vars.fd", "/usr/share/OVMF/OVMF_VARS.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"}
	}
	for _, p := range codes {
		if _, err := os.Stat(p); err == nil {
			code = p
			break
		}
	}
	for _, p := range varss {
		if _, err := os.Stat(p); err == nil {
			vars = p
			break
		}
	}
	return
}

func needsUEFI(c *config, distro string) bool { return c.arch == "arm64" || distro == windowsDistro }

func newEFIVars(c *config) error {
	_, vars := firmware(c, false)
	if vars == "" {
		return errors.New(t("UEFI のファームウェアが見つかりません", "UEFI firmware not found"))
	}
	b, err := os.ReadFile(vars)
	if err != nil {
		return err
	}
	return os.WriteFile(c.efivars(), b, 0o644)
}

// windowsISO: the installer the customer put in iso/ (or AVM_ISO_URL, downloaded once).
func windowsISO(c *config) (string, error) {
	if isos := isoFiles(c); len(isos) > 0 {
		return isos[0], nil
	}
	if c.isoURL == "" {
		return "", nil
	}
	if !strings.HasPrefix(c.isoURL, "https://") {
		return "", errors.New("AVM_ISO_URL: https:// only")
	}
	_ = os.MkdirAll(c.isoDir, 0o755)
	dst := filepath.Join(c.isoDir, "windows.iso")
	say("Windows のインストーラーをダウンロード中…", "Downloading the Windows installer…")
	client := *httpClient
	client.Timeout = 6 * time.Hour
	req, _ := newRequest(c.isoURL)
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("AVM_ISO_URL: HTTP %d", res.StatusCode)
	}
	f, err := os.Create(dst + ".part")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(io.MultiWriter(f, &progress{total: res.ContentLength}), res.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst + ".part")
		return "", err
	}
	return dst, os.Rename(dst+".part", dst)
}

// isoFiles: iso/*.iso, the installer first and the VirtIO driver disc (virtio-win*.iso) last.
func isoFiles(c *config) []string {
	m, _ := filepath.Glob(filepath.Join(c.isoDir, "*.iso"))
	sort.Slice(m, func(i, j int) bool {
		vi := strings.HasPrefix(strings.ToLower(filepath.Base(m[i])), "virtio")
		vj := strings.HasPrefix(strings.ToLower(filepath.Base(m[j])), "virtio")
		if vi != vj {
			return vj
		}
		return m[i] < m[j]
	})
	return m
}
