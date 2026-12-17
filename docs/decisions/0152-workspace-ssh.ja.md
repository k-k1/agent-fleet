# 0152. Control Plane 経由の Workspace SSH

[English](0152-workspace-ssh.md) | 日本語

- 状態: **提案中**（2026-12-12）。判断対象は、利用を限定したプレビューを実装するかどうか。公式資料と `c5c7abbcf` 時点のコードに基づく設計。
- Follow-ups: #6183
- 関連: [0113](0113-member-origin-mark.ja.md)（Agent に伝えるメンバー権限）、[0122](0122-egress-gateway.ja.md)（外向き通信の制御）、[#4275](https://github.com/k-k1/agent-fleet/issues/4275)（ACP クライアントからの Agent Fleet セッション操作）。

## 背景

Claude Code Desktop は SSH 経由でヘルパーと Claude Code を導入し、実行できる。Codex は OpenSSH 設定の具体的なホスト名を検出し、接続先のログインシェルから app-server を起動する。これらのクライアントは Workspace にある作業コピー、依存関係、計算資源を使える。作業コピーにしかない変更にもアクセスできる。起動した会話は各クライアントが管理する。Agent Fleet の Managed Codex は専用の実行環境を監督しており、外部で始まった会話は登録しない。Agent Fleet の既存セッションを操作する用途には MCP と [#4275](https://github.com/k-k1/agent-fleet/issues/4275) がある。 [Claude Code Desktop](https://code.claude.com/docs/en/desktop#ssh-sessions) · [Codex のリモート接続](https://learn.chatgpt.com/docs/remote-connections) · [Agent Fleet のセッションモデル](../build/04-agent.ja.md#42-セッションモデル)

現在の Control Plane はメンバーシップを解決し、認証済みのリクエストを Workspace Agent に中継する。プレビューは HTTP アプリのリバースプロキシ。SSH には専用のストリームと、そこに与える権限の定義が必要になる。 [Agent Fleet のアーキテクチャ](../build/01-architecture.ja.md)

## プレビューの提案

開発者の端末に OpenSSH の具体的なホスト名を登録する。`ProxyCommand` でローカルヘルパーを呼び、Agent Fleet でサインインして認証済みの HTTPS WebSocket ストリームを開く。Control Plane は本人の起動済み Workspace を解決する。Workspace Agent がその Workspace 内に固定した非公開 SSH エンドポイントへ中継する。既定は無効とし、デプロイメントでの有効化とテナントでの明示的な許可を求める。初期候補は Docker と `ecs-ec2`。 [Claude のプロキシ対応](https://code.claude.com/docs/en/desktop#use-variables-from-your-shell-in-a-proxycommand) · [Coder の SSH 設定](https://coder.com/docs/reference/cli/config-ssh/)

- **本人確認。** ローカルヘルパーには、デプロイメント、メンバーシップ、Workspace に束縛した短命の専用許可を発行する。ストリームを開くたびに認可を確認し、その時点で起動している Workspace の世代に紐づける。SSH ホスト検証を有効にし、論理的な Workspace の識別子と結び付ける。鍵のローテーションと Workspace の交換時の動作を合わせて定義する。クライアントの接続許可はローカルヘルパーが使う。SSH エンドポイントはクライアントを認証し、非特権のユーザーと明示した実行環境でリモートプロセスを起動する。
- **失効。** テナントでの無効化、メンバー削除、接続許可の取り消し、Workspace の停止で、対象のストリームを切断し新規接続を拒否する。複数の Control Plane にまたがって確認する。認可を確認できないレプリカ上でも、接続の存続時間に上限を設ける。切断後に残るクライアントのヘルパーと子プロセスには独立したライフサイクルがある。実データを使う前に、運用者が無関係な AF セッションを落とさずに対象のプロセス群を特定して停止できることを確かめる。Workspace の強制停止はプレビューとその利用期限に優先する。
- **権限。** 初回の受け入れには対話シェル、非対話コマンド、SFTP サブシステムを必須とする。Claude Code Desktop の接続には SFTP が必要。プレビューで動作を確認したクライアントが必要とする SSH チャネルだけを許可する。初期は SSH エージェント転送、X11、汎用 TCP 転送を無効にする。Unix ソケット転送が必要と判明した場合は個別に評価する。SFTP やコマンド出力でも端末へのデータ転送は可能。利用許可の方針には、Workspace の外向き通信ルールとは独立にこの経路を含める。 [Claude Code Desktop の要件](https://code.claude.com/docs/en/desktop#ssh-sessions) · [OpenSSH サーバーの設定](https://man.openbsd.org/sshd_config) · [Agent Fleet の外向き通信制御](../../guide/operate/secure/egress.ja.md)
- **実行環境の管理。** 外部クライアントが書き込むセッションごとに専用の作業コピーを使い、クライアントランタイムの状態ディレクトリも分ける。ディレクトリの指定は状態の衝突を防ぐ。AF の認証情報、ソケット、ほかの作業コピーに対する実効的なアクセス範囲は OS レベルの分離で決まる。合成データと専用テストアカウントだけを使う互換性検証では、通常の Workspace ユーザーの UID を使ってよい。メンバー試用の前に、外部プロセスを AF 管理の認証情報、制御用ソケット、セッションの状態から OS レベルで隔離する。リンクされた worktree の共有により親の Git メタデータや AF の認証情報がその境界を越える場合、試用には専用クローンを使う。
- **接続の寿命と可視性。** 起動済みの Workspace に接続する。プレビュー利用中の稼働維持には、期限と理由が見える利用枠を設けられる。放置されたデスクトップ接続、keepalive、再接続の繰り返しで無期限に延長されることを防ぐ。監査ログに開始、拒否、失効、終了を、メンバー、Workspace、結果とともに記録する。認証情報とストリームの内容は監査対象から外す。停止が保留される場合は Console に外部接続が理由だと表示する。 [現在の自動停止ルール](../../guide/admin/resources/idle-stop.ja.md)

## クライアントの対応範囲

- **Windows での初回受け入れ。** SSH の基準に OpenSSH の `ssh` と `sftp`、エディタに VS Code Remote - SSH、エージェントに Claude Code Desktop と Codex Desktop を使う。VS Code ではまず Unix ソケットモードを試す。OpenSSH ではログイン、対話ターミナル、コマンドの終了コード、SFTP を確認する。各デスクトップアプリでは対象プロジェクトを開き、編集、テスト、再接続まで行う。 [VS Code のソケットモード](https://code.visualstudio.com/docs/remote/troubleshooting#improving-security-on-multi-user-servers)
- **JetBrains Remote Development。** 初回のあとに IntelliJ IDEA を代表として検証する。AF ヘルパー経由の接続、対象 IDE バックエンドに限定した転送、バックエンドのリソース使用量と稼働時間を確認する。IntelliJ IDEA は初回の受け入れ条件から外し、これらの検証を通過した段階で対応を明記する。 [IntelliJ IDEA から接続](https://www.jetbrains.com/help/idea/remote-development-starting-page.html) · [Gateway の転送要件](https://support.jetbrains.com/hc/en-us/articles/40159420798482-How-to-debug-port-forwarding-related-connection-issues-with-Gateway-remote-development)
- **その他のクライアント。** 公開仕様からヘルパーに接続する方法、SSH ホスト鍵の検証と認証、その用途で必要な SSH チャネルを確認する。足りない前提条件を記録し、実機確認済みと案内するのは受け入れ検証を通過したクライアントに限る。その他の JetBrains IDE、Eclipse、Obsidian の利用方法、ほかのエージェントアプリにはこの方針を適用する。SFTP でのファイル編集、ローカルコピーを開く操作、リモート IDE バックエンドの起動にはそれぞれ異なる要件がある。

PuTTY の **Local** プロキシと RLogin の **Proxy Command** は、それぞれの設定から同じローカルヘルパーを起動できる。RLogin は標準エラーを通信パイプに合流させるため、ヘルパーの診断出力は別の経路へ出す。Tera Term は、認可された Workspace 専用の中継を端末側に用意できれば、ローカル TCP ポートに通常の SSH 接続ができる。標準入出力を使うヘルパーだけではそのポートは用意されない。ループバックでの待ち受けは任意で、初回の受け入れ条件には含めない。追加する場合も AF の接続認可と失効を適用し、Workspace のホスト鍵を検証する。ここで挙げた 3 クライアントの接続経路は、仕様とソースで確認した範囲とする。 [PuTTY のプロキシ設定](https://the.earth.li/~sgtatham/putty/0.85/htmldoc/Chapter4.html#config-proxy-type) · [RLogin の変更履歴](https://kmiya-culti.github.io/RLogin/history.html) · [RLogin のパイプ処理](https://github.com/kmiya-culti/RLogin/blob/85f9ec25f6f408157bc45a6b53ab7a6a2f4b4097/RLogin/PipeSock.cpp#L199-L206) · [Tera Term の接続設定](https://teratermproject.github.io/manual/5/ja/menu/file-new.html)

## 検証先と受け入れ条件

| 段階 | 検証先 | 確認する結果 |
|---|---|---|
| クライアント互換性 | Docker を使えるマシン上の破棄可能な Docker Compose デプロイメント。合成リポジトリとテスト専用のプロバイダーアカウントを用意し、初回の対象クライアントを Windows で使う。 | まず非公開の標準 SSH ホストで基準を取り、次に設定したホスト名で HTTPS 中継を経由して同じ操作を繰り返す。各クライアントとリモートバイナリのバージョン、接続先の前提条件、SSH チャネル、転送設定、ヘルパーの寿命を記録する。VS Code のソケットモードは、汎用 TCP 転送を無効にした状態で必要な Unix ソケット転送を検証する。サーバーが許可する1接続あたりのセッション数の上限と、実測した並行接続数、接続ごとのセッション数を記録する。AF セッションとの並行動作を確認する。 |
| デプロイメントでの動作 | 既存の非本番 `ecs-ec2` サンドボックス。検証用テナントに使い捨てのメンバーを複数用意し、テナント越しの確認には別のテナントを使う。 | デプロイ済み HTTPS 入口で初回の受け入れ対象の操作を確認する。本人の Workspace へのルーティング、別メンバーと別テナントの拒否、失効時の切断、通常の自動停止、接続中の強制停止を確認する。Workspace の交換後に、新しい世代へ接続し、同じ論理 Workspace のホスト名でホスト鍵を検証できることを確認する。文書化した鍵ローテーションと信頼設定の更新手順を実行し、更新前の鍵や無関係な鍵をクライアントが拒否することを確認する。再接続で停止済み Workspace が起動しないことを確認する。監査イベントと、切断後に残ったプロセスの片付けを確認する。 |
| メンバー試用 | 実行環境の管理と失効の確認を通過したデプロイメントで、明示的に有効化した検証用テナント。 | 初回設定のあとも同じ使い方で戻ってくるかを見る。例として、AF の変更を普段のクライアントで開く、Workspace の環境に依存するテストを実行する。サポート工数と外部接続による稼働時間の増分を記録する。 |

広範な転送、Workspace ユーザーを超える権限、AF が管理する認証情報へのアクセスがクライアントの受け入れに必要なら、互換性検証の結果を持ち帰って判断し直す。プレビューの切り戻しは、機能を無効にしてストリームを閉じる。検証終了時にテストの接続許可、プロセス、作業コピー、一時基盤を片付ける。

## 代替案と影響

- **直接 SSH を受ける方式、または別管理の踏み台。** 単一の運用者にとっては単純で、なじみのあるネットワーク構成になる。外部から到達できるサービスが増え、各ランタイムの AF メンバーシップ、失効、Workspace の識別を第二の経路でも守る必要がある。
- **ACP または MCP。** AF の既存会話を続け、ライフサイクルと承認を使うのに適している。Workspace のファイルシステムやツールをデスクトップから使う用途には別の連携が要る。
- **Workspace Agent 内の SSH エンドポイント、または非公開のデーモン。** 互換性検証で SFTP、コマンド、ターミナル、ソケットの要件を確かめてから選ぶ。保守されているサーバー実装と必要な権限を評価する。設計上は、Workspace 内の専用エンドポイントに Agent 経由でのみ到達する。
- **製品の範囲。** プレビューが通れば、受け入れ検証を通過したクライアントから Workspace にアクセスする機能を提供できる。IDE 対応の拡大、自動起動、ベンダーの会話を AF に取り込む機能は、それぞれ製品判断を要する。デプロイメントでの確認が通り、AF のファイルや計算資源への繰り返し利用が見えたときに正式提供を判断する。

## 追記（2026-12-12）— 既存の EC2 single サンドボックスを最初に使う

Docker の段階では既存の非本番 `ec2-single` デプロイメントを使う。Docker Compose 上で `docker` ランタイムが動き、デスクトップアプリから実際の HTTPS 入口に接続できる。まず非公開の標準 SSH ホストで基準を取り、AF の中継は `ec2-single` 上の使い捨て Workspace と合成リポジトリで検証する。プロトタイプが対応した段階で、メンバーとテナントの分離、失効、監査イベント、自動停止、強制停止もそこで確認する。ホストの管理は Systems Manager を使い、中継には既存の HTTPS 入口を使う。開発ビルドの適用前に現在のイメージと Compose 設定を記録し、戻し方を確認する。 [EC2 single のデプロイメント](../../guide/operate/aws-ec2-single.ja.md) · [ランタイムの種類](../../guide/ref/deploy-targets.ja.md)

`ecs-ec2` に対応する際は、そのランタイムでも一連の検証を繰り返す。ロードバランサーと Service Connect を通る接続の寿命、別スロットへの Workspace の交換、Control Plane が複数ある場合のレプリカ間での失効を含める。Docker の結果で Docker プレビューの判断を進められる。 [ECS のアーキテクチャ](../../guide/operate/aws-ecs/overview.ja.md)

## 実測（2026-12-12）— amd64 の基準となる接続経路

`x86_64` の `ec2-single` サンドボックスで、Docker 29.10.2 はリリース済みの `linux/amd64` Workspace イメージを UID 1000 で実行した。イメージ内の OpenSSH クライアントは 10.0p2。そこから作った使い捨てコンテナにサーバーとテスト用中継を追加した。パッケージ導入後はループバックのみで、Workspace データのマウントや AF の認証情報は含めなかった。SSH サーバーと中継は、実効ケーパビリティなし、`no_new_privs` 有効の UID 1000 で動かした。

OpenSSH の直接接続で実行したコマンドは UID 1000 を返した。固定した SSH ホスト鍵を検証し、OpenSSH の `ProxyCommand` と TLS 検証付き WebSocket を通る新規接続 2 回でも同じコマンドが通った。SFTP で合成ファイルを中継越しに書いて読み戻せた。未登録のクライアント鍵とホスト鍵の不一致は OpenSSH が拒否した。最初に `/tmp` 配下に置いた公開鍵の許可ファイルは所有権チェックで拒否された。テストユーザーのホーム配下に置くと厳格なチェックを有効にしたまま通った。テスト用コンテナは削除した。

この実測ではテスト用コンテナ内のループバックで中継を待ち受けた。AF の HTTPS 入口、メンバーの認可、失効とライフサイクル、および両デスクトップアプリは、この ADR に定めた受け入れ検証の対象になる。

## 追記（2026-12-12）— 設計レビューを次の検証に反映する

**まず実際のクライアントを測る。** `ec2-single` の使い捨て参照ホストと、対応する開発者端末の OS 一つを使う。SSH ストリームを開く前にサインインし、`ProxyCommand` が対話入力なしで動くようにする。各デスクトップアプリが使うチャネル、ログインシェルの `PATH`、バイナリの導入手順、通常の切断後に残るヘルパーを記録する。次に AF の HTTPS 入口から試作を通し、編集、テスト、切断、再接続を繰り返す。

**AF の試作は合成データに限る。** 検証用テナントだけで有効にする。本人の起動済み Workspace に短命の接続許可を発行し、接続を許可する時点で稼働している世代に束縛する。ストリームは専用の非公開 SSH エンドポイント一つに中継し、ホスト鍵を検証する。本人の接続成功、別メンバーや別テナントの拒否、失効後の新規接続拒否、既存のストリームの切断を確認する。Docker の結果でプレビューの実現性を判断してから、`ecs-ec2` 固有の項目を検証する。

**メンバー試用にはプロセスの分離と停止を求める。** 意図した作業コピーを見せながら、AF 管理の認証情報、制御ソケット、セッション状態を守れる OS の境界を選ぶ。Workspace イメージの特権境界を保つ。通常の回線断では再接続に備えてクライアントのヘルパーを残せる。失効、テナントでの無効化、Workspace 停止では、切り離された子孫プロセスを含めて対象の外部プロセスを自動終了させ、無関係な AF セッションは継続できることを確認する。再認可できないときにアクセスを終了するまでの上限を定義して検証する。Idle stop を保留するのは期限付きの利用枠とし、通信の keepalive で期限を延ばさない。レプリカ間での失効は Control Plane が 2 台以上ある構成で確認する。

## 実測（2026-12-13）— 非公開の参照ホストで Windows の両アプリを確認

Claude Desktop と Codex Desktop は、Windows OpenSSH と Systems Manager のポート転送を経由して、使い捨ての `linux/amd64` 参照コンテナ上の合成 Git プロジェクトを開いた。両アプリは別々の検証環境で実行した。それぞれ `value.txt` を `before` から `after` に変更し、`sh check.sh` の終了コードが 0 だと報告した。ホスト側で独立に確認し、対象ディレクトリ、1 ファイルだけの未ステージ差分、終了コード 0 が一致した。

リモートのログインシェルでは Codex CLI 0.177.1 を利用できた。この Windows 端末では、パスフレーズ付きの鍵を `ssh-agent` に登録し、`BatchMode` でのログインが UID 1000 を返したあと、Codex Desktop の SSH 接続が通った。リモートの Codex はデバイスコードで認証した。デスクトップ側ではリモートプロジェクトを明示的に選ぶ必要があった。

Windows 端末の利用者から、再接続に成功したと報告があった。同じ参照コンテナで最後に確認したところ、両方のプロジェクトで `after` が残っており、どちらのテストも終了コードは 0 だった。AF の HTTPS 中継の受け入れ検証は #6183 で追跡する。

## 検証結果（2026-12-14）— 素の sshd では Unix ソケット転送と TCP 転送を分けられない

root でない `sshd -i`（OpenSSH 10.0p2。Workspace イメージのディストリビューションの版）をループバックで動かし、OpenSSH クライアントから調べた。`AllowTcpForwarding no` では、`AllowStreamLocalForwarding local` を指定していても、クライアントからの Unix ソケット転送（`direct-streamlocal@openssh.com`）が拒否された。`AllowTcpForwarding local` に `PermitOpen none` を加えても拒否された。`PermitOpen` を指定しない `AllowTcpForwarding local` では通り、TCP 転送も通った。OpenSSH 10.6p2（Debian の trixie 向け backports）でも結果は同じだった。ソースでは、`local` を含まない `AllowTcpForwarding` はクライアントからの転送すべてに対する管理側の拒否を 1 つ加え（`session.c`）、`channel_connect_to_path`（`channels.c`）はそれをソケットのパスにも適用する。`PermitOpen` の項目はホストとポートを指定するので、パスに一致するものは作れない。

したがって、この ADR が VS Code のソケットモード向けに挙げた「Unix ソケット転送は許可し、汎用の TCP 転送は無効」という組み合わせは、設定だけでは作れない。クライアントが前者を必要とするなら、接続先がチャネル種別を自分で絞る（Agent に組み込む SSH サーバー）か、プレビューで TCP 転送を受け入れる（これはレビューに戻す）。2026-12-12 の参照ホストの実行は Unix ソケット転送が有効・TCP 転送が無効だったので、そのときのデスクトップアプリの結果は、どちらかが Unix ソケット転送を使ったことを示さない。

次の実行に使う参照ホストは [`scripts/workspace-ssh-reference/`](../../scripts/workspace-ssh-reference/README.md) にある。

## 検証結果（2026-12-15）— 参照ホストでの Windows OpenSSH と VS Code

Windows クライアントから、Systems Manager のポート転送を通して参照ホスト（Workspace イメージ 0.56.0、`linux/amd64`、OpenSSH 10.0p2）に接続した。クライアントの OS は Windows 10.0.26300 x64 で、`OpenSSH_for_Windows_9.5p2` と VS Code 1.150.0（コミット `c1c08d4bc39acf595a956a93846b9cd257d466af`。リモート側のサーバーも同じ）、Remote - SSH 0.128.0 を使った。

| クライアント | サーバー設定 | 結果 | チャネル | 同時接続 |
|---|---|---|---|---|
| `ssh`、`sftp` | 転送をすべて拒否 | UID 1000 で実行、終了コード 7 が返る、対話シェル、SFTP の往復 | `session` のみ（`exec`、`pty-req`、`shell`、`sftp`） | 同時に 1 接続、各 1 セッション |
| VS Code Remote - SSH（ソケットモード） | 転送をすべて拒否 | `read ECONNRESET` で接続に失敗 | `direct-streamlocal@openssh.com` を拒否 | 2 接続、各 1 セッション |
| VS Code Remote - SSH（ソケットモード） | `AllowTcpForwarding local` | プロジェクトを開き、編集し、テストを実行（exit 0）し、再接続できた | `session`（`exec`）、`direct-streamlocal@openssh.com`。`direct-tcpip` は無し | 2 接続、各 1 セッション |

つまり VS Code のソケットモードはクライアントからの Unix ソケット転送を必要とし、この実行では TCP 転送を要求しなかった。素の sshd でこれに応えるには TCP 転送も受け入れることになる。TCP 転送なしで応えるには、接続先がチャネル種別を自分で絞る必要がある。リモート側のサーバーは `~/.vscode-server` に 561 MB を使った。ログに SFTP や `scp` の転送は無いので、ホストが自分の外向き通信で取得している。

## 検証結果（2026-12-15）— Claude Code Desktop のチャネルと残るプロセス

同じ参照ホストと Windows クライアントで、転送をすべて拒否した状態で実施した。Claude Code Desktop（19.9903.1。アプリのリリースノートの最新の項目）は接続し、合成ファイルを編集してテストを実行し（exit 0）、アプリを完全に再起動した後も再接続して編集後のファイルを読めた。

使ったのは `session` チャネル（`exec` と `sftp` サブシステム）だけで、転送は要求せず、`keepalive@openssh.com` を送ってきた。同時接続は 2 で、各 1 セッション。`~/.claude` に 312 MB を入れた（CLI 2.1.345）。

リモート側の `server` プロセスは sshd から切り離され（親 PID が 1）、接続が切れても生き続ける。アプリの再起動後も `server` と前の CLI プロセスは動いたままで、その横で 2 つ目の CLI プロセスが起動した。つまり SSH のストリームを閉じても、Workspace の計算資源への外部アクセスは終わらない。上の設計が求めるとおり、失効と Workspace の停止はこれらのプロセスを見つけて終了させる必要がある。

## 検証結果（2026-12-15）— Claude Code Desktop のセッションを開いたままホストを再起動

セッションがバックグラウンドで `sleep 180 && echo done` を実行している最中に、参照コンテナを再起動した。Workspace の停止と起動の代わりで、プロセスは終了し、ホームディレクトリは残る。実際の Workspace や AF の中継は通していない。

アプリは自分で再接続し、約 2 秒でリモート側の `server` が動き直した。次のメッセージを送るまで CLI のプロセスは起動しなかった。`~/.claude/projects` の会話ファイルは変わらず、セッションは再開できて最初の依頼を覚えていた。バックグラウンドのコマンドは消えた。アプリは Claude Code が再起動してバックグラウンドタスクを追えなくなったと表示し、確認した出力ファイルは空だった。

プレビューにとっての意味は次のとおり。再接続は利用者の操作なしに来るので、停止した Workspace を起動できてはならない。SSH のホスト鍵は再起動をまたいで残す必要がある。実行中の作業は失われるが、会話はホームディレクトリに残る。

## 検証結果（2026-12-15）— 参照ホストでの Codex Desktop のチャネル

同じ参照ホストと Windows クライアントで、転送をすべて拒否し、Codex CLI 0.177.1 を `~/.local` に入れてデバイスコードでサインインして実施した。Codex Desktop（Windows 版 ChatGPT 26.1209.41427、2026-12-13 リリース）は合成ファイルを編集してテストを実行した（exit 0）。

開いたのは `session` チャネルだけで、使ったのは `exec`。SFTP は無かった。他のクライアントと違い、ホスト側で待ち受けて接続を端末側へ戻すリモート転送も要求した。`/tmp/codex-daemon-1000/` 下のソケットへの `streamlocal-forward@openssh.com` と、ループバックのポートへの `tcpip-forward` である。この設定はどちらも拒否する（OpenSSH クライアントで別途確認した）が、編集とテストは成功した。Codex がこれらを何に使うかは特定していないので、無い場合にどの機能が失われるかは未確認。

Codex がホストで起動した `codex` プロセスは、Claude Code Desktop と同じく sshd から切り離されていた（親 PID が 1）。アプリを完全に再起動した後も再接続して編集後のファイルを読め、そのプロセスは動いたままだった。2 回の起動を通して、同時接続は 1 で各 1 セッション。

## 追記（2026-12-17）— 専用ヘルパーを使い、2 段階で出す

手元の端末では、プレビューの提案どおり、このプロジェクトで作る専用ヘルパーを `ProxyCommand` として動かす。Control Plane に SSH 用の公開ポートを持たせる案はヘルパーが要らないが、見送った。HTTPS とは別の入口が必要になり、そのポートは社内ネットワークで塞がれていることが多い。

クライアントは、実測で必要だったものの違いで 2 段階に分けて出す。

| 段階 | クライアント | SSH の設定 | ヘルパーの配り方 |
|---|---|---|---|
| 1 | OpenSSH の `ssh`・`sftp`、Claude Code Desktop、Codex Desktop | 転送はすべて拒否 | 手渡し |
| 2 | VS Code Remote - SSH | クライアント側からの転送、またはチャネル種別で絞る接続先 | ヘルパーを同梱して OpenSSH の接続先を書き込む VS Code 拡張も候補 |

これは「クライアントの対応範囲」の最初の受け入れ対象を置き換える。VS Code は第 2 段階に移し、Unix ソケットモードのために TCP 転送を受け入れるかはそこで決める。そのため第 1 段階では `ssh -L` が使えない。

まだ確認していないこと: 上のデスクトップアプリの実測は、ポート転送で参照ホストにつないだもので、`ProxyCommand` は経由していない。ヘルパー経由で Claude Code Desktop と Codex Desktop が動くことは、第 1 段階で最初に確かめる。

## 検証結果（2026-12-17）— ヘルパー経由のデスクトップアプリ

`af-ssh-helper`（`windows/amd64`、TCP モード）を、`HostName` が名前解決できない Windows OpenSSH の接続先の `ProxyCommand` にした。`ProxyCommand` を無視するクライアントは接続できない。ヘルパーは、SSM でポート転送した参照ホスト（Workspace イメージ 0.56.0、転送はすべて拒否）につないだ。WebSocket モードと AF の中継は使っていない。

`ssh`、Claude Code Desktop、Codex Desktop はいずれも接続できた。両アプリは合成ファイルを編集してテストを実行し（終了コード 0）、完全に再起動したあと編集後のファイルを読んだ。Codex Desktop は ChatGPT for Windows 26.1212.41730（2026-12-16 リリース）だった。Claude Code Desktop のバージョンは今回取り直していない。

Claude Code Desktop は `session` チャネル（`exec` と `sftp` サブシステム）を使い、同時接続は最大 3 本で、`server` と CLI のプロセスを残した。Codex Desktop は `session` チャネルの `exec` だけを使い、11 本の接続（サインインの `ssh` を含む）を通して同時接続は 1 本だった。今回もリモート側のソケット転送と TCP 転送を要求して拒否され、作業は成功した。

Claude Code Desktop の回では、接続の大半が鍵交換のあと認証せずに切れた。原因を調べられるログは、読む前に削除してしまった。ホスト鍵が変わった以前のホストへの保存済み接続が原因と考えられるが、確認していない。Codex の回には、そのような接続はなかった。

`ssh` に直接渡したコマンドはログインシェルではないシェルで動くため、`~/.local/bin` のツールは `PATH` になかった（`codex login` は `bash -lc` が必要だった）。実際の Workspace で SSH セッションにどの環境を渡すかは未決定。
