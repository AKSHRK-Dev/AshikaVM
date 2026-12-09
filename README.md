# AshikaVM

Pterodactyl・Pelican・ASHIKA のサーバーの中で、Ubuntu・Debian・Alpine・Arch・Fedora・Rocky など 20 種類以上の Linux を、root として使えるようにする Egg です。

- **特別な権限は要りません。** root ではないコンテナ・権限をすべて外したコンテナ・読み取り専用のイメージ（ASHIKA のパネルの条件）でも動きます。
- **軽さを最優先にしています。** 動き続けるのは、小さな起動スクリプト（BusyBox の sh）と proot だけです。待っている間は CPU をほとんど使いません。
- **OS は公式のイメージから入れます。** [images.linuxcontainers.org](https://images.linuxcontainers.org)（LXC・Incus の公式）から、チェックサムを確かめてから展開します。新しいバージョンも自動で選べるようになります。
- **amd64 と arm64** に対応しています。**riscv64 は試験版**です（Linux 6.16 以上が必要）。

- **KVM モード（イメージ `ghcr.io/akshrk-dev/ashikavm:kvm`）。** サーバーで `/dev/kvm` が使えれば、OS を本物の仮想マシン（QEMU + KVM）として動かします。各 OS の公式クラウドイメージから入れ、Windows（ISO はご自身で）も動きます。

> English summary below.

## 使い方

1. `egg-ashikavm.json` をパネルに取り込みます（Pterodactyl: Nests → Import Egg）。
2. サーバーを作り、「OS」と「OS version」を決めます（既定は Ubuntu の最新 LTS）。「OS」を空にすると、初回の起動でコンソールに一覧が出て、番号で選べます。
3. 起動すると OS がダウンロードされ、コンソールがそのままシェルになります。

```sh
apt update && apt install -y nginx     # root としてそのまま入れられる
systemctl enable --now nginx           # サービス（サーバーの起動のたびに自動で動く）
ashikavm help                          # AshikaVM のコマンド
```

## AshikaVM のコマンド

| コマンド | 内容 |
|---|---|
| `ashikavm status` | OS・メモリ・CPU・ディスクと、動いているサービス |
| `ashikavm ports` | 待ち受けているポートとプログラム、外から届くポート |
| `ashikavm os list [名前]` | 入れられる OS とバージョン |
| `ashikavm reinstall 名前 [版]` | 全部消して別の OS を入れる（名前の入力で確認） |
| `ashikavm backup [名前]` / `backups` / `restore ファイル` / `backup-delete ファイル` | まるごとのバックアップ（作る・戻すときは一度再起動） |
| `ashikavm ssh on [ポート]` / `off` | SSH（dropbear）。オンの間だけ動く |
| `ashikavm gui install` / `start ポート` / `stop` | Xfce のデスクトップを VNC で（任意。使う間はメモリを多く使う） |
| `ashikavm reboot` / `poweroff` | 再起動・停止 |

サービスは `systemctl start|stop|restart|status|enable|disable NAME`、ログは `journalctl -u NAME`。起動のたびに動かしたいものは `/etc/ashikavm/boot.sh` に書けます。

## KVM モード

イメージに `ghcr.io/akshrk-dev/ashikavm:kvm` を選び、コンテナに `/dev/kvm` を渡すと（Pterodactyl では Wings 側の対応が必要）、次の OS は仮想マシンとして動きます。それ以外の OS と、すでに proot で入っている OS は proot のままです（入れ直すと切り替わります）。

| OS | 入れ方 |
|---|---|
| Ubuntu・Debian・Fedora・Rocky Linux・AlmaLinux・CentOS Stream・Arch Linux・Alpine Linux・openSUSE | 公式のクラウドイメージ（チェックサムを確かめてから） |
| Windows 10・11・Server | `iso` フォルダに置いた ISO（または変数 `AVM_ISO_URL`）から。UEFI・TPM 2.0 付き。ライセンスはご自身で |

- 1つ目のポートは SSH（Windows はリモートデスクトップ）、2つ目は画面（VNC）、3つ目からは中の同じ番号へ（TCP・UDP）。
- root のパスワード・SSH 鍵・ホスト名はパネルの変数から。コンソールは root で自動ログイン（`AVM_CONSOLE_AUTOLOGIN=0` で無効）。
- ディスクは `AVM_DISK_SIZE`（既定はサーバーの容量の 85%）。プランを大きくすると、次の起動で広がります。
- 中の `ashikavm` コマンド: `status`・`ports`・`backup [名前]`（止めずに）・`backups`・`restore 名前`・`backup-delete 名前`・`reinstall [OS [版]]`。
- 動き続けるのは QEMU と小さな管理プログラム（Go）だけです。

## 仕組み

```
コンテナ（root ではない・権限なし）
└─ ashikavm-start（BusyBox sh）… OS を入れる・バックアップなど・停止の処理
   └─ proot（-0: root のふり、seccomp で必要な呼び出しだけ横取り）
      └─ init … 有効にしたサービスと boot.sh を起動
         └─ bash（コンソール）
```

詳しい仕様と、できないことは [docs/SPEC.md](docs/SPEC.md) にあります。

## English

AshikaVM is a Pterodactyl / Pelican egg that runs a full Linux userland (Ubuntu, Debian, Alpine, Arch, Fedora, Rocky, AlmaLinux, openSUSE, Void, Kali, Devuan and more — whatever images.linuxcontainers.org builds) as a fake root under proot. It needs no privileges and works in locked-down containers (non-root user, all capabilities dropped, read-only image). Only two small processes run besides your own programs. Includes a lightweight `systemctl`/`journalctl` stand-in, whole-system backups, OS switching, on-demand SSH (dropbear) and an optional Xfce/VNC desktop. Set `AVM_LANG=en` for English messages. MIT licensed.

KVM mode (image tag `kvm`): when the container is given `/dev/kvm`, Ubuntu, Debian, Fedora, Rocky, AlmaLinux, CentOS Stream, Arch, Alpine and openSUSE run as real virtual machines (QEMU + KVM) from their official cloud images, and Windows from your own ISO (UEFI, TPM 2.0). SSH on the first port (RDP for Windows), VNC on the second, the rest forwarded; live backups, restore and reinstall from the `ashikavm` command inside.

## License

MIT
