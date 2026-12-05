---
audience: "自分のネットワークの llama.cpp を、compose / native / docker のデプロイメントのセッションのチャットに使わせたいデプロイメント管理者"
source_of_truth: "Control Plane が起動時に読む環境変数。llama-server の起動引数は上流の `--help`"
---

# LAN の llama.cpp でチャットする

[English](llama-cpp.md) | 日本語

自分のネットワークで動作する llama.cpp（llama-server）を、`compose` / `native` / `docker` のデプロイメントのチャットのエンジン（`llm`）として使えます。
画像生成の ComfyUI と同じ構成で、セッションは Control Plane を経由して利用します。

## 全体像

| ユーザーの操作 | 動作 |
|---|---|
| GPU のあるマシンで llama-server を起動します。 | OpenAI 互換の API がポートで待ち受けます。 |
| `AF_LLM_URL`（とキー）を設定して Control Plane を再起動します。 | Control Plane が外部管理の `llm` の項目を 1 つ作成し、セッションのチャットをそこへ中継します。 |
| 推論エンジンの画面でモデルを登録します。 | メンバーがそのモデルでセッションを起動できます。 |

llama-server はユーザー自身の管理下に残ります。Control Plane は llama-server の起動も停止もせず、費用も計上しません。
使用量はこれまでどおり記録されます。Control Plane のゲートウェイが応答のトークン数を読み取り、メンバーの使用量に書き込みます。ストリーミングでも同様です。

## llama-server を起動する

ここのコマンドは LAN 上のマシンで実行します。ワークスペース内では実行しません。

| 入手方法 | Linux | Windows |
|---|---|---|
| コンテナ | `ghcr.io/ggml-org/llama.cpp:server-cuda`（このデプロイメントが使うものと同じイメージ） | — |
| パッケージ | `winget install llama.cpp` | 同じ |
| 配布物 | `llama-bNNNNN-bin-ubuntu-cuda-*.tar.gz` | `llama-bNNNNN-bin-win-cuda-*.zip` と `cudart-*.zip`（CUDA ランタイムは別の配布物） |

CUDA 対応の Linux 向け配布物は、新しいビルド（b11065 以降）にしかありません。NVIDIA の GPU では、コンテナが最も確実です。

起動コマンドの形式:

```
llama-server -hf <repo>:<quant> --alias <モデルの id> -c <窓> -ngl 99 --jinja \
             --host 0.0.0.0 --port 8080 --api-key <鍵>
```

| 引数 | 理由 |
|---|---|
| `--alias` | `/v1/models` に表示される名前になります。指定しないと `-hf` / `-m` のパスがそのまま表示され、起動メニューや記録に読みにくい名前が残ります。 |
| `-c` | 登録するモデルの `context_tokens` 以上にします。目安は 8192 以上です。 |
| `--host 0.0.0.0` | 指定しないと、ループバックにしか応答しません。 |
| `--port` | 明示します。llama.cpp はデフォルトのポートを変更する予定を告知しています。 |
| `--api-key` | **指定しないと、LAN に認証なしで公開されます。** |
| `--jinja` | デフォルトでオンですが、古いビルドのために明示します。 |

`--alias` とリクエストの `model` の関係は、サーバーのモードによって異なります。

- 1 つのモデルを提供する場合、リクエストの `model` が一致しなくても応答します。
- 複数のモデルを提供するルーターモードでは、名前が一致しないリクエストはモデルに届きません。

その他の注意事項:

- アクセス制限（gated）のある Hugging Face のリポジトリには、`HF_TOKEN=...`（または `-hft <token>`）が必要です。
- `--sleep-idle-seconds <N>` を指定すると、使われていないときにモデルをアンロードして VRAM を返せます。
- 動作を確認したファミリーは、Qwen3、GPT-OSS、Gemma です。`llama-3.1` はツール呼び出しが通らないため、ツールを使わない用途に限って使用してください。

## Control Plane に場所を教える

Control Plane は起動時に 1 回だけ次の変数を読みます。変更したら Control Plane を再起動します。

| 変数 | 意味 |
|---|---|
| `AF_LLM_URL` | ポートを含む URL を、Control Plane から見た形で指定します（例: `http://192.168.1.20:8080`）。設定すると `llm` の項目が作成されます。 |
| `AF_ENGINE_API_KEY_LLM` | 任意です。`Authorization: Bearer` として送信されます。llama-server の `--api-key` と同じ値にします。 |

変数の置き場所は、デプロイ形態によって異なります。

| 形態 | 置き場所 |
|---|---|
| compose / docker | compose ファイルの隣の `.env` |
| native | `af start` の環境、または systemd unit の `Environment=`（[systemd でサービスとして動かす](../native/service.ja.md)） |

- `AF_LLM_URL` は簡易的な設定方法です。`AF_ENGINES_JSON`（AWS ではエンジンのスタックの表）に `lifecycle: "external"` の `llm` の項目を直接書いても、同じ結果になります。
- キーはどちらの書き方でも `AF_ENGINE_API_KEY_LLM` から読み取ります。`AF_LLM_API_KEY` という変数はありません。

## モデルを登録する

> [!WARNING]
> 別のデプロイメントのエンジンを借りている間は、`llm` のモデルを登録できません。

次の順に操作します。

1. `AF_LLM_URL`（と `AF_ENGINE_API_KEY_LLM`）を設定して、Control Plane を再起動します。
2. 管理 → 「**推論エンジン**」で、`llm` の項目にモデルを登録します。**id**は `--alias` に渡した名前にします。

ファイルを取り込む仕組みはありません。id、`base_model`、コンテキストの長さ（`context_tokens`）は、llama-server の起動コマンドと一致するように入力します。登録の画面は、[推論エンジンにモデルを取り込む](models.ja.md)を参照してください。

## 借りていたエンジンから切り替える

[別のデプロイメントのエンジンを借りる](borrow.ja.md)から切り替えると、次の点が変わります。

| | 借りていたとき | LAN の llama.cpp |
|---|---|---|
| 認証 | メンバーシップごとのトークン。メンバーシップを削除すれば停止する。 | 共有の Bearer キー 1 つ。1 人だけを締め出す方法はなく、キーをローテーションすると全員が締め出される。 |
| 停止しているとき | コールドスタートを待つ。遅いが接続はできる。 | 待たない。すぐに `503 engine_unavailable` で失敗する。 |

## トラブルシューティング

### チャットがすぐに失敗する

Control Plane は、自身が所有していないエンジンを待ちません。llama-server が応答しないと、リクエストはすぐに `503 engine_unavailable` で拒否されます。レスポンスの本文には、試行した URL とヘルスチェックのパス（`/health`）が含まれます。

次の点を確認します。

1. そのマシンで llama-server が動作しているか。
2. Control Plane のマシンから、そのアドレスとポートに到達できるか。
3. `AF_ENGINE_API_KEY_LLM` が `--api-key` と同じ値か。

### パネルに表示される項目と表示されない項目

| 項目 | 表示 |
|---|---|
| warm | パネルを開いたときの生存確認です。`/models` を確認します（`/health` はモデルを読み込んでいなくても ok を返すため）。 |
| 稼働の履歴 | 表示されません。外部管理の項目には、履歴を記録する制御ループがありません。 |
| 費用 | 計上されません。 |

## メンバーが自分の llama-server に接続する

ここまでの内容は、デプロイメント全体の設定です。これとは別に、メンバーは設定 → モデルの認証情報 → llama.cpp の「**自分の接続先**」で、自分の llama-server に直接接続できます（[lcpp を使う](../../user/agents/lcpp.ja.md)）。

- 設定すると、そのメンバーのセッションでは、デプロイメントの `llm` エンジンより優先されます。
- Control Plane を経由しないため、テナント管理者がチャットの推論をオフにしていても止められません。メンバーが自分のネットワーク上のサーバーにほかのツールを向けるのを止められないのと同じで、意図した動作です。

## 関連

- [自前の ComfyUI で画像を生成する](comfyui.ja.md)
- [別のデプロイメントのエンジンを借りる](borrow.ja.md)
- [推論エンジンにモデルを取り込む](models.ja.md)
- [デプロイ形態](../../ref/deploy-targets.ja.md)
