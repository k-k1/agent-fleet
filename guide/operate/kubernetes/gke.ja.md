---
audience: "GKE Standard に Agent Fleet を構築する SRE（Google Cloud プロジェクトとクラスターの管理権限が必要）"
source_of_truth: "`deploy/gcp/gke/` の Terraform と `deploy/kubernetes/` のマニフェスト"
---

# GKE に構築する

[English](gke.md) | 日本語

Terraform で GKE クラスターと関連リソースを作成し、Kubernetes マニフェストを適用します。最後に Console が `https://<fqdn>` で応答することを確認します。

## 前提条件

- [Kubernetes へのデプロイを準備する](prepare.ja.md)のチェックリストを確認してください。
- Terraform は[クラスターの前提条件](overview.ja.md#前提条件)（P1〜P15）をすべて満たします。この手順では、Google Cloud プロジェクトとクラスターの管理権限が必要です。

## シェル変数

`LOCATION` はリージョンクラスターの場合はリージョン、小規模構成などのゾーンクラスターの場合はゾーン（`node_zones[0]`）です。

以下のコマンドはすべてリポジトリのルートで実行します。各 `gcloud` コマンドは対象プロジェクトを明示するため、別のプロジェクトがデフォルトでも誤って変更することはありません。次の変数をシェルごとに設定します。

```bash
PROJECT=<project>          # Terraform の project_id
REGION=<region>            # Terraform の region
LOCATION="$REGION"         # クラスターの場所。zonal_cluster = true なら node_zones[0]
PREFIX=<name_prefix>       # Terraform の name_prefix
TF="terraform -chdir=deploy/gcp/gke"
OVERLAY="deploy/kubernetes/overlays/$PREFIX"   # 自分のオーバーレイ。移したらコピーの場所にする
```

## 1. プロジェクトを準備する（最初の 1 回）

1. 2 回ログインします。下のコマンド用の `gcloud` と、Terraform のプロバイダー用の Application Default Credentials です。
   ```bash
   gcloud auth login
   gcloud auth application-default login
   gcloud auth application-default set-quota-project "$PROJECT"
   ```
2. Terraform が使う API を有効にします。
   ```bash
   gcloud services enable container.googleapis.com compute.googleapis.com \
     sqladmin.googleapis.com servicenetworking.googleapis.com certificatemanager.googleapis.com \
     dns.googleapis.com cloudkms.googleapis.com artifactregistry.googleapis.com iam.googleapis.com \
     --project "$PROJECT"
   ```
3. リージョンの SSD クォータを、デプロイメントが使いうる量と比べます。足りなければここで引き上げます（[ディスククォータ（GKE）](overview.ja.md#ディスククォータgke)）。新しいプロジェクトの 500 GB では、デフォルト値のままだと 2 台目のワークスペースノードを追加できません。
4. ドメインの Cloud DNS マネージドゾーンが、プロジェクトにすでにあることを確かめます（P13）。
5. ステート用バケットがなければ、バージョニングをオンにして作ります。
   ```bash
   gcloud storage buckets create gs://<state-bucket> --project "$PROJECT" --location "$REGION" \
     --uniform-bucket-level-access
   gcloud storage buckets update gs://<state-bucket> --versioning --project "$PROJECT"
   ```
6. イメージの取得元を決めます。

| 取得元 | 設定 |
|---|---|
| 管理者が用意した Artifact Registry リポジトリ | `control-plane` と `workspace` をプッシュし、`artifact_registry_repository` を設定します。ノードプールと CP にリポジトリの読み取り権限が付与されます。 |
| 公開レジストリ（`ghcr.io/k-k1/agent-fleet/…`） | `artifact_registry_repository` は `null` のままにします。 |

## 2. Terraform を適用する

```bash
cp deploy/gcp/gke/terraform.tfvars.example deploy/gcp/gke/terraform.tfvars   # 中を書く。git の対象外
$TF init -backend-config="bucket=<state-bucket>" -backend-config="prefix=$PREFIX"
$TF apply
```

`terraform.tfvars` に次の設定を指定します。

| 変数 | 設定 |
|---|---|
| `name_prefix` | すべてのリソースと 2 つの Namespace（`<prefix>-cp`、`<prefix>-ws`）の名前に使用します。同じプロジェクト内のデプロイメントごとに一意の接頭辞を指定します（P8）。 |
| `preview_domain` | `dns_zone` 内で `fqdn` と同階層の名前を指定します。`cp.env` の `AF_PREVIEW_DOMAIN` に同じ値を設定します。 |
| `authorized_networks` | コントロールプレーンのエンドポイントへのアクセスを許可するネットワークを指定します。StorageClass のプロバイダーがこのエンドポイントに接続するため、承認済みネットワークから `apply` を実行します。`enable_private_endpoint = true` の場合は VPC 内から実行します。 |
| `min_master_version` | Kubernetes バージョンの下限を指定します（P1）。初期バージョンはリリースチャンネルのデフォルトです。コントロールプレーンのバージョンが下限を下回ると、`plan` は毎回失敗します。 |

**プレビュー用ドメイン**

`preview.example.com` と `agent-fleet.example.com` のように、プレビュー用ドメインと Console のドメインを同階層に配置します。Console の子ドメインを使うと、メンバーのプレビューアプリが Console のドメイン向けの Cookie を設定できます。

別の登録ドメインを使用すると隔離を強化できます。同梱の Terraform は `dns_zone` にのみプレビュー用レコードを作成します。別の登録ドメインを使用するには、2 つ目の DNS ゾーンに対応するよう Terraform を変更してください。[プレビュー用ドメインの分離](../secure/controls.ja.md#プレビュー用ドメインを別のドメインに置く)も参照してください。

**アドレス範囲**

`node_cidr`、`pod_cidr`、`service_cidr`、`control_plane_cidr`、`private_service_access_cidr` はクラスター作成後に変更できません。最初の 4 つが RFC 1918 または `100.64.0.0/10` の範囲外にある場合、`plan` は失敗します（P15）。

ワークスペースの外向き NetworkPolicy は、これらのプライベート範囲とリンクローカルの `169.254.0.0/16`（メタデータサーバーを含む）の外側を許可します。Private Service Access も RFC 1918 または `100.64.0.0/10` 内に配置してください。範囲外にあるとポリシーでブロックできず、`plan` でも検出されません。

DNS の認証レコードが名前解決できるようになると証明書が発行されます。通常は 1 時間以内に `ACTIVE` になります。次のコマンドで状態を確認します。

```bash
gcloud certificate-manager certificates describe $PREFIX-cert --project "$PROJECT"
```

### Terraform が付与する IAM 権限

どれも 1 つのプリンシパルに、1 つのリソースについて付けます。ワークスペースの Namespace を指定するものはありません。

| プリンシパル | 権限 |
|---|---|
| CP のサービスアカウント | Cloud SQL のクライアントとインスタンスユーザー（このインスタンスに条件付け）、リポジトリの Artifact Registry の読み取り |
| ノードのサービスアカウント | Artifact Registry の読み取りと、ノードの最小のロール（`roles/container.defaultNodeServiceAccount`。ログ、メトリクス、1.33 からはオートスケーラーのメトリクス） |
| GKE のサービスエージェント | Secret のキーでの暗号化と復号 |
| CP の Kubernetes サービスアカウント `<prefix>-cp/af-cp` | CP のサービスアカウントとして動ける |

### 試用向けの小規模構成

試用や 1 チームで使うときの構成です。`terraform.tfvars.example` の最後のコメントのブロックが、すべてを設定します。

| 設定 | 値 | デフォルトの構成では |
|---|---|---|
| `node_zones`、`zonal_cluster` | 1 ゾーン、`true` | 2 ゾーンにノードがあるリージョンクラスター |
| `sql_availability_type`、`sql_tier` | `ZONAL`、`db-custom-1-3840`（Postgres で選べる最小の専用コアの階層） | `REGIONAL` |
| `system_machine_type`、`system_node_count` | `e2-standard-2`、1 | 2 つのゾーンそれぞれに e2-standard-2 |
| `workspace_machine_type` | `n2-standard-4` | n2-standard-8 |
| `managed_prometheus` | `false` | オン |

**可用性の制約**

- ゾーンクラスターの API サーバーはアップグレード中に利用できません。稼働中のワークスペースは動き続けますが、その間は操作できません。
- Cloud SQL の `ZONAL` 構成にはスタンバイがありません。ゾーン障害やメンテナンスによる再起動中は、Cloud SQL が復旧するまで CP が停止します。バックアップとポイントインタイムリカバリは有効なままです。
- CP、そのディスク、ワークスペースのボリュームとノードはすべて 1 つのゾーンにあります。ゾーン障害が発生すると、稼働中のワークスペースも停止します。

`zonal_cluster` を変更するとクラスターが置き換わります。最初の `apply` の前に決定してください。既存のデプロイメントを移行するには再構築が必要です。

**リソースの制約**

- ワークスペース Pod の上限は、`n2-standard-4` 1 台の約 4 vCPU / 16 GiB に収めます。
- `e2-medium` 1 台のシステムノードでは約 0.94 vCPU しか割り当てられず、CP が `Pending`（"Insufficient cpu"）のままです。claim も `Pending` のままになります。この構成では `e2-standard-2` を使用します。
- 稼働中のクラスターで `system_machine_type` を変更すると、既存のノードプールが更新されます。検証では約 6 分かかりました。

> [!NOTE]
> この構成は 1 つのゾーンクラスターで検証済みです。最初の `apply` に約 18 分、オーバーレイの適用から CP の準備完了までに約 14 分かかりました。他のゾーン、リージョンクラスター構成、他のリージョン、共有コアの Cloud SQL 階層（`db-g1-small`）は未検証です。

費用の見積もりは [GKE デプロイメントを一時停止する](pause.ja.md#小規模構成の費用) にあります。

## 3. kubectl のコンテキストを設定する

Terraform は kubeconfig に触りません。**`kubectl` のコマンドを打つ前に**、このクラスターの認証情報を取り、いまのコンテキストがこのクラスターであることを確かめます。そうしないと、下の Namespace ・RBAC・Secret が、kubeconfig が指していた別のクラスターに入ります。

```bash
eval "$($TF output -raw get_credentials)"     # gcloud container clusters get-credentials …
kubectl config current-context                # gke_<project>_<region>_<prefix>-gke になる
kubectl get nodes -L agent-fleet.io/pool      # system と workspace のプール
```

運用ページの手順を行う前にも、新しいシェルを開くたびに同じことをします。

## 4. データベース権限を付与する（初回のみ）

CP のデータベースユーザーは、パスワードのない IAM ユーザーで、最初は何の権限もありません。組み込みの `postgres` ユーザーとして、クラスター内の一時的な Pod から、このユーザーにデータベースの所有権を渡します。

- インスタンスは非公開 IP だけで、ワークスペースは VPC の外にあり、`cloud-sql-proxy` も入っていません。そのため、権限付与はクラスターのノード上の Pod（制限されたセキュリティコンテキストで動く、一時的な `postgres:17-alpine`）から実行します。
- `postgres` のパスワードは、ここではなくシークレットストアに保管します。

### ターミナルがあるとき

```bash
gcloud sql users set-password postgres --instance "$PREFIX-pg" --project "$PROJECT" --prompt-for-password
DBUSER="$($TF output -raw cp_database_user)"
DBHOST="$(gcloud sql instances describe "$PREFIX-pg" --project "$PROJECT" --format='value(ipAddresses[0].ipAddress)')"
# 下の psql に貼り付ける文（Pod は $DBUSER を知らない）:
echo "GRANT \"$DBUSER\" TO postgres; ALTER DATABASE agentfleet OWNER TO \"$DBUSER\"; ALTER SCHEMA public OWNER TO \"$DBUSER\";"
# CP の Namespace はまだない（手順 6 で作る）ので、`default` を使う
kubectl -n default run psql-grant -it --rm --restart=Never --image=postgres:17-alpine \
  --override-type=strategic \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":70,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"psql-grant","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' \
  -- psql "host=$DBHOST user=postgres dbname=agentfleet sslmode=require" -W
```

1. `Password:` のプロンプトで `postgres` のパスワードを入力します。
2. `psql` のプロンプトに、表示された文を貼り付けます。`GRANT ROLE`、`ALTER DATABASE`、`ALTER SCHEMA` が返れば成功です。`ERROR` が 1 つでも出たら、権限は付いていません。
3. `\q` で抜けます。

- 対話の `psql` は SQL のエラーで終わらないので、返答を読んでください。
- パスワードは Pod のターミナルを通して `psql` に渡るだけで、コマンドライン・Pod の定義・API オブジェクトのどこにも残りません。
- Pod は抜けると消えます（`--rm`）。接続が切れて残ったときは `kubectl -n default delete pod psql-grant` で消します。

### ターミナルがないとき（スクリプト、CI、エージェントのシェル）

端末がない環境では、端末を必要とする `-it` と `-W` は使用できません。パスワードを一時 Secret に保存し、非対話 Pod で `PGPASSWORD` として読み込みます。`-c` で SQL を実行した後、Pod と Secret を削除します。この方法では、Pod の定義や Pod 内のコマンド引数にパスワードを記載しません。

前の手順の `gcloud sql users set-password … --prompt-for-password` も端末を必要とします。端末がない場合は、`--password` で一時パスワードを設定し、作業後に新しいランダムな値に変更します。パスワードは `gcloud` の実行中にコマンド引数に現れます。

次の例のようにパスワードを生成して設定すると、後続のブロックは入力を求めずに `PGPW` を使用します。

```bash
PGPW="$(openssl rand -base64 24)"                   # このシェルの中だけに置く
gcloud sql users set-password postgres --instance "$PREFIX-pg" --project "$PROJECT" --password "$PGPW"
```

権限付与のブロックは `DBUSER` と `DBHOST` を自分で設定し、どちらかが空なら止まります。

```bash
DBUSER="$($TF output -raw cp_database_user)"
DBHOST="$(gcloud sql instances describe "$PREFIX-pg" --project "$PROJECT" --format='value(ipAddresses[0].ipAddress)')"
[ -n "$DBUSER" ] && [ -n "$DBHOST" ] || { echo "DBUSER or DBHOST is empty: stop"; exit 1; }
PWDIR="$(mktemp -d)"; chmod 700 "$PWDIR"
cleanup() {
  rm -rf "$PWDIR"                                   # 先に手元のコピーを消す（API は要らない）
  kubectl -n default delete pod psql-grant --ignore-not-found --wait=false --request-timeout=30s \
    || echo "could not delete pod psql-grant: delete it by hand"
  kubectl -n default delete secret psql-grant-pw --ignore-not-found --request-timeout=30s \
    || echo "WARNING: secret psql-grant-pw may remain (it holds the postgres password): delete it by hand"
}
trap cleanup EXIT                                   # `set -e` のときも動く
[ -n "${PGPW:-}" ] || { read -rs -p 'postgres password: ' PGPW; echo; }   # またはパスワードマネージャーから読む
printf '%s' "$PGPW" > "$PWDIR/PGPASSWORD"; unset PGPW   # printf は組み込みなので、argv に載らない
kubectl -n default create secret generic psql-grant-pw --from-file=PGPASSWORD="$PWDIR/PGPASSWORD"
kubectl -n default run psql-grant --restart=Never --image=postgres:17-alpine \
  --override-type=strategic \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":70,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"psql-grant","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}},"env":[{"name":"PGPASSWORD","valueFrom":{"secretKeyRef":{"name":"psql-grant-pw","key":"PGPASSWORD"}}}]}]}}' \
  -- psql -v ON_ERROR_STOP=1 "host=$DBHOST user=postgres dbname=agentfleet sslmode=require" \
  -c "GRANT \"$DBUSER\" TO postgres; ALTER DATABASE agentfleet OWNER TO \"$DBUSER\"; ALTER SCHEMA public OWNER TO \"$DBUSER\";"
kubectl -n default wait --for=jsonpath='{.status.phase}'=Succeeded pod/psql-grant --timeout=120s \
  || echo "grant pod did not succeed"
kubectl -n default logs psql-grant        # GRANT ROLE、ALTER DATABASE、ALTER SCHEMA と出れば OK
```

- `EXIT` の trap は、先にパスワードのファイルを消し、それから削除を 1 つずつ試します。`kubectl delete` が 1 つ失敗しても（ログインの期限切れ、接続なし）残りは飛ばしません。Secret を消せなかったときはそう表示するので、手動で削除します。
- trap は `wait` が時間切れになっても、`set -e` でコマンドが失敗しても動きます。`|| echo` があるので、trap が動く前に `logs` で `ERROR` を読めます。
- パスワードのファイルは、実行中だけ手元のモード 700 のディレクトリに置かれます。それが受け入れられないなら、FIFO かシークレットストアのファイルの仕組みを使います。
- Pod が `Failed` で終わったら、`logs` に `ERROR` が出ていて、権限は付いていません。
- 終わったら `postgres` のパスワードを新しくします（`gcloud sql users set-password … --prompt-for-password`、または保管しないランダムな値）。古い値は、実行中ずっと Secret オブジェクトに入っていたためです。

この形のまま実行して確かめたのは、ターミナルがないときの方法だけです（`read` の行を生成したパスワードに置き換えて実行しました）。ターミナルがあるときの `-it … -W` の形は、そのまま実行して確かめてはいません。

## 5. オーバーレイを設定する

```bash
cp -r deploy/kubernetes/overlays/gke "$OVERLAY"
$TF output -raw kustomize_deployment > "$OVERLAY/deployment.yaml"
```

コピーしたオーバーレイに以下の値を設定します。

| ファイル | 設定内容 |
|---|---|
| `cp.env` | `PUBLIC_BASE_URL` と `PUBLIC_DOMAIN`（`fqdn`）、`AF_PREVIEW_DOMAIN`（Terraform の `preview_domain`、または空）、サインインの設定、`SUPER_ADMIN_EMAILS`。`AF_TRUSTED_PROXY_HOPS=2` はそのまま（[7. ロードバランサーの接続制限を確認する](#7-ロードバランサーの接続制限を確認する)） |
| `kustomization.yaml` | `images:` の CP のイメージとリリースのタグ |
| `base/cp-data.yaml` | CP 自身のディスクとして 20 GiB を要求する。内部の Git プロバイダーにそれ以上のデータを置くなら、コピーの中でパッチを当てる |

### リポジトリ外にオーバーレイを保存する

オーバーレイは Agent Fleet のクローンの外にある管理用リポジトリまたはシークレットストアに保存します。

- **相対パス**。`resources: ../../base` と、`components:` の `../../components/gke`、`../../components/params` は、同梱の `deploy/kubernetes/overlays/<name>/` からの相対パスです。保存先のオーバーレイから、クローンの `deploy/kubernetes/base` と `deploy/kubernetes/components/…` を参照する相対パスに変更します。
- **`OVERLAY`**。シェルごとに `OVERLAY=<your overlay>` を設定します。このガイドのコマンドは、オーバーレイの読み取りと適用に `$OVERLAY` を使用します。
- **`newName`**。コピーした `images:` には、Artifact Registry パスのプレースホルダーが入っています。公開イメージ（`ghcr.io/k-k1/agent-fleet/…`）を使う場合は `newName` を削除し、`newTag` を残します。Artifact Registry を使う場合は、そのリポジトリを `newName` に指定します。

`kubectl kustomize` は絶対パスによるディレクトリ参照を拒否します（`new root '…' cannot be absolute`）。適用前に `kubectl kustomize <your overlay>` で確認します。

### 外向き通信のイベントを保存する（任意）

CP は、生の外向き通信のイベントを消す前に、終わった日（UTC）ごとに Cloud Storage に書き出せます（`AF_EGRESS_ARCHIVE_URL`）。この設定の説明は [外向き通信を制御する](../secure/egress.ja.md#ログの保持とアーカイブ) にあります。デフォルトはオフで、`egress_archive = false` なら plan にバケットも権限も CP の新しい設定も出ません。

| 変数 | デフォルト | 意味 |
|---|---|---|
| `egress_archive` | `false` | `true` でオンにする |
| `egress_archive_existing_bucket` | `""` | すでにあるバケットの名前。モジュールは CP の権限だけを管理する。空なら `<name_prefix>-egress-archive-<project_id>` を作る |
| `egress_archive_prefix` | `""` | バケットの中のオブジェクトの接頭辞（CP はすでに `egress/` の下に書く）。`A-Za-z0-9._-` からなるセグメントを 1 つのスラッシュでつなぐ（`team/prod`）。`.` や `..` のセグメント、`#?%`、両端のスラッシュは使えない |
| `egress_archive_location` | `""` | 作るバケットの場所。空なら `region` |
| `egress_archive_retention_days` | `null` | 保存したオブジェクトをこの日数で消す（作ったバケットだけ）。`null` なら消さない。イベントが消されたあとは、保存したものが唯一のコピーになる |

- 作るバケットは、均一なバケットレベルのアクセスと公開アクセスの防止が強制され、`force_destroy = false` です。保存した日のデータが残っているバケットがあると、破棄はそこで止まります。
- CP の既存の Google サービスアカウント（Workload Identity のもの。2 つ目の ID は作りません）に、**そのバケットだけについて** `roles/storage.objectCreator` と `roles/storage.objectViewer` が付きます。
- 閲覧のロールは省けません。次の実行は、すでに書いた日を読み返して確かめます。このロールがない場合は読み取りが 403 になり、その日のイベントで削除処理が停止します。
- 指定したバケットは、その 2 つの IAM メンバー以外は変更しません。公開アクセスの防止は自分でオンのままにします。

`cp.env` は、`terraform output` が成功したときだけ書き換えます。古いキーを消し、出力に行があるときだけ現在の行を足します。出力が空なら保存はオフです。このときキーを残すと、権限のなくなったバケットに CP が書き込み続けます。

```bash
if line=$($TF output -raw egress_archive_env); then
  sed -i '/^AF_EGRESS_ARCHIVE_URL=/d' "$OVERLAY/cp.env"
  [ -z "$line" ] || printf '%s\n' "$line" >> "$OVERLAY/cp.env"
else
  echo "terraform output failed: cp.env left as it was" >&2; false
fi
```

- 読み取りの失敗（バックエンドのエラー、`-chdir` の間違い、出力がまだない）を「オフ」と取り違えないためです。取り違えるとキーが消え、次の適用で保存せずにイベントが消されます。読み取りに失敗するとブロックは 0 以外で終わるので、そのときは適用し直さないでください。
- 終わったらオーバーレイを適用し直します。`kustomize` はキーが重なった `cp.env` を拒むので、2 回足さないでください。

## 6. オーバーレイを適用し、Secret を作る

CP は Secret `af-cp-secrets` を 1 つ読みます。マニフェストには入っていません。Namespace ができたら作ります。

```bash
kubectl config current-context                # まだこのクラスター（手順 3）
kubectl apply -k "$OVERLAY"
kubectl -n "$PREFIX-cp" create secret generic af-cp-secrets \
  --from-literal=AF_MASTER_KEY="$(cat master-key)" \
  --from-literal=AF_COOKIE_SECRET="$(openssl rand -hex 32)" \
  --from-literal=GOOGLE_OAUTH_CLIENT_SECRET="$(cat google-client-secret)"
```

- Secret ができるまで、CP の Pod は `CreateContainerConfigError` で待ち、できると自分で起動します。
- `AF_MASTER_KEY` は `head -c 32 /dev/urandom | base64` で作ります（compose と同じです）。Kubernetes の Secret や手元のファイルだけでなく、このクラスターより長く残る場所（Secret Manager やシークレットストア）に保管します（P14）。
- 新規クラスターへの移行や `af-cp-secrets` の削除に伴って CP を再作成するときは、同じキーが必要です。別のキーでは既存のデータを復号できません。
- ほかのサインインのシークレット（`AF_OIDC_<ID>_CLIENT_SECRET`、`GITHUB_OAUTH_CLIENT_SECRET`）も同じ Secret に入れます。
- 1 つを入れ替えるときは、`kubectl create secret … --dry-run=client -o yaml | kubectl apply -f -` のあと `kubectl -n "$PREFIX-cp" rollout restart deployment/af-cp` を実行します。

キーの要件は [デプロイメントのキーを扱う](../secure/deployment-keys.ja.md) にあります。

## 7. ロードバランサーの接続制限を確認する

Gateway `af-cp`（`components/gke/gateway.yaml`）によって、GKE に**グローバル外部**アプリケーションロードバランサーが作成されます。従来版は、バックエンドのタイムアウトで使用中の WebSocket も閉じるため使用しません。

ターミナル、ミラー、ブラウザペインは WebSocket を使用します。

| WebSocket の状態 | 切断条件 |
|---|---|
| アイドル（入力のないターミナルや非アクティブなセッション） | バックエンドサービスの `timeoutSec` が経過すると切断されます。デフォルトは 30 秒です。同じファイルの `GCPBackendPolicy` `af-cp` は 3600 秒に設定します。 |
| 使用中 | `timeoutSec` にかかわらず 24 時間後に切断されます。この制限は無効にできないため、Console が再接続します。 |

`timeoutSec` を変更するには、ファイルを編集してオーバーレイを `kubectl apply -k` で再適用します。GKE は数分以内にバックエンドサービスを更新します。値は `gcloud compute backend-services list --project "$PROJECT"` で確認できます。

Console は同じソケットに 5 秒ごとに往復 ping を、15 秒ごとにハートビートを送ります。検証では入力のないターミナルが 3600 秒の `timeoutSec` を 67 分以上超えて接続を維持しました。ping により接続がアイドルと判定されなかったためです。

非表示タブ、ページのフリーズ、マシンのスリープでは、ブラウザがタイマーを遅延または停止することがあります。その場合の動作は未検証です。

> [!NOTE]
> 24 時間の切断は未検証です。CP の再起動による強制切断では、ターミナルペインに `[disconnected]` が表示され、クリックするとページを再読み込みせず数秒で再接続しました。シェルと tmux セッションは維持されました。ロードバランサーによる切断もブラウザには同じ異常切断として通知されるため、同じ手順で再接続できます。

### `AF_TRUSTED_PROXY_HOPS` は 2 のまま

ロードバランサーは、受け取った `X-Forwarded-For` に `<client>, <load balancer>` を足し、CP は右から数えます。ロードバランサーの前に何もなければ、2 で実際のクライアントを指します。

- 前に CDN やプロキシを置いて値を上げてよいのは、ロードバランサーにそのプロキシからしか届かず（たとえばプロキシのアドレスだけを通す Cloud Armor のポリシー）、**かつ**プロキシがどのエントリを足すか置き換えるかを確かめたときだけです。
- そうでないと、自分で `X-Forwarded-For` を付けてロードバランサーに直接送ったクライアントが、CP から見えるアドレスを自由に選べ、テナントのネットワーク制限をすり抜けられます。
- この構成は、ロードバランサーの前のプロキシをサポートしません。

## 8. デプロイメントを検証する

```bash
kubectl -n "$PREFIX-cp" rollout status deployment/af-cp
kubectl get ns "$PREFIX-ws" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}'   # restricted になる
kubectl -n "$PREFIX-cp" get pvc af-cp-data    # Bound になる
kubectl -n "$PREFIX-cp" get gateway af-cp     # PROGRAMMED が True、ADDRESS が lb_address
curl -sS https://<fqdn>/readyz
```

**`/readyz` が成功するまで待機します。** ロールアウトが終わっても、ロードバランサーの準備ができたとは限りません。

- CP の準備ができてから `/readyz` が 200 を返すまで、5〜6 分かかったことがあります。そのあいだ、DNS はすでに新しいアドレスを指していても、`curl` は `000`（接続なし）を返しました。
- Gateway が `PROGRAMMED True` になってからも、`/readyz` が約 4 分 `000` を返し続けたことがあります。

応答するまでくり返します。

```bash
until [ "$(curl -sS -m 10 -o /dev/null -w '%{http_code}' https://<fqdn>/readyz)" = 200 ]; do sleep 30; done
```

`kubectl -n "$PREFIX-cp" get gateway af-cp -w` で Gateway 自体の状態を確認できます。`kubectl wait --for=condition=Programmed gateway/af-cp` は、同じ理由で早く終わりすぎるはずです（試してはいません）。

### CP のサービスアカウント権限

どの行も、コメントに示した答えを返す必要があります。

```bash
SA=system:serviceaccount:$PREFIX-cp:af-cp
kubectl auth can-i create statefulsets -n "$PREFIX-ws" --as $SA       # yes
kubectl auth can-i delete pods -n "$PREFIX-ws" --as $SA               # yes（消去用の Pod）
kubectl auth can-i patch namespaces --as $SA                          # no
kubectl auth can-i create networkpolicies -n "$PREFIX-ws" --as $SA    # no
kubectl auth can-i list storageclasses --as $SA                       # no
kubectl auth can-i get "storageclass/$PREFIX-workspace" --as $SA      # yes
kubectl auth can-i create pods -n "$PREFIX-cp" --as $SA               # no
```

### NodeLocal DNSCache の無効化

P11 です。何も表示されなければ正しい状態です。

```bash
kubectl -n kube-system get pods -l k8s-app=node-local-dns
```

### ワークスペースの配置と DNS 名前解決

サインインしてワークスペースを起動し、その Pod がワークスペースのプールで動き、名前解決できることを確かめます。

```bash
kubectl -n "$PREFIX-ws" get pods -o wide -l agent-fleet.io/workspace
kubectl -n "$PREFIX-ws" exec <pod> -- getent hosts github.com     # 空ではなくアドレスが出る
```

### ワークスペースからノードへの接続制限

ワークスペースからは、自分のノードも含め、どのノードにも届かないはずです（P15）。Pod 自身が `open` か `closed` を報告します。

- ノードの行はすべて `closed`、最後の対照の行は `open` であることを確認します。
- `ERROR` の行が出る、またはノードの行が 1 つもない場合、その検証は無効です。

```bash
nodes=$(kubectl get nodes -o jsonpath='{.items[*].status.addresses[?(@.type=="InternalIP")].address}') \
  && [ -n "$nodes" ] || echo "ERROR: could not list the nodes"
probe() {  # 使い方: probe <ip> <port>
  kubectl -n "$PREFIX-ws" exec <pod> -- bash -c \
    "if timeout 3 bash -c 'exec 3<>/dev/tcp/$1/$2' 2>/dev/null; then echo '$1:$2 open'; else echo '$1:$2 closed'; fi" \
    || echo "$1:$2 ERROR: exec failed"
}
for ip in $nodes; do for port in 22 10250 10256; do probe "$ip" "$port"; done; done
probe 1.1.1.1 443
```

### ホームディレクトリの所有権

そのワークスペースのターミナルで確かめます。ホームディレクトリの所有者が `dev` で、ほかの誰も書き込めない状態でないと、`af-gcloud-exec` と `af-aws-exec` はその下に状態を置くのを拒否します。

```bash
stat -c '%U:%G %A' /home/dev    # dev:dev drwxr-sr-x。グループとその他に w がない（s は fsGroup によるもので問題ない）
```

- ホームディレクトリは、ホームディレクトリ用の claim の中のディレクトリ `.af-home` です。`dev` として動く init コンテナが、エージェントの起動前にそれを作り、以前のホームディレクトリのファイルをそこへ移します。
- claim のルートは、kubelet が残したとおり `root:dev` でグループ書き込みつきのままです。

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| CP の Pod が `CreateContainerConfigError` のままの場合 | `af-cp-secrets` が未作成です。[手順 6](#6-オーバーレイを適用しsecret-を作る)で作成すると Pod が自動で起動します。 |
| `curl https://<fqdn>/readyz` が `000` を返した場合 | ロードバランサーの準備中です。準備には数分かかるため、[手順 8](#8-デプロイメントを検証する)のループで待ちます。 |
| 証明書が `ACTIVE` にならない場合 | DNS の認証レコードをまだ名前解決できません。通常は 1 時間以内に `ACTIVE` になります。 |
| ワークスペースの Pod が `Pending` のままで、スケールアップが `QUOTA_EXCEEDED` になった場合 | SSD クォータを使い切っています。[GKE のディスククォータ](overview.ja.md#ディスククォータgke)を参照してください。 |
| ワークスペースの Pod が `Init` で停止した場合 | `kubectl logs <pod> -c home-layout` で原因を確認します。ロールバック後は[ホームディレクトリの配置より前のバージョンに戻す](upgrade.ja.md#ホームディレクトリの配置より前のバージョンに戻す)も参照してください。 |
| ワークスペースからの名前解決がすべて失敗した場合 | NodeLocal DNSCache が有効になっています（P11）。 |
| `kubectl kustomize` が `new root '…' cannot be absolute` を返した場合 | オーバーレイが絶対パスを指定しています。[オーバーレイのパス設定](#リポジトリ外にオーバーレイを保存する)を参照してください。 |

## 関連

- [Kubernetes へのデプロイを準備する](prepare.ja.md)
- [Kubernetes デプロイメントの概要](overview.ja.md)
- [バックアップ・復元する](backup.ja.md)：最初の起動のあとに、CP のディスクにスナップショットスケジュールを入れます
- [アラートを設定する](alerts.ja.md)
- [サインインの方法を設定する](../signin/overview.ja.md)
