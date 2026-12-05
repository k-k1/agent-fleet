---
audience: "デプロイメントの様子がおかしいときに切り分けるデプロイメント管理者（ホストのターミナルを扱う人）"
source_of_truth: "コマンドは `deploy/` 配下の runbook とスクリプト（記述が食い違ったら、このページのバグ）"
---

# デプロイメントの問題を診断する

[English](checklist.md) | 日本語

ログ、ヘルスチェック、報告された症状を使用して Agent Fleet デプロイメントの問題を診断します。Compose のコマンド例は `deploy/compose/` で実行します。修復手順は[Docker Compose で構築する](../compose/install.ja.md)など、該当するデプロイ形態の手順を参照してください。

すべてのメンバーに影響する場合はデプロイメントを確認します。1 人だけに影響する場合は、そのメンバーのアカウントとワークスペースから確認します。

## ヘルス、レディネス、ログ

| 確認項目 | コマンド | 確認できる情報 |
|---|---|---|
| Control Plane ログ | `docker compose logs -f cp` | 起動やサインインの失敗理由 |
| プロセスのヘルス | `curl -s http://127.0.0.1:8099/healthz` | プロセスが稼働中の場合は `ok` |
| レディネス | `curl -s http://127.0.0.1:8099/readyz` | データベースへの接続を含め、サービスの準備が完了している場合は `ok` |

> [!WARNING]
> `/healthz` が確認するのはプロセスの稼働状態です。`/healthz` が `ok` を返し、ロードバランサーのターゲットが正常でも、API が HTTP 500 を返すことがあります。
> 利用者から問題の報告があった場合は、`/healthz` が `ok` でも `/readyz` を確認してください。

## 症状

| 症状 | 確認方法 |
|---|---|
| Control Plane の起動エラー | `docker compose logs cp` を実行し、`/healthz` が `ok` を返すか確認します。 |
| 全部 500 なのにヘルスチェックは `ok` | `/readyz` が `503` なら DB です。パスワードがローテーションされるマネージド DB では、ローテーション前から動いている Control Plane が古いパスワードを持ったままのことがあります。ログを `DB_UNAVAILABLE` と `DB_SECRET_REFRESH_FAILED` で探し、Control Plane のタスクを再作成してパスワードを読み直します。 |
| docker.sock で permission denied | `DOCKER_GID` がホストの Docker グループ ID と一致するか確認します（[制約 C](#docker-ホストの要件)）。 |
| ワークスペースは起動するのにホームディレクトリが空 | `DATA_DIR` が Control Plane コンテナの内外と復元後で同じ絶対パスか確認します（[制約 B](#docker-ホストの要件)）。 |
| 起動済みワークスペースへの接続エラー | Control Plane と Caddy の両方に `network_mode: host` が設定されていることを確認します（[制約 A](#docker-ホストの要件)）。 |
| ワークスペースからのみ Control Plane の URL に接続不可 | [ワークスペースから公開 URL に届かない場合の対処](#ワークスペースから公開-url-に届かない)を参照してください。 |
| TLS 証明書の発行失敗 | [TLS 証明書の発行失敗時の対処](#tls-の証明書が発行されない)を参照してください。 |
| サインインの拒否、ボタンの非表示、削除済みユーザーのアクセス | [サインインの問題を診断する](cannot-login.ja.md)を参照してください。 |
| 起動エラー `AF_WORKSPACE_DEK=random needs AF_KEY_CUSTODIAN=kms` | ホームごとのキーには KMS のキー管理が必要です。`AF_KEY_CUSTODIAN=kms`（と `AF_KMS_KEY_ID`）を設定するか、`AF_WORKSPACE_DEK` を外します（[ホームごとにキーを分ける](../keys/home-keys.ja.md)）。 |
| ワークスペース起動エラー `open the home's credential-store key` | KMS に届かないか、キーが無効か、拒否されています。master キーにフォールバックする経路はありません。KMS へのアクセスを直してから起動し直します（[ホームごとにキーを分ける](../keys/home-keys.ja.md)）。 |
| 復元後の認証情報の書き込み拒否とログの `unreadable` | ストアがホームディレクトリのキーに移る前の状態から復元されています。Control Plane と同じ環境で `af-cp home-dek-status --remigrate <membership-id>` を実行し、ワークスペースを起動し直します（[ホームごとにキーを分ける](../keys/home-keys.ja.md#移す前の写しを戻したとき)）。 |
| ワークスペースログの `[entrypoint] WARN: npm boot-install failed (retrying next start)` | CLI のインストールに失敗しました（ホームディレクトリが満杯・ネットワーク・チェックサム）。次の起動でやり直します。名簿のカードには「直近の起動で CLI のインストールに失敗しました」と出ます（[メンバーの状況を見る](../../admin/members/roster.ja.md#要対応のカードに手を打つ)）。 |

## Docker ホストの要件

Control Plane はコンテナですが、ホストの Docker を外から動かします。この方式には、破っても**エラーにならずに静かにおかしくなる**制約が 3 つあります。
compose の定義はこれらをすでに満たしているので、compose を自分で変えたときや、症状から見当を付けたいときに読みます。
Mac では A の扱いが変わります（[Apple Silicon Mac で実行する](../compose/macos.ja.md#オーバーレイの動作)）。

| 制約 | 守ること | 破ったときの症状 |
|---|---|---|
| A. ホストのネットワーク | Control Plane と Caddy の両方を `network_mode: host` にする。ワークスペースはホストの `127.0.0.1:<port>` に公開されるため | 起動したワークスペースにブラウザから届かない |
| B. `DATA_DIR` の絶対パス | Control Plane の内側でも、`DATA_DIR` が同じ絶対パスになるようにマウントする。ワークスペースの `-v` はホストのパスで作られるため | ワークスペースは起動するのにホームディレクトリが空・作業が見当たらない |
| C. ユーザーと docker グループ | `user: "1000:1000"` と `group_add: <DOCKER_GID>` にする。ホームディレクトリは uid 1000 で作られ、Control Plane は docker のソケットを使うため | ソケットで permission denied になる、またはワークスペースが起動しない |

リストアのあとで B の症状が出たら、戻した先の `DATA_DIR` が元とパスで（少なくとも最後のディレクトリ名で）食い違っていないかを確かめます（[バックアップして復元する](../run/backup-restore.ja.md#復元する)）。

## ワークスペースから公開 URL に届かない

ホストからは届くのに、ワークスペースからは `PUBLIC_BASE_URL` への `curl` が拒否・リセットされます。ドキュメントの取得、ブランチ名の規則、MCP のレジストリ、
Control Plane 経由の git が一斉に失敗します。

公開 URL を受け付けるもの（トンネルやリバースプロキシ）が、Docker のブリッジからの接続を受け付けなくなっています（特定のインターフェースに bind し直したなど）。
ワークスペース専用のリスナーを設定し（`AF_CP_INTERNAL_LISTEN` を docker0 のアドレスに、`AF_CP_INTERNAL_URL=http://host.docker.internal:<port>`）、
各ワークスペースを止めて起動し直します。手順は [ワークスペースから Control Plane への接続を復旧する](../compose/workspace-listener.ja.md) にあります。

## TLS の証明書が発行されない

Caddy が Let's Encrypt から証明書を取れないときは、次のどれかです。

- DNS の A・AAAA レコードがこのホストを指していない
- 80・443 番ポートに外から届かない（ファイアウォール）
- Let's Encrypt のレート制限に当たった

公開の DNS を用意できない閉じたネットワークでは、ACME を使わずに `tls internal`（自己署名）に切り替えます（[テナントとプロビジョニングの方式を決める](../install-decisions.ja.md#tls-証明書の選択肢)）。

## メールアドレスとアカウントの対応を確認する

`af-cp identity-email-check` は、複数のテナントで有効なメンバーシップを持つ人を**すべて**、ユーザーキー・メールアドレス・テナント・フラグ付きで並べる読み取り専用のレポートです。
`af-cp rewrap-keys` と同じ方法でメタデータのストアを開きます。

| フラグ | 意味 |
|---|---|
| `no_login` | サインインの方法が一度も結び付いていない。アドレスが本人のサインインから来ていない |
| `email_audited` | `identity.email_set`・`identity.email_change` の監査記録がある |
| `key_not_derived_from_email` | ユーザーキーが、そのアドレスから作られる形をしていない。ほかの人の招待にアドレスが付いたときの見え方 |

終了コード 0 はフラグなし、終了コード 1 はフラグの付いた人がいる、終了コード 2 はストアを読めなかったことを表します。
フラグは手がかりであって、結論ではありません。何かを変える前に、本人たちに確かめてください。

## 報告された問題を切り分ける

1. 複数のメンバーに影響するかを確認します。
   - 複数人に影響する場合は、Control Plane のログとヘルス、TLS、サインイン許可リスト、ホストのメモリを確認します。全員がサインインできない場合は許可リストと IdP、接続できない場合は Caddy、TLS、[Docker ホストネットワーク](#docker-ホストの要件)を確認します。
   - 1 人だけに影響する場合は、そのメンバーのアカウントとワークスペースを確認します。
2. 報告された症状を確認します。
   - サインインできない場合は許可リストを確認します。`AF_PROVISION=invite` の場合はテナントの名簿を確認します。
   - ワークスペースの問題は `af-ws-<user>` を確認します。複数人のホームが空の場合は [`DATA_DIR` の要件](#docker-ホストの要件)を確認します。エージェントに接続できない場合は、メンバーが Console からエージェントに再ログインします。
   - Console の操作は[やりたいことから探す](../../user/README.ja.md)を参照してください。
3. 原因を特定できない場合は、サニタイズされた `user_key` を使用して対象アドレスの処理を Control Plane ログで確認します。

## よくある質問

### `AF_MASTER_KEY` の紛失

保存済みのすべての認証情報と、**過去のすべてのバックアップが二度と復号できなくなります**。取り戻す方法はありません。
データとは別の安全な保管場所に、別々にバックアップしておきます（[脅威モデルと残るリスクを知る](../secure/threat-model.ja.md#残存リスクを軽減する)）。

### バックアップの内容

入るのは DB・各ユーザーのホームディレクトリ・平文の Claude の状態・Caddy の証明書です。入らないのは `shared/jvm`（取り直せます）と `AF_MASTER_KEY` です（[バックアップして復元する](../run/backup-restore.ja.md#バックアップの対象)）。

### オフラインデプロイメント

入れられます。GHCR のイメージを社内のレジストリにミラーして `REGISTRY` をそこに向けるか、`release.sh --save` と `load-images.sh` で持ち込みます。
TLS は `tls internal`、Claude は `CLAUDE_INSTALL=0` でイメージに入っているものを使います（[閉じたネットワークに入れる](../run/air-gapped.ja.md)）。
ただし、エージェントはモデルのエンドポイントに届かなければ動きません。

### ダウングレード

できません。マイグレーションは前方互換で自動的に適用され、古い Control Plane は新しいスキーマを読めません。
戻すときは、古いイメージに戻すのではなく、アップグレードの前に取ったバックアップからリストアします（[アップグレードする](../run/upgrade.ja.md)）。

### `docker compose down` 後もワークスペースが残る

正常です。ワークスペース（`af-ws-*`）は compose の管理外で、Control Plane が `docker run` で起動したものです。
止めるには管理パネルの強制停止を使うか、ホストごと止めるなら残った `af-ws-*` を別に `docker stop` します（[アイドル停止と強制停止を使う](../run/idle-stop.ja.md#ワークスペースを強制停止する)）。

### 高可用性と複数ホスト構成

1 社に 1 デプロイメントが前提です。compose では Control Plane が 1 台のホストの Docker を動かすので、ワークスペースは複数のホストに分散しません。
ecs・ecs-ec2 ではワークスペースを AWS 上に置きます（[デプロイ先を選ぶ](../choose.ja.md)）。Control Plane はどの形態でも 1 インスタンスで動き、HA の構成はありません。

### Google 以外のサインイン方法

Microsoft Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab は、設定だけで使えます（[サインインの方法を設定する](../signin/overview.ja.md)）。
SAML しかない IdP と LDAP は Control Plane では扱いません。oauth2-proxy・Keycloak・ALB の OIDC などのゲートウェイを前段に置き、`AUTH=proxy` でそのゲートウェイが付けるメールアドレスのヘッダーを信頼させます。

## 関連

- [サインインの問題を診断する](cannot-login.ja.md)
- [デプロイメントを運用する](../README.ja.md)
- [ロール — 誰が何をできるか](../../ref/roles.ja.md)
