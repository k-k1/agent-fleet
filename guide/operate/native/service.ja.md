---
audience: "ネイティブパッケージの Agent Fleet を、ターミナルを閉じても動き続けるようにしたい人"
source_of_truth: "`deploy/native/af` と配布リポジトリの `install.sh`（記述と実装が異なる場合は実装が正）"
---

# systemd で Agent Fleet をサービスとして実行する

[English](service.md) | 日本語

`af start` を systemd のユーザーサービスとして実行する手順を説明します。サービスは障害時に再起動し、ログイン時にも起動します。WSL2 では systemd がデフォルトで有効です。

## 1. ユーザーサービスのユニットを作成する

`~/.config/systemd/user/agent-fleet.service` を次の内容で作ります。

```ini
[Unit]
Description=Agent Fleet (native)

[Service]
ExecStart=%h/.local/bin/af start
Restart=on-failure
# Lets the Console's "restart to apply" button (auto-update, below) find this
# unit; %N expands to the unit name (agent-fleet).
Environment=AF_SYSTEMD_UNIT=%N

[Install]
WantedBy=default.target
```

- `%h` はホームディレクトリです。`ExecStart` のパスは、インストーラーが作成するシンボリックリンク（`~/.local/bin/af`）を指定しています。
- tar を手動で展開した場合は、`ExecStart=%h/agent-fleet-native-<v>-linux-<arch>/af start` のように展開先の `af` を指定します。`readlink -f "$(command -v af)"` で実体のパスを確認できます。
- `AF_SYSTEMD_UNIT` は、Console の「**再起動して適用**」がこのユニットを特定するために使用します（[ネイティブパッケージを更新する](update.ja.md#用意したバージョンに切り替える)）。
- 読み上げ、画像生成、借用エンジンの環境変数は、`Environment=AF_VOICEVOX_URL=...` のように `[Service]` へ追加します。

## 2. サービスを有効化して起動する

フォアグラウンドで `af start` を実行している場合は先に停止します。ポート 8099 が使用中の場合、サービスの起動に失敗します。

```bash
systemctl --user daemon-reload && systemctl --user enable --now agent-fleet
systemctl --user status agent-fleet          # Active: active (running) と出れば OK
```

## 3. ログアウト後もサービスを実行する

WSL セッション終了後もサービスを実行するには、linger を有効にします。

```bash
loginctl enable-linger "$USER"
```

## ログを確認する

```bash
journalctl --user -u agent-fleet -f
```

## トラブルシューティング

| 症状 | 対処方法 |
|---|---|
| `systemctl --user` の `Failed to connect to bus` エラー | ユーザーの systemd が動いていません。WSL2 では `/etc/wsl.conf` の `[boot]` に `systemd=true` を書き、`wsl.exe --shutdown` してからWSL を開き直します。 |
| サービスの起動直後のエラー | フォアグラウンドの `af start` がポート 8099 を使用していないか確認します。 |
| `ExecStart` のコマンド未検出 | tar を手動で展開した場合は、`readlink -f "$(command -v af)"` が出力するパスに変更します。 |

## 関連

- [ネイティブパッケージを入れる](install.ja.md)
- [ネイティブパッケージを更新する](update.ja.md)
- [リセット・アンインストールする](uninstall.ja.md)
