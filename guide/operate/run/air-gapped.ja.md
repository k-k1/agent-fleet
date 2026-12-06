---
audience: "外のネットワークに出られないホストにデプロイメントを入れる人"
source_of_truth: "`deploy/compose/release.sh`・`load-images.sh` と `control-plane drawio-preseed`（食い違ったらスクリプトとコードが正）"
---

# 制限付きネットワークにインストールする

[English](air-gapped.md) | 日本語

インターネットに直接接続できないホストに Agent Fleet をインストールします。イメージ、TLS 証明書、エージェント CLI、図のアイコンを事前に準備します。

## 前提条件

> [!IMPORTANT]
> この手順は、制限付きの社内ネットワークを対象としています。デプロイメントは起動できますが、エージェントの動作にはモデルエンドポイントへの接続が必要です。完全に分離されたネットワークは対象外です。

## コンテナイメージを準備する

イメージは GHCR で配っていて、リリースにイメージの tar は付いていません。レジストリに届かないホストでは、次のどちらかにします。

| 方法 | 利用条件 |
|---|---|
| 社内レジストリへのミラー | `ghcr.io/k-k1/agent-fleet/*` をミラーし、`REGISTRY` にミラー先を指定します。外部レジストリに接続せずに `docker compose pull` を実行でき、保守の負担を減らせます。 |
| アーカイブからの読み込み | 社内レジストリがない場合に使用します。アップグレードのたびにビルド、コピー、読み込みを行います。 |

アーカイブを使用する場合は、ネットワークに接続できるマシンでイメージを書き出します。

```bash
VERSION=<version> deploy/compose/release.sh --save
#   -> deploy/compose/dist/agent-fleet-images-<version>.tar.gz ができる（docker save を gzip したもの）
```

アーカイブとリリースバンドルを対象ホストにコピーします。対象ホストでアーカイブを読み込み、デプロイメントを起動します。

```bash
deploy/compose/load-images.sh agent-fleet-images-<version>.tar.gz
docker compose up -d
```

アーカイブから読み込んだイメージは `agent-fleet/{control-plane,workspace}:<version>` という名前になります（`REGISTRY=` で変えられます）。対象のホストの `.env` では `REGISTRY=agent-fleet` にして、名前を合わせます。

## TLS を構成する

閉じたネットワークからは Let's Encrypt を使えません。[テナントとプロビジョニングの方式を決める](../install-decisions.ja.md#tls-証明書の選択肢) の `tls internal`（自己署名）に切り替えるか、社内 CA の証明書を使います。

## エージェントの CLI を組み込んでビルドする

デフォルトのワークスペースイメージは軽量版で、エージェント CLI を含みません。コンテナの起動時に、イメージ内の `versions.json` で指定したバージョンをインストールします。外部ネットワークに接続できない場合、このインストールは失敗します。

1. CLI を組み込んだイメージをビルドします（`BAKE_AGENT_CLIS=1`）。
2. `WS_ENV` で `CLAUDE_INSTALL=0` を渡し、起動時の Claude のダウンロードを無効にします。

## 図のアイコンを事前にキャッシュする

同梱の drawio ビューアはオフラインでも `.drawio` の図を表示できますが、ベンダーのアイコン（AWS、GCP、Azure、Kubernetes、ラック機器など）は同梱していません。
Control Plane は、初回の表示時にアイコンを取得してキャッシュします。取得に失敗した場合は、図形、色、ラベルのみを表示します。警告は表示されません。

オフラインでアイコンを表示するには、キャッシュを事前に作成します。

1. ネットワークに接続できるマシンで drawio リポジトリを 1 回クローンします（`v31.1.8`）。
2. `drawio/src/main/webapp/stencils` を持ち込みます。
3. Control Plane のホストで `control-plane drawio-preseed --from <ディレクトリ>` を実行します。

```sh
control-plane drawio-preseed --from /path/to/stencils        # 既定のセット：49 件、17.0 MB
control-plane drawio-preseed --from /path/to/stencils --all  # 全部：203 件、40.8 MB
```

- デフォルトのセットは、クラウドとインフラの図、一般の作図に使うものです。何が入り何が入らないかは、`--list` で先に確かめられます。
- 1 件ずつ、同梱のマニフェストにある SHA-256 と照合してから置くので、持ち込みの経路が信用できなくても中身は保証されます。
- キャッシュは内容からファイル名が決まる方式（コンテンツアドレス）で、インデックスファイルはありません。キャッシュディレクトリを tar にまとめて、別のホストでも使用できます。

## 関連

- [アップグレードする](upgrade.ja.md)
- [ネイティブパッケージを更新する](../native/update.ja.md#オフラインのホストを更新する)：ネイティブパッケージを外に出られないホストに入れる
- [インストールする](../install.ja.md)
