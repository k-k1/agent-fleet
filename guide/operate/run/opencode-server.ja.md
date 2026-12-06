---
audience: "opencode のターミナルセッションのサーバーとバージョンを管理する人"
source_of_truth: "Workspace Agent の opencode の起動のコード、`workspace/Dockerfile` の `OPENCODE_VERSION`"
---

# OpenCode の共有サーバーを運用する

[English](opencode-server.md) | 日本語

OpenCode のターミナル（CLI）セッションは、デフォルトで Workspace Agent が起動するワークスペースごとのサーバーを共有します。分離が必要な場合は、メモリ使用量が増える代わりにセッションごとの専用サーバーを使用できます。

利用者向けの動作は[OpenCode を接続する](../../user/agents/opencode.ja.md#ターミナルcliのサーバー)を参照してください。

## 専用サーバーに切り替える

次の環境変数を設定して Workspace Agent を起動します。

```
AF_OPENCODE_TUI_STANDALONE=1
```

- 1 セッションあたり、メモリがおよそ 150〜250 MB 増えます（アイドル時の実測値）。
- この設定は、Workspace Agent の起動後に開始するターミナル（CLI）セッションに適用されます。既存のセッションは、起動時の方式で動作を続けます。
- `AF_OPENCODE_SERVE_DISABLE=1`（マネージドの opencode を無効にする）でも、つなぐ共有サーバーがないので専用サーバーになります。
- 専用サーバーのペインでは、Console に質問カードが出ません。質問はそのペイン自身のサーバーにあり、Agent はそれを読まないためです。ターミナルで答えます。

## 以前のバージョンに固定する

イメージは opencode 2 のバージョンに固定されています（`workspace/Dockerfile` の `OPENCODE_VERSION`）。Agent Fleet がサポートするのは opencode 2 だけです。

1. 2.x の以前のバージョンを指定して、イメージをビルドし直します（`--build-arg OPENCODE_VERSION=<2.x>`）。
2. ワークスペースを停止して、起動します。

2.x のバージョンは、どれも同じデータベースを読めます。

> [!WARNING]
> **opencode 1 には戻せません。** opencode 1 からは opencode 2 で作ったものが見えず、Agent Fleet も opencode 1 を扱いません。

## OpenCode 1 からの移行

| 状況 | 動作 |
|---|---|
| 最後に opencode 1 で使っていた | opencode 2 の最初の起動で `~/.local/share/opencode/opencode.db` がその場で変換され、opencode 1 のセッションが同じ ID のまま取り込まれます。ワークスペースの最終利用時期にかかわらず、Agent Fleet はインポートの完了後に再開します。 |
| 以前に `workspace-agent opencode-major 2` で試していた | 専用のインストール（`~/.local/share/agent-fleet/opencode2`）と専用のデータベース（`~/.local/share/agent-fleet/opencode2-data`）が残っています。どちらも読まれません。 |

専用のデータベースにしかないセッションは、メインのデータベースに**統合されていません**。不要になった場合は、2 つのディレクトリを手動で削除してください。

## 関連

- [OpenCode を接続する](../../user/agents/opencode.ja.md)
- [アップグレードする](upgrade.ja.md)
