package main

// The cloud-init disc (NoCloud, volume label "cidata"), written again at every start.
// cloud-init uses it on the first boot (host name, root password and keys, the AshikaVM agent);
// after that the agent reads ashikavm/settings from it at every boot, so changes in the panel reach the guest.

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed guest/ashikavm-agent
var agentScript string

//go:embed guest/ashikavm
var cliScript string

//go:embed guest/ashikavm-agent.service
var agentUnit string

//go:embed guest/ashikavm-agent.openrc
var agentOpenRC string

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// sshKeys: the panel's keys, one per line, nothing else.
func sshKeys(text string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") && (strings.HasPrefix(l, "ssh-") || strings.HasPrefix(l, "ecdsa-") || strings.HasPrefix(l, "sk-")) {
			out = append(out, l)
		}
	}
	return out
}

func makeSeed(c *config, st osState) (string, error) {
	dir := filepath.Join(c.runDir, "seed")
	os.RemoveAll(dir)
	if err := os.MkdirAll(filepath.Join(dir, "ashikavm"), 0o700); err != nil {
		return "", err
	}
	keys := sshKeys(c.sshKeys)
	gui, auto := "0", "0"
	if c.gui {
		gui = "1"
	}
	if c.autologin {
		auto = "1"
	}
	settings := fmt.Sprintf("PASSWORD_HASH=%s\nKEYS_B64=%s\nGUI=%s\nAUTOLOGIN=%s\nAVM_LANG=%s\n",
		shQuote(c.pwHash), shQuote(base64.StdEncoding.EncodeToString([]byte(strings.Join(keys, "\n")))), gui, auto, lang)

	root := map[string]any{"name": "root", "lock_passwd": c.pwHash == ""}
	if c.pwHash != "" {
		root["hashed_passwd"] = c.pwHash
	}
	if len(keys) > 0 {
		root["ssh_authorized_keys"] = keys
	}
	sshdConf := "PermitRootLogin prohibit-password\n"
	if c.pwHash != "" {
		sshdConf = "PermitRootLogin yes\nPasswordAuthentication yes\n"
	}
	userData := map[string]any{
		"hostname":         c.hostname,
		"manage_etc_hosts": true,
		"disable_root":     false,
		"ssh_pwauth":       c.pwHash != "",
		"users":            []any{"default", root},
		"packages":         []string{"qemu-guest-agent"},
		"write_files": []map[string]any{
			{"path": "/usr/local/sbin/ashikavm-agent", "permissions": "0755", "content": agentScript},
			{"path": "/usr/local/bin/ashikavm", "permissions": "0755", "content": cliScript},
			{"path": "/etc/systemd/system/ashikavm-agent.service", "permissions": "0644", "content": agentUnit},
			{"path": "/usr/local/share/ashikavm/ashikavm-agent.openrc", "permissions": "0755", "content": agentOpenRC},
			{"path": "/etc/ssh/sshd_config.d/01-ashikavm.conf", "permissions": "0644", "content": sshdConf},
		},
		"runcmd": []any{[]string{"/usr/local/sbin/ashikavm-agent", "firstboot"}},
	}
	ud, err := json.MarshalIndent(userData, "", " ")
	if err != nil {
		return "", err
	}
	files := map[string]string{
		"meta-data":               fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", st.Instance, c.hostname),
		"user-data":               "#cloud-config\n" + string(ud) + "\n",
		"ashikavm/settings":       settings,
		"ashikavm/ashikavm-agent": agentScript,
		"ashikavm/ashikavm":       cliScript,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			return "", err
		}
	}
	iso := filepath.Join(c.runDir, "seed.iso")
	os.Remove(iso)
	out, err := exec.Command("xorriso", "-as", "mkisofs", "-quiet", "-o", iso, "-V", "cidata", "-J", "-R", dir).CombinedOutput()
	os.RemoveAll(dir)
	if err != nil {
		return "", fmt.Errorf("xorriso: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return iso, nil
}
