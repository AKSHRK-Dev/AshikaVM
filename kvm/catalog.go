package main

// The operating systems a KVM virtual machine can start from: each distribution's own official cloud image
// (made for virtual machines, with cloud-init), checked against the checksum file the distribution publishes.
// Release names follow the panel (the names images.linuxcontainers.org uses, e.g. "noble", "trixie", "3.25"),
// and plain version numbers work too ("24.04", "13").

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type osImage struct {
	url    string
	sumURL string
}

type distroDef struct {
	label   string
	auto    string // release used for "auto"
	arches  []string
	resolve func(rel, arch string) (osImage, error)
}

const windowsDistro = "windows"

var distros = map[string]distroDef{
	"ubuntu":      {"Ubuntu", "resolute", []string{"amd64", "arm64"}, ubuntuImage},
	"debian":      {"Debian", "trixie", []string{"amd64", "arm64"}, debianImage},
	"fedora":      {"Fedora", "auto", []string{"amd64", "arm64"}, fedoraImage},
	"rockylinux":  {"Rocky Linux", "10", []string{"amd64", "arm64"}, rockyImage},
	"almalinux":   {"AlmaLinux", "10", []string{"amd64", "arm64"}, almaImage},
	"centos":      {"CentOS Stream", "10-Stream", []string{"amd64", "arm64"}, centosImage},
	"archlinux":   {"Arch Linux", "current", []string{"amd64"}, archImage},
	"alpine":      {"Alpine Linux", "auto", []string{"amd64", "arm64"}, alpineImage},
	"opensuse":    {"openSUSE", "tumbleweed", []string{"amd64", "arm64"}, opensuseImage},
	windowsDistro: {"Windows", "11", []string{"amd64"}, nil},
}

func supported(distro string) bool {
	d, ok := distros[distro]
	if !ok {
		return false
	}
	for _, a := range d.arches {
		if a == goArch() {
			return true
		}
	}
	return false
}

func supportedNames() []string {
	var out []string
	for name := range distros {
		if supported(name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func cpuName(arch string) string {
	if arch == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}

var httpClient = &http.Client{Timeout: 60 * time.Second}

func newRequest(url string) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "AshikaVM/"+version)
	return req, nil
}

func httpGet(url string) (*http.Response, error) {
	req, err := newRequest(url)
	if err != nil {
		return nil, err
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", url, res.StatusCode)
	}
	return res, nil
}

// fetchText: a small text file (directory listing, checksum file), at most 8 MB.
func fetchText(url string) (string, error) {
	res, err := httpGet(url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	return string(b), err
}

var hrefRe = regexp.MustCompile(`href="([^"?#]+)"`)

// listDir: the names an HTML directory listing links to, matching re.
func listDir(url string, re *regexp.Regexp) ([]string, error) {
	text, err := fetchText(url)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range hrefRe.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if i := strings.LastIndex(strings.TrimSuffix(name, "/"), "/"); i >= 0 {
			name = name[i+1:]
		}
		if re.MatchString(name) && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: %s", url, t("見つかりません", "nothing found"))
	}
	return out, nil
}

var numRe = regexp.MustCompile(`\d+|\D+`)

// versionLess compares names with numbers in them the way people read them ("3.9" < "3.10").
func versionLess(a, b string) bool {
	pa, pb := numRe.FindAllString(a, -1), numRe.FindAllString(b, -1)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] == pb[i] {
			continue
		}
		na, ea := strconv.Atoi(pa[i])
		nb, eb := strconv.Atoi(pb[i])
		if ea == nil && eb == nil {
			return na < nb
		}
		return pa[i] < pb[i]
	}
	return len(pa) < len(pb)
}

func newest(names []string) string {
	sort.Slice(names, func(i, j int) bool { return versionLess(names[i], names[j]) })
	return names[len(names)-1]
}

var ubuntuNames = map[string]string{"22.04": "jammy", "24.04": "noble", "26.04": "resolute"}

func ubuntuImage(rel, arch string) (osImage, error) {
	if n, ok := ubuntuNames[strings.TrimSuffix(rel, " LTS")]; ok {
		rel = n
	}
	if !regexp.MustCompile(`^[a-z]+$`).MatchString(rel) {
		return osImage{}, fmt.Errorf("ubuntu %q", rel)
	}
	dir := fmt.Sprintf("https://cloud-images.ubuntu.com/%s/current/", rel)
	return osImage{dir + fmt.Sprintf("%s-server-cloudimg-%s.img", rel, arch), dir + "SHA256SUMS"}, nil
}

var debianNumbers = map[string]string{"bookworm": "12", "trixie": "13", "forky": "14"}

func debianImage(rel, arch string) (osImage, error) {
	num, name := rel, rel
	if n, ok := debianNumbers[rel]; ok {
		num = n
	} else {
		name = ""
		for k, v := range debianNumbers {
			if v == rel {
				name = k
			}
		}
		if name == "" {
			return osImage{}, fmt.Errorf("debian %q", rel)
		}
	}
	dir := fmt.Sprintf("https://cloud.debian.org/images/cloud/%s/latest/", name)
	return osImage{dir + fmt.Sprintf("debian-%s-generic-%s.qcow2", num, arch), dir + "SHA512SUMS"}, nil
}

func fedoraImage(rel, arch string) (osImage, error) {
	const base = "https://dl.fedoraproject.org/pub/fedora/linux/releases/"
	try := []string{rel}
	if rel == "auto" || rel == "" {
		names, err := listDir(base, regexp.MustCompile(`^\d+/?$`))
		if err != nil {
			return osImage{}, err
		}
		var nums []int
		for _, n := range names {
			v, _ := strconv.Atoi(strings.TrimSuffix(n, "/"))
			nums = append(nums, v)
		}
		sort.Sort(sort.Reverse(sort.IntSlice(nums)))
		try = nil
		for i := 0; i < len(nums) && i < 3; i++ {
			try = append(try, strconv.Itoa(nums[i]))
		}
	}
	var last error
	for _, r := range try {
		dir := fmt.Sprintf("%s%s/Cloud/%s/images/", base, r, cpuName(arch))
		imgs, err := listDir(dir, regexp.MustCompile(`^Fedora-Cloud-Base-Generic.*\.qcow2$`))
		if err != nil {
			last = err
			continue
		}
		sums, err := listDir(dir, regexp.MustCompile(`CHECKSUM$`))
		if err != nil {
			last = err
			continue
		}
		// the listing and the checksum from the main server, the image itself through the mirrors
		mirror := strings.Replace(dir, "https://dl.fedoraproject.org/", "https://download.fedoraproject.org/", 1)
		return osImage{mirror + newest(imgs), dir + sums[0]}, nil
	}
	return osImage{}, last
}

func rockyImage(rel, arch string) (osImage, error) {
	rel = strings.SplitN(rel, ".", 2)[0]
	u := fmt.Sprintf("https://dl.rockylinux.org/pub/rocky/%s/images/%s/Rocky-%s-GenericCloud-Base.latest.%s.qcow2", rel, cpuName(arch), rel, cpuName(arch))
	return osImage{u, u + ".CHECKSUM"}, nil
}

func almaImage(rel, arch string) (osImage, error) {
	rel = strings.SplitN(rel, ".", 2)[0]
	dir := fmt.Sprintf("https://repo.almalinux.org/almalinux/%s/cloud/%s/images/", rel, cpuName(arch))
	return osImage{dir + fmt.Sprintf("AlmaLinux-%s-GenericCloud-latest.%s.qcow2", rel, cpuName(arch)), dir + "CHECKSUM"}, nil
}

func centosImage(rel, arch string) (osImage, error) {
	n := strings.TrimSuffix(strings.ToLower(rel), "-stream")
	if _, err := strconv.Atoi(n); err != nil {
		return osImage{}, fmt.Errorf("centos %q", rel)
	}
	u := fmt.Sprintf("https://cloud.centos.org/centos/%s-stream/%s/images/CentOS-Stream-GenericCloud-%s-latest.%s.qcow2", n, cpuName(arch), n, cpuName(arch))
	return osImage{u, u + ".SHA256SUM"}, nil
}

func archImage(_, _ string) (osImage, error) {
	u := "https://geo.mirror.pkgbuild.com/images/latest/Arch-Linux-x86_64-cloudimg.qcow2"
	return osImage{u, u + ".SHA256"}, nil
}

func alpineImage(rel, arch string) (osImage, error) {
	const base = "https://dl-cdn.alpinelinux.org/alpine/"
	rel = strings.TrimPrefix(rel, "v")
	if rel == "auto" || rel == "" {
		names, err := listDir(base, regexp.MustCompile(`^v\d+\.\d+/?$`))
		if err != nil {
			return osImage{}, err
		}
		rel = strings.TrimSuffix(strings.TrimPrefix(newest(names), "v"), "/")
	}
	if !regexp.MustCompile(`^\d+\.\d+$`).MatchString(rel) {
		return osImage{}, fmt.Errorf("alpine %q", rel)
	}
	firmware := "bios"
	if arch == "arm64" {
		firmware = "uefi"
	}
	dir := fmt.Sprintf("%sv%s/releases/cloud/", base, rel)
	// names differ between releases: alpine-3.25.0-x86_64-cloudinit-r0.qcow2 (one image for both),
	// alpine-3.22.6-x86_64-bios-cloudinit-r0.qcow2, nocloud_alpine-3.20.3-x86_64-bios-cloudinit-r0.qcow2
	re := regexp.MustCompile(fmt.Sprintf(`^(nocloud_)?alpine-%s\.\d+-%s-(%s-)?cloudinit-r\d+\.qcow2$`, regexp.QuoteMeta(rel), cpuName(arch), firmware))
	imgs, err := listDir(dir, re)
	if err != nil {
		return osImage{}, err
	}
	u := dir + newest(imgs)
	return osImage{u, u + ".sha512"}, nil
}

func opensuseImage(rel, arch string) (osImage, error) {
	var dir string
	switch r := strings.ToLower(rel); {
	case r == "tumbleweed" || r == "auto" || r == "current":
		dir = "https://download.opensuse.org/tumbleweed/appliances/"
	case regexp.MustCompile(`^\d+\.\d+$`).MatchString(r):
		dir = fmt.Sprintf("https://download.opensuse.org/distribution/leap/%s/appliances/", r)
	default:
		return osImage{}, fmt.Errorf("opensuse %q", rel)
	}
	re := regexp.MustCompile(fmt.Sprintf(`Minimal-VM\.%s-.*Cloud\.qcow2$`, cpuName(arch)))
	imgs, err := listDir(dir, re)
	if err != nil {
		return osImage{}, err
	}
	// the name without a build number is the one kept pointing at the newest build
	sort.Slice(imgs, func(i, j int) bool { return len(imgs[i]) < len(imgs[j]) })
	u := dir + imgs[0]
	return osImage{u, u + ".sha256"}, nil
}

var hexRe = regexp.MustCompile(`\b[0-9a-fA-F]{64}(?:[0-9a-fA-F]{64})?\b`)

// expectedSum: the checksum of file in a checksum file (GNU "hash  name", BSD "SHA256 (name) = hash").
// A file that only has one checksum in it is taken as being for this file.
func expectedSum(text, file string) (string, error) {
	var all []string
	for _, l := range strings.Split(text, "\n") {
		h := hexRe.FindString(l)
		if h == "" {
			continue
		}
		all = append(all, h)
		for _, f := range strings.Fields(l) {
			if strings.Trim(f, "*()") == file {
				return strings.ToLower(h), nil
			}
		}
	}
	if len(all) == 1 {
		return strings.ToLower(all[0]), nil
	}
	return "", errors.New(t("チェックサムが見つかりません: ", "no checksum for ") + file)
}
