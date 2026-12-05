# AshikaVM

Pterodactyl・Pelican・ASHIKA のサーバーの中で、Ubuntu・Debian・Alpine・Arch・Fedora・Rocky など 20 種類以上の Linux を、root として使えるようにする Egg です。

- **特別な権限は要りません。** root ではないコンテナ・権限をすべて外したコンテナ・読み取り専用のイメージ（ASHIKA のパネルの条件）でも動きます。
- **軽さを最優先にしています。** 動き続けるのは、小さな起動スクリプト（BusyBox の sh）と proot だけです。待っている間は CPU をほとんど使いません。
- **OS は公式のイメージから入れます。** [images.linuxcontainers.org](https://images.linuxcontainers.org)（LXC・Incus の公式）から、チェックサムを確かめてから展開します。新しいバージョンも自動で選べるようになります。
- **amd64 と arm64** に対応しています。**riscv64 は試験版**です（Linux 6.16 以上が必要）。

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

## License

MIT
