---
audience: "Docker Compose のデプロイメントで、ワークスペースから Control Plane に届かなくなった人"
source_of_truth: "Control Plane の `AF_CP_INTERNAL_LISTEN`・`AF_CP_INTERNAL_URL` の扱い（`control-plane/main.go`・`workspace_listener.go`）と `deploy/compose/.env.example`"
---

# ワークスペースから Control Plane への接続を復旧する

[English](workspace-listener.md) | 日本語

Linux ホストから `PUBLIC_BASE_URL` に接続できても、ワークスペースから接続できない場合に、Control Plane の内部リスナーを設定します。rootful Docker を使用する Docker Compose デプロイメントが対象です。

Docker ブリッジのアドレスにワークスペース専用のポートを追加します。Control Plane を起動し直し、各ワークスペースを停止して起動すると、ワークスペースの Agent は Control Plane へのリクエストに内部リスナーを使用します。

## 症状

ワークスペースの Agent は、ドキュメント、ブランチ名の規則、テナントの MCP レジストリ、AWS や Google Cloud のプロファイル、メモ、定期実行の情報を Control Plane から取得します。Git 操作も Control Plane を経由できます。

デフォルトでは、`PUBLIC_BASE_URL` へのリクエストは Docker ブリッジの NAT を経由し、公開 URL を処理するサービスに接続します。

- この前段（トンネルのデーモンやリバースプロキシ）が Docker ブリッジからの接続を受け付けなくなると、これらが**一斉に**失敗します。
- Control Plane 自身は正常で、ホストやブラウザからは普通に届きます。
- たとえば、トンネルデーモンの `:443` ソケットが単一のホストインターフェースにバインドされると、コンテナからの接続だけが即座に TCP RST を受けることがあります。

## 内部リスナーを設定する

1. docker0 のゲートウェイのアドレスを調べます（ふつうは `172.17.0.1`）。
2. `.env` に 2 つの変数を書きます。
3. `docker compose up -d` で Control Plane を起動し直します。Control Plane は 2 つとも `.env` から読みます。
4. 各ワークスペースを Console で停止して起動します。設定がワークスペースに届くのは、次の起動からです。

```bash
# docker0 のゲートウェイのアドレス（ふつうは 172.17.0.1）:
docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'
# .env
AF_CP_INTERNAL_LISTEN=172.17.0.1:8098
AF_CP_INTERNAL_URL=http://host.docker.internal:8098
```

| 変数 | 設定値 |
|---|---|
| `AF_CP_INTERNAL_LISTEN` | Control Plane が 2 つ目のポートを開くアドレス。docker0 のアドレスとポートです |
| `AF_CP_INTERNAL_URL` | ワークスペースが Control Plane を呼ぶ URL |

> [!WARNING]
> **`0.0.0.0` や `:8098` には bind しないでください。docker0 のアドレスにします。**
> docker0 のアドレスはホストの中だけのものなので、ユーザーごとのどのネットワークからも届き（パケットはブリッジの間を転送されず、ホストに届けられます）、LAN や tailnet のインターフェースには載りません。
> すべてのインターフェースに bind すると、このリスナーが LAN にも開きます。そのときは Control Plane が起動のときにログに `WARNING` を出します。

## リスナーのルートとヘッダー

- Agent が呼ぶルートだけです。それぞれメンバーシップごとの bearer トークンで守られます。
- Console・管理の API・サインイン・egress proxy のルートは 404 を返します。
- 本人を示すヘッダーと、すべての転送ヘッダーを捨てます。
- 人が開くリンクと `af-curl`・`af-shot` は、これまでどおり `PUBLIC_BASE_URL` を使います。

## ホストのネットワーク設定

| 項目 | 設定 |
|---|---|
| `host.docker.internal` | `AF_CP_INTERNAL_URL` がこの名前を使うと、Control Plane は各ワークスペースを `--add-host host.docker.internal:host-gateway` 付きで起動します（Docker Engine 20.10 以降）。`host-gateway` は docker0 のアドレスです。デーモンが `host-gateway-ip` を設定しているときは、そのアドレスに bind します。URL がほかのホスト名なら、DNS に任せます |
| ホストのファイアウォール | INPUT チェインのポリシーが DROP（ufw のデフォルト）なら、Docker のネットワークから、そのアドレスとポートへの TCP を通します |
| egress proxy | `AF_EGRESS_PROXY_ADDR` を設定していると、`AF_CP_INTERNAL_URL` のホストがワークスペースの `NO_PROXY` に入ります。組み込みの egress の許可リストにも入っています |
| LAN からの到達 | Linux は、どのインターフェースに届いたパケットでもそのアドレスあてなら受け取ります。docker0 の範囲をわざわざこのホストへルーティングしている LAN のマシンからは届く可能性があります。Docker ブリッジからだけこのポートを通すファイアウォールで、これも閉じられます |

- デフォルトではオフです。アドレスはホストの Docker の設定とファイアウォールで決まり、存在しないアドレスを指定すると Control Plane が止まるからです。設定しなければ 2 つ目のポートはなく、何も変わりません。
- Control Plane が起動したときに docker0 がないと、bind に失敗して Control Plane が終了します。

## サポート対象外の環境

| 環境 | 理由 |
|---|---|
| Docker Desktop | `host-gateway` が、Control Plane が待ち受けるエンジンではなく、デスクトップのマシンを指します |
| rootless Docker | 対象外です。docker0 は RootlessKit の名前空間にあり、Docker Engine 29.5 以降の `network_mode: host` は本当のホストの名前空間なので、そこにはそのアドレスがなく、Control Plane は bind に失敗します |

macOS 用オーバーレイ（`docker-compose.macos.yml`）では、デフォルトでリスナーが有効です（[Apple Silicon Mac で実行する](macos.ja.md)）。

## トラブルシューティング

| 症状 | 確認項目 |
|---|---|
| 設定後の Control Plane の起動エラー | `AF_CP_INTERNAL_LISTEN` のアドレスがホスト上にあるか確認します。docker0 が存在しない場合や `host-gateway-ip` が別のアドレスを設定している場合は、バインドに失敗します。 |
| ログの `AF_CP_INTERNAL_URL is set without AF_CP_INTERNAL_LISTEN` | `AF_CP_INTERNAL_LISTEN` を設定します。未設定の場合、ワークスペースは Control Plane が待ち受けていないアドレスへ接続します。 |
| 設定後もワークスペースから接続不可 | 対象のワークスペースを停止してから起動し、ホストのファイアウォールがポートへの接続を許可しているか確認します。 |

## 関連

- [Docker Compose で構築する](install.ja.md)
- [デプロイメントの問題を診断する](../diagnose/checklist.ja.md)
- [外向きの通信を制御する](../secure/egress.ja.md)
