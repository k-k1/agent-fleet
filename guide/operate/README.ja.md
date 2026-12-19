---
audience: "デプロイメントを構築し、上げ、守る人（ホストのターミナルとデプロイメント管理者の権限を持つ情シス / SRE）"
source_of_truth: "コマンドは `deploy/` 配下の runbook、各手順が何を決めているかはこの棚"
---

# デプロイメントを運用する

[English](README.md) | 日本語

セルフホストする Agent Fleet のデプロイ、保守、セキュリティ設定、トラブルシューティングの手順を案内します。

## はじめに

- [セルフホストの全体像](overview.ja.md)：導入前に、セルフホストの機能、前提条件、運用担当者の責任を確認します。
- [デプロイ先を選ぶ](choose.ja.md)：Compose、ネイティブパッケージ、AWS、Kubernetes の比較と、AWS の費用および外向き通信経路の比較を行います。

## インストール

- [インストールする](install.ja.md)：シークレットを生成し、サインインを設定して起動します。最初の管理者としてサインインし、メンバーを追加します。
- [デプロイメントで決めること](../ref/deploy-decisions.ja.md)：導入前に必要な構成の決定事項、導入後の変更可否、形態ごとの設定先を確認します。
- [テナントとプロビジョニングの方式を決める](install-decisions.ja.md)：TLS 証明書、招待制または自動プロビジョニング、テナントの分離とテナントごとのサインイン方法を設定します。

## 日々の運用

- [バックアップして復元する](run/backup-restore.ja.md)：`backup.sh` を定期実行し、別のホストに復元します。
- [アップグレードする](run/upgrade.ja.md)：新しいリリースを適用し、ワークスペースを新しいイメージに移行します。
- [閉じたネットワークに入れる](run/air-gapped.ja.md)：オフラインのホスト向けにイメージ、TLS、CLI、図のアイコンを準備します。
- [全エージェントに指示を配る](run/fleet-policy.ja.md)：フリート方針で、すべてのエージェントに運用ルールを適用します。
- [opencode の共有サーバーを運用する](run/opencode-server.ja.md)：ターミナルセッション用の共有サーバーと opencode のバージョンを管理します。
- [SSH ヘルパーを配布して更新する](run/ssh-helper.ja.md)：メンバーにインストールコマンドを渡し、Agent Fleet が受け付けるヘルパーのバージョンを設定し、ファイルをミラーします。
- [インターネットに公開する](run/public-internet.ja.md)：外部から到達可能なエンドポイントを確認し、公開範囲を制限します。
- [複数のデプロイメントを見分ける](run/deployment-label.ja.md)：デプロイメントごとに色とラベルを設定します。
- [アイドル停止と強制停止を使う](run/idle-stop.ja.md)：アイドル停止時間を設定し、応答しないワークスペースを強制停止し、デプロイメントを一時停止します。
- [Web Push をオンにする](run/web-push.ja.md)：プッシュ通知用の環境変数と接続先を設定し、メンバーのスマートフォンへの通知を有効にします。

## サインイン

- [サインインの方法を設定する](signin/overview.ja.md)：各 IdP に共通する前提条件、リダイレクト URI、設定先を確認し、サインインを検証します。
- [Google でサインインする](signin/google.ja.md)：Google Cloud Console で OAuth クライアントを作成し、`.env` に設定します。
- [Microsoft Entra ID でサインインする](signin/entra.ja.md)：Entra でアプリを登録し、issuer を自社のディレクトリに固定します。
- [GitHub でサインインする](signin/github.ja.md)：指定した GitHub 組織のメンバーにサインインを制限します。
- [そのほかの OIDC でサインインする](signin/oidc.ja.md)：Okta、Keycloak、Auth0、Cognito、GitLab などの OIDC プロバイダーを設定します。
- [テナント独自のサインインを承認する](signin/tenant-idp.ja.md)：テナントが登録した IdP を確認し、承認または無効化します。

## トラブルシューティング

- [デプロイメントの問題を診断する](diagnose/checklist.ja.md)：ログ、ヘルスチェック、症状別の表を確認します。Docker の 3 つの制約、TLS、よくある質問を参照できます。
- [サインインの問題を診断する](diagnose/cannot-login.ja.md)：サインインの拒否、ボタンの非表示、権限を取り消したユーザーが引き続きアクセスできる場合の原因を調べます。

## セキュリティ

- [脅威モデルと残るリスクを知る](secure/threat-model.ja.md)：分離境界と残存リスクを確認し、脆弱性を報告します。
- [デプロイメントのキーを扱う](secure/deployment-keys.ja.md)：`AF_MASTER_KEY` と `AF_COOKIE_SECRET` の要件を確認し、キーのないデプロイメントにキーを設定して既存の値を暗号化します。
- [外向きの通信を制御する](secure/egress.ja.md)：ワークスペースの外向き通信を監視し、許可リストで制限します。
- [Workspace SSH を有効にする](secure/workspace-ssh.ja.md)：デプロイメントでプレビューを有効にし、SSH セッションが及ぶ範囲を知り、接続の終了と元に戻す方法を確認します。
- [MCP と外部接続のサインインを運用する](secure/mcp.ja.md)：`/mcp` の OAuth を設定し、信頼するクライアントホストを指定して、アクセスログを確認します。
- [開発用サインインを使う](secure/dev-signin.ja.md)：`AUTH=dev` を使用できる環境を確認し、開発用 OIDC IdP を有効化または無効化します。
- [そのほかの運用上の制御](secure/controls.ja.md)：プレビュードメイン、サインイン許可リスト、監査ログ、ホストのクラウド ID を構成します。
- [アクセスを取り消す・super_admin を引き継ぐ](secure/offboarding.ja.md)：ユーザーのアクセスを取り消し、すべてのセッションを終了し、デプロイメント管理者を変更します。

## キー

- [保存時のキーを AWS KMS にする](keys/kms.ja.md)：Control Plane の保存データを AWS KMS で暗号化し、切り替え前に保存した値を再暗号化します。
- [ホームごとにキーを分ける](keys/home-keys.ja.md)：AWS でホームごとにキーを分け、各メンバーの認証情報ストアを暗号化します。
- [ブリッジトークンを入れ替える](keys/bridge-tokens.ja.md)：メンバー 1 人または全員のワークスペーストークンを無効化します。

## ECS

- [ECS 構成の全体像](aws-ecs/overview.ja.md)：各スタックが作成するリソースと構築順序を確認します。
- [ECS へのデプロイメントを準備する](aws-ecs/prepare.ja.md)：事前に依頼する項目、変更できない設定、構築前の決定事項を確認します。
- [ECS に構築する](aws-ecs/install.ja.md)：アカウントを準備してスタックをデプロイし、イメージを push してサインインを確認します。
- [パラメータで任意の機能をオンにする](aws-ecs/options.ja.md)：プレビュー用サブドメイン、KMS、リモート MCP、提供ルート、タイマー、外部エンジン、WAF を有効にします。
- [データベースに届かないときのアラームを設定する](aws-ecs/alarms.ja.md)：Control Plane からデータベースに接続できない場合のメール通知を設定します。
- [アップグレードする](aws-ecs/upgrade.ja.md)：`update.sh` で更新、復元、パラメータの初期化を行います。
- [テンプレートのサイズの上限に気をつける](aws-ecs/template-size.ja.md)：51,200 バイトを超える `30-ingress` テンプレートを S3 経由でデプロイします。
- [デプロイに必要な IAM 権限](aws-ecs/iam.ja.md)：デプロイ担当者や CI にサービスごとの最小権限を付与します。
- [ワークスペースのサイズを決める](aws-ecs/workspace-size.ja.md)：ワークスペースのデフォルトの CPU、メモリ、作業ディスクと、EFS からキャッシュを移す条件を設定します。
- [決まった時刻の起動を有効にする](aws-ecs/schedules.ja.md)：スケジューラーを停止するか、起動の遅いデプロイメントで待機時間を延長します。
- [外向きの IP アドレスを固定する](aws-ecs/egress-ip.ja.md)：許可リスト用の外向き IP アドレスを確認し、再作成後も同じアドレスを使用できるようにします。
- [外向きの通信をゲートウェイで制御する](aws-ecs/egress-gateway.ja.md)：ワークスペースの通信を egress ゲートウェイに通し、アドレスの登録、一時停止、復元を行います。
- [日本語の読み上げを足す](aws-ecs/tts.ja.md)：VOICEVOX スタックを構築し、自動起動と自動停止を調整します。
- [推論エンジンを足す](aws-ecs/engines.ja.md)：GPU エンジンのスタックを構築し、モデルを S3 に手動で配置して、動作を調整します。
- [費用を抑える](aws-ecs/cost.ja.md)：固定費と削減方法を確認し、稼働中のスタックを S3 ゲートウェイエンドポイントに移行します。
- [EFS をバックアップ・復元する](aws-ecs/backup.ja.md)：EFS の日次バックアップを有効にし、メンバー 1 人分またはファイルシステム全体を復元します。
- [スクリプトで構築・一時停止・撤去する](aws-ecs/lifecycle.ja.md)：デプロイメントを記録して一時停止と再開を行い、各スクリプトの処理内容と順序を確認します。
- [撤去する](aws-ecs/teardown.ja.md)：リソースを依存関係に沿って削除し、残存リソースを確認します。
- [EC2 スロットプールを使い始める](aws-ecs/slot-pool.ja.md)：EBS ホームディレクトリを使用する `ecs-ec2` スロットにワークスペースを配置し、動作と費用の違いを確認します。
- [スロットのマシンの種類を選ぶ](aws-ecs/slot-types.ja.md)：低価格のインスタンスタイプや Graviton などのスロットクラスを用意し、デフォルトを設定します。
- [ホームの休止と予備のコピーを設定する](aws-ecs/slot-homes.ja.md)：未使用のホームを退避し、別の AZ へのコピー、復元、ワークスペースの破棄を行います。
- [スロットを入れ替える・止める](aws-ecs/slot-maintenance.ja.md)：`ecs-ec2` の古いスロットを交換し、応答しないスロットを検出して停止します。
- [スロットプールで困ったとき](aws-ecs/slot-troubleshooting.ja.md)：スロットやホームディレクトリの問題を症状から診断し、隔離されたスロットを削除します。
- [ECS で困ったとき](aws-ecs/troubleshooting.ja.md)：構築、アップグレード、起動時の問題を症状から診断します。

## 推論エンジン

- [自前の GPU で推論エンジンを動かす](engines/gpu.ja.md)：役割ごとのモード、アイドル停止時間、GPU インスタンスクラスを設定し、すべての画像から除外する語を指定します。
- [推論エンジンにモデルを取り込む](engines/models.ja.md)：Hugging Face や Civitai のモデルを取り込んで有効にし、テナントに取り込みを許可します。
- [推論エンジンの状態と履歴を見る](engines/status.ja.md)：稼働中のインスタンスとリクエストを確認し、14 日間の稼働履歴を参照します。
- [読み上げエンジンを動かす](engines/read-aloud.ja.md)：VOICEVOX エンジンを起動し、共通の読み仮名辞書を作成します。
- [自前の ComfyUI で画像を生成する](engines/comfyui.ja.md)：画像エンジンをネットワーク内の ComfyUI に接続し、モデルを登録してアクセス経路を制限します。
- [別のデプロイメントのエンジンを借りる](engines/borrow.ja.md)：自分のホストから AWS 上の Agent Fleet のチャットと画像エンジンを使用し、貸出側でトークンを発行します。
- [LAN の llama.cpp でチャットする](engines/llama-cpp.ja.md)：チャットエンジンをネットワーク内の llama-server に接続します。

## Docker Compose

- [Docker Compose のデプロイを準備する](compose/prepare.ja.md)：Linux ホスト 1 台または EC2 1 台への構築に先立って、依頼事項、変更できない設定、決定事項を確認します。
- [Docker Compose で構築する](compose/install.ja.md)：`.env` を設定し、公開リリースまたはソースビルドで起動して、最初の管理者としてサインインします。
- [Apple Silicon Mac で実行する](compose/macos.ja.md)：Apple Silicon Mac の Docker エンジンまたは Linux VM で、シングルユーザー構成を実行します。
- [自分用のデプロイメントに Tailscale 経由でアクセスする](compose/remote-access.ja.md)：Tailscale の Serve または Funnel と Personal mode の Google クライアントで、自宅サーバーの Console をほかの端末から開きます。
- [ワークスペースから Control Plane への接続を復旧する](compose/workspace-listener.ja.md)：ワークスペース専用リスナーで、ホスト内から Control Plane に接続できるようにします。

## ネイティブパッケージ

- [ネイティブパッケージを入れる](native/install.ja.md)：Docker のないシングルユーザーの Linux や WSL2 にインストールし、`af start` で起動します。
- [ネイティブパッケージを更新する](native/update.ja.md)：更新を取得して再起動で適用し、バージョンを固定するか、オフラインのホストに転送します。
- [systemd で Agent Fleet をサービスとして実行する](native/service.ja.md)：`af start` を systemd のユーザーサービスとして実行し、ターミナルを閉じた後も稼働させます。
- [リセット・アンインストールする](native/uninstall.ja.md)：データをリセットするか、Agent Fleet をホストから削除します。

## そのほかの構成

- [WSL2 で Agent Fleet を実行する](wsl.ja.md)：WSL2 内の Docker で、サインインなしのシングルユーザー構成を試します。
- [EC2 1 台に構築する](aws-ec2-single.ja.md)：CloudFormation で EC2 を 1 台構築し、リリースバンドルを使用して Docker Compose で実行します。

## Kubernetes

- [Kubernetes 構成の全体像](kubernetes/overview.ja.md)：作成されるリソースと配置先、クラスターの前提条件、GKE のディスク割り当てを確認します。
- [Kubernetes へのデプロイメントを準備する](kubernetes/prepare.ja.md)：事前に依頼する項目、変更できない設定、構築前の決定事項を確認します。
- [GKE に構築する](kubernetes/gke.ja.md)：Terraform とマニフェストを使用し、プロジェクトの準備からロードバランサーの検証まで行います。
- [ほかのクラスターに構築する](kubernetes/other-clusters.ja.md)：汎用オーバーレイから GKE 以外のクラスターにデプロイします。
- [CP をアップグレードする](kubernetes/upgrade.ja.md)：バックアップを取得して Control Plane を更新し、必要に応じて元に戻します。
- [バックアップ・復元する](kubernetes/backup.ja.md)：Control Plane のディスクにスナップショットをスケジュールし、データベースとディスクの復元をリハーサルします。
- [アラートを設定する](kubernetes/alerts.ja.md)：Control Plane、証明書、起動できないワークスペース、ノードのディスクを Cloud Monitoring で監視します。
- [ノードを入れ替える・止まったノードに対処する](kubernetes/nodes.ja.md)：セッションを切断せずにノードを交換し、応答しないノードの復旧と破棄後のクリーンアップを行います。
- [一時停止する・費用を見る](kubernetes/pause.ja.md)：`pause.sh` でデプロイメントを一時停止し、費用を確認します。
- [撤去する](kubernetes/teardown.ja.md)：デプロイメントと残存リソースを削除します。

形態ごとの対応機能は[デプロイ形態](../ref/deploy-targets.ja.md)、ロールごとの権限は[ロールとできること](../ref/roles.ja.md)を参照してください。
