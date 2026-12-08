---
audience: "ネイティブパッケージで動く Agent Fleet を新しいバージョンに上げる人"
source_of_truth: "`deploy/native/af` の `update` と配布リポジトリの `install.sh` の更新タイマー（記述と実装が異なる場合は実装が正）"
---

# ネイティブパッケージを更新する

[English](update.md) | 日本語

ネイティブパッケージの新しいバージョンを取得し、Agent Fleet を再起動して適用します。更新中も `WS_DATA` のデータは保持され、必要に応じて次回起動時に新しいワークスペース用 rootfs を取得します。

## 新しいバージョンを取得する

`af update` は最新リリース、または `AF_VERSION` で固定したバージョンを取得します。SHA-256 チェックサムを検証し、現在のバージョンと並べて配置してから、シンボリックリンク `~/.local/bin/af` を更新します。Control Plane と実行中のエージェントセッションは再起動まで継続します。

```bash
af update --check   # 新しいリリースがあるかを表示する（ダウンロードしない）
af update           # 最新版（または AF_VERSION の版）を取得・検証して用意する
```

- `--yes` を付けると、取得前の確認を省きます。
- `af update` はインストーラーが作成した配置とシンボリックリンク `~/.local/bin/af` を必要とします。tar を手動で展開した場合は、[tar で入れ替える](#tar-で入れ替える)手順を使用します。

### 更新の自動取得

インストーラーは、`af update` を毎日実行して更新を取得するユーザータイマー `agent-fleet-update.timer` を有効にします。取得済みの更新は再起動すると適用されます。

- タイマーを有効にするには、`systemctl` と systemd のユーザーバスへの接続が必要です。設定に成功すると、インストーラーは `auto-update: daily 'af update' timer enabled` と表示します。
- メッセージが表示されない場合は、`af update` を手動で実行します。たとえば、WSL で systemd が無効な場合が該当します。[systemd のトラブルシューティング](service.ja.md#トラブルシューティング)を参照してください。
- インストール時に `AF_NO_AUTOUPDATE=1` を設定すると、タイマーの設定を省略できます。

タイマーを無効にするか、次回の実行時刻を確認するには、以下のコマンドを使用します。

```bash
systemctl --user disable --now agent-fleet-update.timer   # 新しいバージョンの自動取得を止める
systemctl --user list-timers agent-fleet-update.timer     # 次に動く時刻
```

## 用意したバージョンに切り替える

取得済みの更新を適用するには、Console またはシェルからメインサービスを再起動します。

| インターフェース | 操作 |
|---|---|
| Console | 新しいバージョンを取得すると、**設定 → ツールチェーン**の「**Agent Fleet の更新**」に「**再起動して適用**」が表示されます。再起動前に実行中のセッション数を表示し、確認を求めます。 |
| シェル | `systemctl --user restart agent-fleet`。フォアグラウンドで実行している場合は、Ctrl-C で停止して `af start` を再実行します。 |

![「Agent Fleet の更新」。実行中のバージョンは v0.43.0、適用待ちに v0.44.0 と「再起動で適用」のバッジがあり、「更新を適用」の行に「再起動して適用」のボタンがある](../../assets/native-update-ja-light.webp)

> [!WARNING]
> 再起動すると、Control Plane とControl Plane が管理するワークスペースが停止し、エージェントセッションが中断されます。systemd はユニットの cgroup 全体を停止します。
> 中断できるタイミングで手動で再起動してください。

## バージョンを固定する

日次タイマーは、`agent-fleet-update.service` への systemd の drop-in で固定します。`install.sh` を再実行しても消えません。

```bash
systemctl --user edit agent-fleet-update.service   # 下の 2 行を追加して保存
```

```ini
[Service]
Environment=AF_VERSION=x.y.z
```

版は先頭の `v` を付けずに書きます（`v0.43.0` ではなく `0.43.0`）。固定するのは今使っている版にしてください。古い版に固定すると、タイマーが `af` のリンクをその版へ戻し、非対応のダウングレードになります。`systemctl --user show agent-fleet-update.service -p Environment` で反映を確認できます。drop-in は `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/agent-fleet-update.service.d/` に保存されます。

`af update` は固定バージョンを取得対象とし、`af` のリンクがすでにその版を指している場合は更新を省略します。

> [!WARNING]
> `agent-fleet-update.service` 本体は編集しないでください。インストーラーは自動更新を設定するたびにこのファイルを書き直し、変更が失われます。drop-in のディレクトリは書き換えられません。

> [!NOTE]
> 固定の対象は日次タイマーだけです。`agent-fleet.service` は `af` のシンボリックリンクの指す版を起動し、`AF_VERSION` を付けずに `install.sh` を再実行すると、リンクが最新版を指します。同じ版を保つには、インストーラーの再実行時とシェルから `af update` を実行するときにも `AF_VERSION=x.y.z` を付けてください。

## tar で入れ替える

tar を手動で展開して使用している場合は、新しいアーカイブを展開し、展開先の `af` を実行します。

```bash
tar xzf agent-fleet-native-<v'>-linux-<arch>.tar.gz   # 新しいバージョンを展開する
cd agent-fleet-native-<v'>-linux-<arch> && ./af start
```

- パッケージ外の `WS_DATA` に保存された既存データを使用します。
- 起動時にデータベースを自動で移行します。**ダウングレードには対応していません**。更新前に `WS_DATA` を tar アーカイブにバックアップしてください。
- rootfs のバージョンが同じ場合は、既存の rootfs を再利用します。
- 古いパッケージが不要になったら、そのディレクトリを削除します。

## オフラインのホストを更新する

オフラインのホストに更新ファイルを転送します。

| 方法 | 内容 |
|---|---|
| rootfs 同梱パッケージ | `--bundle-rootfs` で作った `-bundle` の tar は rootfs を含むため、rootfs のダウンロードなしで起動します。 |
| rootfs の tar アーカイブ | 通常のパッケージでも、別のホストで取得した rootfs の tar を `./af start --rootfs <tar.zst>` で渡せます。同じ SHA-256 検証が適用されます。 |

- どちらの方法でも、ネットワーク接続はエージェント CLI の初回自動インストールにのみ必要です。
- CLI もオフラインで利用するには、リポジトリの Dockerfile から `BAKE_AGENT_CLIS=1` で Docker イメージをビルドします。ライセンス上、CLI を同梱したイメージは再配布できません。

## 関連

- [ネイティブパッケージを入れる](install.ja.md)
- [systemd で Agent Fleet をサービスとして実行する](service.ja.md)
- [ツールチェーンを選ぶ](../../user/workspace/toolchains.ja.md#agent-fleet-を更新する)
