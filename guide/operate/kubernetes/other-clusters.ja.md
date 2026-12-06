---
audience: "GKE 以外の Kubernetes クラスターに Agent Fleet をデプロイする SRE（クラスターの管理権限が必要）"
source_of_truth: "`deploy/kubernetes/` のマニフェスト"
---

# GKE 以外のクラスターにデプロイする

[English](other-clusters.md) | 日本語

汎用オーバーレイ `deploy/kubernetes/overlays/generic` を使用して、GKE 以外の Kubernetes クラスターに Agent Fleet をデプロイします。このオーバーレイにはベースマニフェストのみが含まれます。

## 前提条件

- [GKE 以外のクラスターの準備](prepare.ja.md#gke-以外のクラスターの準備)を参照し、GKE で Terraform が作成するリソースを用意します。
- [クラスターの前提条件](overview.ja.md#前提条件) P1〜P14 を満たし、アドレス範囲が P15 を満たすことを確認します。Agent Fleet はこれらの条件を自動で検証しません。
- 初回適用前に Control Plane（CP）の受信 NetworkPolicy を追加し、`af-cp-data` のバックアップを用意します。これにより、CP の初回起動時から GKE と同じ保護を適用できます。

## デプロイ手順

シェル変数を設定してオーバーレイをコピーします。リポジトリ外に保存する場合は、[オーバーレイのパス設定](gke.ja.md#リポジトリ外にオーバーレイを保存する)を参照してください。

```bash
OVERLAY=<your overlay>     # overlays/generic のコピーを置く場所
CP_NS=<cpNamespace>        # deployment.yaml の cpNamespace
WS_NS=<wsNamespace>        # deployment.yaml の wsNamespace
cp -r deploy/kubernetes/overlays/generic "$OVERLAY"
```

1. コピーした `deployment.yaml` を設定します。
   - このデプロイメント専用の接頭辞を付けた `cpNamespace` と `wsNamespace` を指定します。
   - P3 を満たす StorageClass を指定します。
   - `workspaceImage` と、`kustomization.yaml` の `images:` にある CP のタグを設定します。
   - Pod、Service、ノード、コントロールプレーンのアドレス範囲が P15 を満たすことを確認します。
2. `cp.env` に `PUBLIC_BASE_URL`、`PUBLIC_DOMAIN`、サインイン設定、`SUPER_ADMIN_EMAILS` を設定します。次のオプションは必要に応じて設定します。

   | 条件 | 設定 |
   |---|---|
   | ワークスペースを特定のノードで実行する場合 | `cp.env` に `AF_K8S_NODE_SELECTOR` を設定します。 |
   | イメージにプルシークレットが必要な場合 | `cp.env` に `AF_K8S_IMAGE_PULL_SECRET` を設定します。Secret は手順 5 で作成します。 |

3. **CP を起動する前に受信通信を制限します。** ベースマニフェストには CP の Namespace に対する受信ポリシーがありません。ポート 8099 に到達できる接続は任意のユーザーになりすませます。`components/gke/cp-networkpolicy.yaml` をオーバーレイにコピーし、次を設定します。
   - ポート 8099 のルールに含まれる 2 つの Google `ipBlock` を、ingress コントローラーの Pod の Namespace とラベル、または送信元アドレスに置き換えます。
   - ポート 8098 のルールにある `af-placeholder-ws` を `wsNamespace` に置き換えます。オーバーレイはポリシー自体の Namespace は更新しますが、このラベルは更新しません。
   ```bash
   cp deploy/kubernetes/components/gke/cp-networkpolicy.yaml "$OVERLAY/cp-networkpolicy.yaml"
   # 上のとおりに書き換え、kustomization.yaml の resources: に `- cp-networkpolicy.yaml` を足してから:
   kubectl kustomize "$OVERLAY" | grep -A3 'name: cp-ingress'   # namespace: が自分の cpNamespace になる
   ```
4. オーバーレイを適用します。2 つの Namespace、CP、RBAC と、CP の受信ポリシーを含む NetworkPolicy ができます。CP の Pod は手順 5 まで `CreateContainerConfigError` のまま待ちます。
   ```bash
   kubectl config current-context                # 使うつもりのクラスター
   kubectl apply -k "$OVERLAY"
   ```
5. CP の Namespace に Secret を作成し、ロールアウトを待ちます。[デプロイメントのキーを扱う](../secure/deployment-keys.ja.md)の要件を満たすキーと、ストアの DSN を `AF_DATABASE_URL` として設定します。

   使用するサインイン方法に応じて、`GOOGLE_OAUTH_CLIENT_SECRET`、`AF_OIDC_<ID>_CLIENT_SECRET`、`GITHUB_OAUTH_CLIENT_SECRET` も同じ Secret に設定します。

   イメージにプルシークレットが必要な場合は、`$WS_NS` に `AF_K8S_IMAGE_PULL_SECRET` で指定した名前の Secret を作成します。
   ```bash
   kubectl -n "$CP_NS" create secret generic af-cp-secrets \
     --from-literal=AF_MASTER_KEY="$(cat master-key)" \
     --from-literal=AF_COOKIE_SECRET="$(openssl rand -hex 32)" \
     --from-literal=AF_DATABASE_URL="$(cat database-url)" \
     --from-literal=GOOGLE_OAUTH_CLIENT_SECRET="$(cat google-client-secret)"
   kubectl -n "$CP_NS" rollout status deployment/af-cp
   ```
6. Service `af-cp`（ポート 8099）の前段に ingress を設定します。手順 3 のポリシーで許可した送信元を使用します。
   - WebSocket を許可し、長いアイドルタイムアウトを設定します。
   - `X-Forwarded-For` に追記するプロキシのうち、CP へのアクセスに必ず経由するものだけを数え、`AF_TRUSTED_PROXY_HOPS` に設定します。詳細は [GKE のロードバランサー設定](gke.ja.md#7-ロードバランサーの接続制限を確認する)を参照してください。設定変更後はオーバーレイを再適用します。
7. claim `af-cp-data` のバックアップを設定します。[GKE のバックアップ対象](backup.ja.md#バックアップ対象)を参照してください。
8. P1〜P14 をすべて満たしていることを確認します。Agent Fleet はこれらの条件を自動で検証しません。

マニフェストを変更する場合は、[マニフェスト変更時の制約](overview.ja.md#マニフェスト変更時の制約)を参照してください。

## 関連

- [GKE に構築する](gke.ja.md)：その手順 8 の確認方法は、ここでも使えます
- [ノードを交換してワークスペースを復旧する](nodes.ja.md)
