# AshikaVM 仕様（v0.1.0・確認用）

2026-12-04 の聞き取りで決めた内容と、作ってみて分かったこと。

## 決めたこと

| 項目 | 決定 |
|---|---|
| 動かす場所 | ASHIKA のパネル（守りが固い）で動くことを前提に、同じ Egg が本家 Pterodactyl・Pelican でも動く |
| 仕組み | proot で root のふり（`apt install` などがそのまま使える） |
| CPU | amd64・arm64。riscv64 は試験版（下を参照） |
| 公開 | GitHub で公開、MIT。イメージは `ghcr.io/akshrk-dev/ashikavm` |
| OS | images.linuxcontainers.org の一覧から自動（今は 21 種類）。動かないもの（NixOS・OpenWrt）は除く |
| OS の選び方 | パネルの変数（OS・OS version）。既定は Ubuntu の最新 LTS。OS を空にするとコンソールで番号から選ぶ |
| 操作 | パネルのコンソール（必ず）。SSH は使うときだけ（`ashikavm ssh on`）。ブラウザの端末は入れない |
| systemd | 軽い代わり（systemctl・journalctl）を自作 |
| GUI | 入れたい人だけ（`ashikavm gui install`、Xfce + VNC） |
| コマンド | 状態・ポート・バックアップと戻し・入れ直しと OS の切り替え |
| 自動起動 | `systemctl enable` したサービスと `/etc/ashikavm/boot.sh` |
| 言葉 | 日本語（既定）と英語（変数 `AVM_LANG`） |

## 軽くするためにしたこと

- 動き続けるのは **起動スクリプト（BusyBox の sh）と proot だけ**。あとはお客様のシェルとサービス。
- 管理のプログラム（systemctl・ashikavm）は **常駐しない**。呼んだときだけ動くシェルスクリプト。
- 待っている間に何かを確かめに行く処理（ポーリング）は **一つもない**。
- proot は **seccomp** で、パスに関わるシステムコールだけを横取りする（すべてを横取りするより大幅に軽い）。
- `MALLOC_ARENA_MAX=2` で、glibc のプログラムがスレッドごとにメモリを確保しすぎないようにする。
- apt は説明文の翻訳を取らない。パッケージを入れたときに勝手にサービスを起動しない（`policy-rc.d`）。
- `enable` していないサービスは起動しない（パッケージが入れた自動起動の印は無視する）。
- バックアップは 1 スレッドで圧縮する（サーバーの CPU の上限を超えない）。
- イメージは Alpine + proot + GNU tar・xz・zstd・curl だけ。proot は公式のソースから自分たちでビルドする。

## テストの結果（2026-12-04、GitHub Actions）

21 種類 × amd64・arm64 の 42 通りを、ASHIKA のパネルと同じ縛り（root なし・権限なし・読み取り専用・メモリ 512MB・CPU 1）で通しで試して、すべて合格。

| 項目 | 結果 |
|---|---|
| 待っている間の CPU | 0% |
| 動いているプロセス | 5（起動スクリプト・proot・init・シェル・あと1つ） |
| 待っている間のメモリ（サーバー全体） | busybox 2MB、Alpine 3MB、Void 26MB、Debian 38MB、Fedora 38MB、Ubuntu 60MB、Arch 85〜96MB、CachyOS 109MB |
| 初回（ダウンロードと展開） | 2〜40 秒 |
| 2 回目からの起動 | 1〜2 秒 |
| イメージの大きさ | 約 8MB（amd64・arm64 とも） |

## パネルからの設定（ASHIKA の購入画面など）

起動のたびに `guest/provision` が、パネルから渡された次の値を中に反映する（パスワードの類いは反映したあと環境から消す）。

| 変数 | 内容 |
|---|---|
| `AVM_ROOT_PASSWORD_HASH` | root のパスワード。パネルでハッシュ（`$6$`）にしたものだけを受け取る。値が変わったときだけ反映するので、中で `passwd` で変えたものは残る |
| `AVM_SSH_KEYS` | root の公開鍵（1行に1つ）。無いものだけ `authorized_keys` に足す |
| `AVM_SSH=1` | 初めての起動で、メインのポート（`SERVER_PORT`）で SSH（dropbear）を起動する。あとで `ashikavm ssh off` にしたら、そのまま |
| `AVM_GUI=1` | 初めての起動で、デスクトップ（Xfce + VNC）を入れて2つ目のポート（`SERVER_PORTS` の2番目）で起動する |
| `AVM_VNC_PASSWD_HEX` | VNC のパスワード（`vncpasswd -f` の形の16進） |

パッケージを入れる作業（SSH・デスクトップ）は裏で動くので、コンソールはすぐ使える。

## 中から見えるメモリ・CPU（lib/procfs.sh）

`top`・`free`・`uptime`・`htop` などが、ホスト全体ではなくこのサーバーの分を出すように、`/proc/meminfo`・`/proc/stat`・`/proc/uptime`・`/proc/loadavg`・`/proc/cpuinfo`・`/sys/devices/system/cpu/online` を、このコンテナの上限と使用量（cgroup v2）から作ったものに差し替える（LXCFS と同じ考え方）。外側の小さなループが3秒ごとに書き直す。

- メモリ: 合計は `memory.max`、使用・キャッシュ・空きは `memory.current` と `memory.stat` から。スワップはパネルでは 0。
- CPU: 数は CPU の上限（`cpu.max`）の切り上げ。使用率は `cpu.stat` から。
- 稼働時間はこのコンテナが起動してから。負荷（load average）はこの中の実行中の処理の数から、カーネルと同じ式で。
- `nproc` だけは、CPU の割り当て（affinity）を直接見るので、ホストの数のまま。

## RISC-V（riscv64・試験版）

公式の proot は RISC-V に対応していないので、AshikaVM が対応させた（`proot/riscv64.patch`、riscv64 のイメージを作るときだけ当てる。amd64・arm64 は公式のまま）。

- もとは proot の未取り込みの提案（proot-me/proot#375）。一行ずつ確かめて、v5.5.0 に合わせて直した。
- RISC-V の Linux では、システムコールの入口で 1 つ目の引数（orig_a0）をふつうの方法では書き換えられない。提案はカーネルに手を入れて動かしていたが、AshikaVM の版は **Linux 6.16 で入った PTRACE_SET_SYSCALL_INFO** で書き換えるので、カーネルはそのままでよい。
- そのため **Linux 6.16 以上が必要**。古いカーネルでは、起動のときにその旨を出して止まる。
- テストは GitHub の上で、RISC-V の仮想マシン（Ubuntu 26.04・Linux 7.0、エミュレーション）の中で、ほかと同じ縛りのコンテナで行う（Alpine・Ubuntu）。実機では試していない。
- 結果（2026-12-05）: Alpine v3.25 と Ubuntu 24.04 で全項目合格（インストール・パッケージ・systemctl・SSH・バックアップ・停止・再起動）。待っている間のメモリは Alpine 3MB、Ubuntu 51MB、CPU 0%。エミュレーションなので時間の数字は実機より大幅に遅い。
- RISC-V 向けに用意されている OS は、今は Alpine・Arch・Debian・Ubuntu（24.04 まで）。

## わかっている問題

- 以前は、バックアップなどの再起動で中の Linux がまれに終わらないことがあった（proot が止めたままの処理を待ち続けていた）。今は外側（起動スクリプト）が proot の下の処理を全部終わらせるので起きない（直したあと 42 通りを 4 回続けて合格）。
- **SSH**: dropbear がパッケージにない OS（Rocky・Alma・CentOS・Oracle・openEuler・ALT・Plamo・Slackware・busybox）では `ashikavm ssh on` が使えない（EPEL などを足せば入る）。Ubuntu・Debian・Fedora・Arch・Alpine・Void・Kali などは使える。

## できないこと（proot の限り）

- **本物の systemd・カーネルモジュール・Docker・マウント**は使えない（root は「ふり」で、コンテナの外の権限はない）。
- **ポートは、パネルで割り当てたものだけ**外から届く。
- ファイルの読み書きが多い処理（コンパイル・`apt` など）は、proot の分だけ遅くなる（どれくらいかはテストの結果で確かめる）。待っている間は影響しない。
- サービスの `User=`（別のユーザーで動かす）は効かない。すべて root のふりで動く。
- **デスクトップ（GUI）は一般ユーザーで動く**（コンテナの本当のユーザー番号と同じユーザー。Ubuntu なら `ubuntu`、無い OS では `desktop` を作る）。デスクトップの D-Bus が「root のふり」を受け付けないため（カーネルが、ふりの番号の資格情報の送信を断る）。デスクトップの中から `su` で root にはなれないので、root の作業は SSH かコンソールで行う。
- **中のユーザーどうしは分けられない**。`useradd` で作ったユーザーも、実際には同じ1つのユーザーで動くので、root のファイル（`/etc/shadow` など）やほかの処理の環境変数も読める。1台を何人かで分けて使う用途には向かない。
- 中で入れているパッケージの処理（`apt` など）の途中でサーバーを止めると、次に入れるときに続きから片付けてから入れる（`dpkg --configure -a`）。
- socket・timer のユニット、依存関係（`After=` など）は扱わない。
- 32 ビットのプログラムは動かない場合がある。

## 未決（確認してほしいこと）

1. **Egg の作者のメールアドレス**: 仮に `ashika@ashikanw.com` にしてある。正しいものを。
2. **停止のしかた**: パネルの停止は `^C`（SIGINT）。サービスをきれいに止めてから終わる。コンソールで `exit` しても同じように止まる。
3. **ASHIKA のパネルでの提供**: プラン・価格・ソフトウェアの一覧への登録（まだしていない）。

## ファイル

- `egg-ashikavm.json` … Egg（PTDL_v2）
- `Dockerfile` … イメージ（proot をソースからビルド）
- `image/bin/ashikavm-start` … 起動（OS を入れる・依頼の処理・停止）
- `image/lib/` … OS の一覧・入れる・バックアップ
- `image/guest/` … ゲストの中で使うもの（init・ashikavm・systemctl・journalctl）
- `tests/smoke.sh` … 1 つの OS を、ASHIKA のパネルと同じ縛りで通しで試す
- `proot/riscv64.patch` … proot の RISC-V 対応（riscv64 のときだけ当てる）
- `tests/riscv64-vm.sh` … RISC-V の仮想マシンの中で smoke.sh を動かす
- `branding/` … BuiltByBit などに載せる画像（カバー 2048×1024・バナー・アイコン、2 倍サイズつき）。`cover.html` が元で、`?v=cover|banner|icon` で切り替えて書き出す
- `.github/workflows/build.yml` … lint → 21 種類 × amd64・arm64 のテスト・riscv64 の仮想マシンでのテスト → イメージの公開
