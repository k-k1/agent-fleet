---
audience: "af-clean のオプション・出力・終了コードを調べたい人"
source_of_truth: "af-clean --help（ワークスペースの workspace-agent に入っているもの）"
---

# af-clean

[English](af-clean.md) | 日本語

`af-clean` は、実行中のワークスペースのターミナルからホームディスクの空き容量を増やします。Console の容量不足通知にある **再生成できるものをクリーンアップ…** と同じ一覧を使用します。詳細は [マシンと使用状況を見る](../../user/workspace/machine.ja.md#ホームディスクの空きを作る) を参照してください。

## 書式

```sh
af-clean [--dry-run] [--json]
af-clean --apply [--json]
af-clean --help
```

| オプション | 動作 |
|---|---|
| なし、`--dry-run` | 削除対象の一覧を表示します。 |
| `--apply` | 一覧を再取得し、その項目を削除します。 |
| `--json` | テキスト出力に代えて JSON ドキュメントを 1 つ表示します。 |

`--apply` と `--dry-run` は同時に指定できません。

## クリーンアップ対象

| 種類 | 削除対象 | 条件 |
|---|---|---|
| `worktree` | Git ワークツリー内の `node_modules`、`.next`、`target`、`.gradle` | ワークツリーが 30 日間変更されておらず、未コミットの変更と未追跡ファイルがなく、セッションやプロセスから使用されていない場合に対象となります。 |
| `cache` | go-build、npm、uv、pip、Maven のキャッシュ、および `~/repos` の中のどの Gradle wrapper も指定せず、SDKMAN でも入れていない Gradle バージョンのキャッシュ | キャッシュが空でなく、ビルドやインストールから使用されておらず、Agent が一覧に含めた場合に対象となります。 |

コマンドはこの一覧の項目だけを削除し、ワークツリー自体は保持します。ごみ箱、セッションアーカイブ、残存ファイル、`~/.af-work`、ホームディスクの使用量の内訳は Console にのみ表示され、項目ごとに操作の確認があります。

> [!WARNING]
> 削除した項目はごみ箱に入らず、元に戻せません。削除した項目を次に使用するビルドやインストールでは、再生成に時間がかかります。

## 削除時の動作

1. コマンドは実行のたびにワークスペースの Agent から最新の一覧を取得します。以前のドライランとは結果が異なる場合があります。
2. `--apply` では、最新の一覧に含まれる項目ごとに、Console と同じ Agent 操作を使って削除をリクエストします。
3. ワークツリーの成果物を削除する直前に、対象ワークツリーの一覧を再取得します。フォルダが変わっていれば `skipped`（「一覧のあとで変わった」）になり、その項目は削除しません。最新の一覧は `af-clean` を再実行して確認してください。

削除リクエストで Agent に渡すのはワークツリー名だけです。Console と同様、最後の確認後から削除までの間に作成された `.next` などのフォルダも削除対象に含まれます。

セッションが実行中、またはキャッシュが使用中などの理由で Agent が削除を拒否した場合は `skipped` になります。Agent に接続できない場合や HTTP エラーで再確認できない場合は `failed` になり、その項目は削除しません。

## 出力

```
worktree  my-app-feature-x                    1.2 GiB
            node_modules                      1.1 GiB
            .next                           100.0 MiB
cache     npm                               800.0 MiB
dry run: 2.0 GiB can be freed; nothing was deleted. Run af-clean --apply to list again and remove these items.
```

サイズの後ろの `+` は下限値です（計測が上限に達して止まりました）。`--apply` では各行の末尾に
`removed (<サイズ>)`、`skipped`、`failed` が付き、最後に `freed <サイズ>, <n> skipped, <n> failed` が出ます。

`--json` は `mode`、`items`（`id`、`kind`、`name`、`bytes`、`dirs`、`--apply` では `outcome`、`freed`、`detail`）、
`total_bytes`、`--apply` では `freed_bytes`、`skipped`、`failed` を出します。2 つの取得元の一方が読めなかったときは `partial` が true です。

## 終了コード

| 値 | 意味 |
|---|---|
| 0 | 成功（`skipped` を含む） |
| 1 | 項目の処理失敗、Agent への接続失敗、または無効な Agent 応答 |
| 2 | 使用方法の誤り（書式を表示） |

エラーは標準エラー出力に `af-clean: <メッセージ>` で出ます。`cannot reach the Agent on this workspace` は、動いているワークスペースの中で実行していないことを意味します。
