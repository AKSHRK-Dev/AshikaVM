# AshikaVM

An egg for Pterodactyl, Pelican and ASHIKA that gives each server a full Linux system with root access: Ubuntu, Debian, Alpine, Arch, Fedora, Rocky and 20+ more distributions.

- **Real virtual machines when the node allows it.** With the `kvm` image and `/dev/kvm` passed to the container, the OS runs as a QEMU + KVM virtual machine started from the distribution's official cloud image. Windows can be installed from your own ISO.
- **No privileges needed otherwise.** Without KVM, AshikaVM runs the OS under proot as a fake root. It works in locked-down containers: a non-root user, every capability dropped and a read-only image.
- **Light.** In proot mode only a small start script (BusyBox sh) and proot keep running, and the CPU stays at 0% while idle. In KVM mode only QEMU and a small controller written in Go keep running.
- **Official images, verified.** Root file systems come from [images.linuxcontainers.org](https://images.linuxcontainers.org) and cloud images from each distribution's own servers. Every download is checked against the published checksum before it is used.
- **amd64 and arm64.** riscv64 is experimental (proot mode, Linux 6.16 or newer).

## Getting started

1. Import `egg-ashikavm.json` into your panel (Pterodactyl: Admin → Nests → Import Egg).
2. Create a server and choose the OS and OS version. The default is the latest Ubuntu LTS. Leave the OS empty to pick one from a numbered list in the console on the first start.
3. Start the server. The OS is downloaded and the console becomes its shell.

```sh
apt update && apt install -y nginx     # install packages as root
systemctl enable --now nginx           # services start again on every boot
ashikavm help                          # AshikaVM's own commands
```

## Images

| Image | What it does |
|---|---|
| `ghcr.io/akshrk-dev/ashikavm:latest` | proot mode only. About 8 MB. Works on any node. |
| `ghcr.io/akshrk-dev/ashikavm:kvm` | KVM mode when `/dev/kvm` is available, proot mode otherwise. |

## KVM mode

Choose the `kvm` image and pass `/dev/kvm` to the container. Pterodactyl's Wings does not pass devices by itself, so this needs a change on the Wings side. The OS then runs as a virtual machine:

| OS | Installed from |
|---|---|
| Ubuntu, Debian, Fedora, Rocky Linux, AlmaLinux, CentOS Stream, Arch Linux, Alpine Linux, openSUSE | The distribution's official cloud image |
| Windows 10, 11, Server | An ISO you put in the `iso` folder, or the URL in `AVM_ISO_URL`. UEFI and TPM 2.0 are provided. Bring your own license. |

- The first port is SSH (Remote Desktop for Windows), the second is the screen over VNC, and every further port is forwarded to the same port inside, TCP and UDP.
- The root password, SSH keys and host name come from the panel's variables. The panel console logs in as root by itself; set `AVM_CONSOLE_AUTOLOGIN=0` to ask for the password instead.
- The disk size is `AVM_DISK_SIZE` (default: 85% of the server's disk). When the plan grows, the disk grows on the next start.
- Other distributions, and every OS already installed in proot mode, keep running in proot mode. A reinstall picks the mode again. Set `AVM_MODE=proot` or `AVM_MODE=kvm` to force one.

## Commands inside

| Command | What it does |
|---|---|
| `ashikavm status` | OS, memory, CPUs, disk and ports |
| `ashikavm ports` | Which port goes where |
| `ashikavm backup [name]` | Back up the whole system without stopping it |
| `ashikavm backups` / `restore NAME` / `backup-delete NAME` | List, restore and delete backups |
| `ashikavm reinstall [OS [release]]` | Erase everything and install an OS (asks to confirm) |
| `ashikavm os list` | The operating systems you can install |

In proot mode there is also `ashikavm ssh on [port]` / `off` (SSH with dropbear, running only while on), `ashikavm gui install` (an Xfce desktop over VNC) and `ashikavm reboot` / `poweroff`. Services are managed with `systemctl start|stop|restart|status|enable|disable NAME` and their logs read with `journalctl -u NAME`. Commands in `/etc/ashikavm/boot.sh` run on every start.

## How it works

```
container (not root, no capabilities)
└─ ashikavm-start (BusyBox sh)
   ├─ KVM mode:   ashikavm-kvm (Go) → QEMU + KVM → the distribution's own init
   └─ proot mode: proot (-0: fake root, seccomp traps only the calls it must change)
                  └─ init → enabled services, boot.sh, the console shell
```

Every change is tested in GitHub Actions: 21 distributions in proot mode on amd64 and arm64, and 12 distribution releases plus a Windows machine in KVM mode, all under the same restrictions a locked-down panel uses. The full specification is in [docs/SPEC.md](docs/SPEC.md) (Japanese).

## Language

Messages are in Japanese by default. Set `AVM_LANG=en` for English.

## License

MIT
