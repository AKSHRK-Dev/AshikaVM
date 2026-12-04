# AshikaVM 仕様（v0.1.0・確認用）

2026-12-04 の聞き取りで決めた内容と、作ってみて分かったこと。

## 決めたこと

| 項目 | 決定 |
|---|---|
| 動かす場所 | ASHIKA のパネル（守りが固い）で動くことを前提に、同じ Egg が本家 Pterodactyl・Pelican でも動く |
| 仕組み | proot で root のふり（`apt install` などがそのまま使える） |
| CPU | amd64・arm64（riscv64 は下の「未決」） |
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

## わかっている問題

- **まれに、バックアップなどの再起動で中の Linux が自分で終わらないことがある**（42 通りのうち 1 通りくらい、OS は毎回違う）。パネルから止め直せば進む。原因を調べるため、終わるまでの流れを `/var/log/ashikavm/ashikavm.log` に残すようにした。最新のテストでは起きなかった。
- **SSH**: dropbear がパッケージにない OS（Rocky・Alma・CentOS・Oracle・openEuler・ALT・Plamo・Slackware・busybox）では `ashikavm ssh on` が使えない（EPEL などを足せば入る）。Ubuntu・Debian・Fedora・Arch・Alpine・Void・Kali などは使える。

## できないこと（proot の限り）

- **本物の systemd・カーネルモジュール・Docker・マウント**は使えない（root は「ふり」で、コンテナの外の権限はない）。
- **ポートは、パネルで割り当てたものだけ**外から届く。
- ファイルの読み書きが多い処理（コンパイル・`apt` など）は、proot の分だけ遅くなる（どれくらいかはテストの結果で確かめる）。待っている間は影響しない。
- サービスの `User=`（別のユーザーで動かす）は効かない。すべて root のふりで動く。
- socket・timer のユニット、依存関係（`After=` など）は扱わない。
- 32 ビットのプログラムは動かない場合がある。

## 未決（確認してほしいこと）

1. **riscv64**: proot の公式（proot-me・Termux のどちらも）が RISC-V に対応していない。似たプロジェクトは出どころの分からないビルド済みのものを使っているが、お客様のサーバーの中で動くものなので使わなかった。対応するには proot を移植する必要がある（時間がかかる）。今回は外したが、どうするか。
2. **Egg の作者のメールアドレス**: 仮に `ashika@ashikanw.com` にしてある。正しいものを。
3. **停止のしかた**: パネルの停止は `^C`（SIGINT）。サービスをきれいに止めてから終わる。コンソールで `exit` しても同じように止まる。
4. **ASHIKA のパネルでの提供**: プラン・価格・ソフトウェアの一覧への登録（まだしていない）。

## ファイル

- `egg-ashikavm.json` … Egg（PTDL_v2）
- `Dockerfile` … イメージ（proot をソースからビルド）
- `image/bin/ashikavm-start` … 起動（OS を入れる・依頼の処理・停止）
- `image/lib/` … OS の一覧・入れる・バックアップ
- `image/guest/` … ゲストの中で使うもの（init・ashikavm・systemctl・journalctl）
- `tests/smoke.sh` … 1 つの OS を、ASHIKA のパネルと同じ縛りで通しで試す
- `.github/workflows/build.yml` … lint → 21 種類 × amd64・arm64 のテスト → イメージの公開
