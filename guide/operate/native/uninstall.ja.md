---
audience: "ネイティブパッケージの Agent Fleet のデータを消す人、または取り除く人"
source_of_truth: "`deploy/native/af` の `reset`（記述と実装が異なる場合は実装が正）"
---

# リセット・アンインストールする

[English](uninstall.md) | 日本語

ネイティブパッケージのデータをリセットする手順と、Agent Fleet をアンインストールする手順を説明します。プログラムとデータは別々に保存されるため、個別に削除できます。

## データをリセットする

Control Plane を停止してから `af reset` を実行します。Control Plane が稼働中の場合、コマンドはエラーで終了します。

| コマンド | 動作 |
|---|---|
| `af reset` | 固定ユーザーのホームと claude-config を削除します。Claude のログイン情報も削除し、データベースと rootfs は保持します。 |
| `af reset --all` | データベース、すべてのホーム、claude-config、展開済み rootfs を含む `WS_DATA` 全体を削除します。 |

```bash
./af reset          # dev ユーザーのデータだけ（DB と rootfs は残る）
./af reset --all    # WS_DATA を全部（展開した rootfs も消える）
```

- 削除前に確認を求めます。`--yes` を指定すると確認を省略できます。
- tar を手動で展開した場合は、展開先で `./af reset` を実行します。インストーラーは `af` を `~/.local/bin/af` に配置するため、任意のディレクトリで `af reset` を実行できます。

## アンインストールする

systemd のユーザーユニットを設定した場合は、ユニットファイルを削除する前に drop-in の場所を確認します。

```bash
systemctl --user show -p DropInPaths agent-fleet.service agent-fleet-update.service
```

表示されたパスから、[更新バージョンの固定](update.ja.md#バージョンを固定する)など、この 2 つのユニット用に作成した drop-in を特定します。インストール後に `XDG_CONFIG_HOME` を変更すると、ユニットファイルと drop-in が別のディレクトリにある場合があります。

コマンドが失敗するか、探している drop-in が表示されない場合は、以前の `XDG_CONFIG_HOME` を含め、使用した各設定ディレクトリの `systemd/user/agent-fleet.service.d/` と `systemd/user/agent-fleet-update.service.d/` を確認します。`systemd/user/service.d/*.conf` などの共通 drop-in やシステム管理者が管理するファイルは残します。

サービスの設定ガイドに従って作成した `agent-fleet.service` は `~/.config/systemd/user/` にあります。インストーラーが作成した更新用ユニットファイルを削除するには、`XDG_CONFIG_HOME` を `install.sh` 実行時と同じ設定にしてから、以下のコマンドを実行します。

```bash
# 1. systemd のユーザー unit を設定したなら、先に止めて消す
systemctl --user disable --now agent-fleet 2>/dev/null
systemctl --user disable --now agent-fleet-update.timer 2>/dev/null   # 自動更新のタイマー
rm -f -- ~/.config/systemd/user/agent-fleet.service
U="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
rm -f -- "$U/agent-fleet-update.service" "$U/agent-fleet-update.timer"
```

特定したユニット専用の drop-in ファイルを削除します。systemd のユーザーマネージャーに接続できる場合は、設定を再読み込みします。

```bash
if systemctl --user show -p Version >/dev/null 2>&1; then
  systemctl --user daemon-reload
fi
```

```bash
# 2. データを全部消す（残すなら飛ばす。データはプログラムとは別の場所にある）
#    install.sh で入れたとき:
af reset --all
#    tar を直接展開したとき（展開したディレクトリで実行）:
./af reset --all

# 3. プログラムを消す
#    install.sh で入れたとき:
rm -f ~/.local/bin/af && rm -rf ~/.local/opt/agent-fleet
#    tar を直接展開したとき: 展開したディレクトリを消すだけ
```

| 手順 | 補足 |
|---|---|
| 1. ユニットの停止と削除 | フォアグラウンドで実行している場合は、Ctrl-C で `af start` を停止します。 |
| 2. データの削除 | インストーラーを使用した場合は `af reset --all`、tar を手動で展開した場合は展開先で `./af reset --all` を実行します。プログラムを削除する前に実行します。削除後は[データを手動で削除する](#データを手動で削除する)手順を使用します。データを保持する場合は、この手順を省略します。 |
| 3. プログラムの削除 | tar を手動で展開した場合は、展開先のディレクトリを削除します。 |

### データを手動で削除する

`af` を削除済みの場合は、データディレクトリを手動で削除します。ワークスペースのホームにある Go モジュールキャッシュは書き込み禁止のため、先に書き込み権限を復元します。

```bash
chmod -R u+w ~/.local/share/agent-fleet && rm -rf ~/.local/share/agent-fleet
```

`WS_DATA` で別のパスを設定した場合は、そのパスを使用します。

## 関連

- [ネイティブパッケージを入れる](install.ja.md)
- [systemd で Agent Fleet をサービスとして実行する](service.ja.md)
