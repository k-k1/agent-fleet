# agent-fleet-dist

[English](README.md) | 日本語 · [agent-fleet.org](https://agent-fleet.org/ja/)

**エージェントは置き換えない。運用する。**

Claude Code、Codex、Copilot、Cursor など複数のコーディングエージェントを、
そのままの姿でサーバー上で並行稼働させ、ひとつの画面から運用します。
PC を閉じても、エージェントの仕事は止まりません。
ターミナルに張り付く必要はなく、必要なときにいつでもセッションへアタッチできます。
Discord、Slack、スマホのブラウザから進捗を確認し、どこからでも次の指示を送れます。
セッションのタイトルと次の指示の提案があるので、「何を任せていたか」と
「次に何を頼むか」を見失いません。

[Agent Fleet](https://github.com/k-k1/agent-fleet) の**配布物置き場**です。
ソースコードはここにはありません。成果物は Releases に添付されています。

![Agent Fleet のコンソール。左にセッション付きのリポジトリツリー、中央に稼働中エージェントのチャットミラー、右に同リポジトリのコミットグラフ](docs/img/console-ja.webp)

## Agent Fleet とは

Agent Fleet は新しいエージェントフレームワークではありません。いま使っている CLI を
ログイン・モデル・振る舞いごとそのまま動かし、その周りの運用を引き受けます。
AI コーディングエージェント（Claude Code / Codex CLI /
GitHub Copilot CLI / Antigravity CLI / Cursor CLI / Kiro / OpenCode / Muse Code、そして
フリート自身の llama.cpp ハーネス）を「フリート」として
まとめて運用するための、セルフホスト型の Web コンソールです。利用者ごとに隔離された
ワークスペースが割り当てられ、ブラウザからエージェントセッションを起動・操作・監視
できます。各ワークスペースは、CPU / メモリを cgroup クォータで絞った Docker コンテナ
（native 版では bubblewrap サンドボックス上の rootfs）で、永続ホームと git worktree を
備えます。これらのワークスペース群を束ねて統括するのが、Go 製の control plane です。

主な機能:

- **9 種のエージェントをひとつのコンソールで**：Claude Code / Codex /
  GitHub Copilot / Antigravity / Cursor / Kiro / OpenCode / Muse Code のセッションと、
  フリート自身のチャットエンジン上の llama.cpp セッションを並べて実行。
  セッション毎のモデル選択に対応し、CLI の版は動作検証済みの組み合わせにピン止め
  （self-update は opt-in）。CLI の新しい版が出ると、毎日の監視が実物の CLI で契約テストを
  走らせます（[仕組み](https://github.com/k-k1/agent-fleet/blob/main/docs/build/10-development.ja.md#上流-cli-の破壊検知版ドリフト監視--contract-テスト)）。
- **異なるエージェント同士が協働する**：セッションは別種のセッションを子として
  起こせます（claude がレビューを codex に、codex が下請けを opencode に）。子は
  それぞれ自分の worktree で動き、親は指示し、出力を読み、完了時に報告を 1 通
  受け取ります。セッション同士が短いメッセージを直接送り合うこともでき、停止中の
  相手は再開して受け取ります。どちらもワークスペースごとの opt-in（設定 › エージェント
  › セッション）です。フリート俯瞰図は、誰が誰を起こし、何が行き来し、いつ動いて
  いたかという家系全体を 1 枚に描きます。
- **実 git リポジトリ上の並行セッション**：HTTPS（GitHub / Bitbucket の
  トークンまたは OAuth デバイスフロー）で clone します。**Git LFS・submodule
  （ネスト含む）・git worktree に対応**。1 リポジトリに複数セッションを
  worktree 分離で並走させ、各会話はライブミラーで追えます。ターミナルへのアクセス、
  実行中の入力のキュー投入、エージェントセッションと並べて使う素の
  **shell セッション**にも対応します。**Subversion にも対応**していて、URL＋基本認証で
  チェックアウトできます（サブパス / 複数 path のチェックアウト、自己署名証明書の
  サーバ単位信頼（opt-in）、作業コピーロックの自動復旧）。
- **スペース・稼働中・ターミナルのビュー**：「スペースで始める」で、どのリポジトリにも属さない
  仕事を `~/spaces` 配下の専用フォルダで動かせます。開始画面は先に何をするか、次にどこで
  するかを尋ね、エージェント・経路・モデルは最初のプロンプトの下の 1 本の帯で選びます。
  「稼働中」ビューは、いま動いているものとあなたを待っているものを並べ、自動実行と
  スケジュール実行は畳まれた専用の区画に入ります。「ターミナル」ビューは shell を場所ごと、
  SSM セッションをホストごとに並べます。
- **プロジェクト中心のコンソール**：ファイルブラウザ、コミットグラフと diff、
  セッション状態バッジ（実行中 / 入力待ち）、画像添付できてカテゴリごとに
  セッションとして自動実行できるメモキュー、通知センター（運用者がオンにすればスマートフォンや
  PC への Web Push も。自動実行やスケジュールのセッションからの通知は送り元ごとにオフにできます）、日英 UI、キーボード主体の操作（コマンドパレット /
  リーダーキー）、返信の読み上げ（VOICEVOX / ずんだもん、AWS Polly・任意）。
- **作業項目**：Jira の課題、GitHub の Issue とプルリクエスト、Bitbucket の
  プルリクエストをセッションの横に並べ、そこからセッションを始められます。
  ブランチ・その PR・Jira キー・PR が閉じる Issue を通じてどのセッションが
  紐づいているかが分かり、レビューで修正を求められた PR や競合のある PR にはセッションの行に印が出て、
  PR がマージ可能・マージ・クローズになると通知します。セッションでは同じ接続で `gh`・`bkt`・`jira`・
  `confluence` の CLI がサインイン済みです。
- **起動中アプリのライブプレビュー**：ワークスペース内で起動した Web アプリ
  （Vite HMR・WebSocket・Spring Boot 等）を埋め込みブラウザペインで表示します。
  ポートは軽量プレビューでも開けます。
- **設計段階からマルチユーザー**：自社の IdP（Google・Microsoft Entra ID・Okta などの OIDC）での
  ログイン、テナントとロール
  （member / admin / operator）、ユーザー毎のネットワーク分離、秘密情報の
  at-rest 封筒暗号、ワークスペース毎のメモリクォータ、メンバーが使えるモデルの経路を決める
  モデルの利用のポリシー（サブスクリプション不可、Bedrock のみ、など）。ワークスペースは分離したまま、
  **セッション単位・プロジェクト単位で会話を他のメンバーへ共有**できます（閲覧のみ／
  提案可。提案は所有者が承認するまでエージェントへ届きません）。
- **使用量の可視化**：各エージェントアカウントの使用量・レート制限
  （と解除時刻）を一目で確認できます。セッション毎のコンテキスト使用量も可視化し、
  上限が近づくと警告します。コンテキストがいっぱいになる前に、要約して引き継ぐことも
  できます。さらに**トークンの使い道を機能別・エージェント別・モデル別に集計**します
  （設定 › 使用量）。対話セッション本体と、フリートが自分で行う補助の呼び出し
  （タイトル提案・要約引き継ぎ・返信候補など）を同じ物差しで比べられます。トークンを
  報告しない CLI の呼び出しは 0 ではなく「未計測」として別に数えるので、実際には
  費用がかかった呼び出しが無料に見えることはありません。
- **アシスタントチャットとフリートのオーケストレーション**：内蔵アシスタントが
  フリートを操縦します。複数のエージェントセッションを起動・指示し、異なる
  エージェントをまたいで作業をオーケストレーションしながら要約付きで引き継ぎ、
  さらに PagerDuty / Grafana / CloudWatch 連携と AWS SSM ログインセッションを
  通じた **SRE アシスタント**としても活用できます。
- **定時実行**：アシスタントに、定期的なエージェント実行を自然言語で仕込めます
  （「毎平日 9 時に昨日の変更をレビュー」など）。control plane が実時刻ベースの
  スケジューラ（cron / 間隔 / 単発、タイムゾーン・DST 対応）で発火し、**停止中の
  ワークスペースを起こして**プロンプトを実行し、結果を報告します。誰も見ていない
  時間帯の作業も自動で進みます。長寿命セッションを再利用して実行をまたいで文脈を
  積み上げることも、毎回まっさらな状態から始めることもできます。保存した作業項目
  クエリに新しい結果があるときだけ動かすこともできます。アシスタントやセッションが
  登録したスケジュールは、メンバーが承認するまで動きません。スケジュール一覧と
  実行ごとの履歴（各実行が動かしたセッション付き）は、左レールから確認できます。
- **チャットブリッジ（Discord / Slack）**：Console から Bot を接続（トークン
  貼付のガイド付きウィザード）すると、セッション毎のスレッドに進捗が届きます:
  応答あり・質問・プラン承認・許可リクエスト・異常終了・完了報告。スレッドへの
  返信でそのセッションを操縦でき（`!start` で新しいセッションを始め、`!attach` で
  スレッドを別のセッションへ移せます）、質問やプラン承認にはボタンで応答、@メンションで
  フリートオペレーター（fleet operator）にフリート全体の操作を頼むこともできます。
  チャット発の破壊的な操作は、承認 / 却下ゲートでいったん止まります。opt-in の
  全文モードにすると、エージェントの応答本文そのものが投稿されます（秘密情報は
  自動で伏字化）。
- **MCP は 3 方向**：①**組み込み連携**（PagerDuty / Grafana / CloudWatch /
  Agent Toolkit for AWS）を資格情報の入力だけで接続。②**自前の MCP サーバーを登録**
  （stdio / リモート HTTP）してアシスタントやセッションへ配布。値は封筒暗号で保存し、
  サーバー起動時にだけ渡します。OAuth が必要なサーバーには設定からサインインでき、
  テナント管理者が全員へ配ることも、egress を絞ったデプロイで接続先ホストの承認を
  経由させることもできます。③**外部から**、claude.ai・ChatGPT・Claude Code などの
  MCP クライアントがサインイン（OAuth）か、スコープと期限を持つトークンで自分の
  ワークスペースを操作。`/mcp/memory` なら Agent Fleet のメモリにだけ届きます。
- **エージェントの振る舞いを組織として揃える**：フリート全体の方針（運用者が配布）と
  利用者ごとの指示を、エージェント種別をまたいで各 CLI の作法に合わせて配ります。
  **Agent Fleet のメモリ**（オプトイン）は、どのエージェント種別も読み書きする
  プロジェクトごとの共有メモリで、種別の切り替えや引き継ぎをまたいで残ります。
  エージェントが自分で貯める記憶（Claude の auto-memory / Codex の memories）は
  スナップショットで版管理し、必要なら任意の時点へ巻き戻せます。メモリビューでは、表示中の
  プロジェクトのメモリを一覧・編集・ピン留めできます。
- **運用のしやすさ**：バックアップ / リストアスクリプト、forward-only の
  DB マイグレーションによる更新、air-gap 導入経路があります。接続断や一時的なレート制限で
  切れたターンは自動で再開し、利用上限に当たったセッションは解除時刻に自動で続きへ
  戻ります（無人の作業が朝まで止まったままになるのを防ぎます）。

各利用者はエージェント CLI に**自分のアカウント / シート**（例: Claude の
サブスクリプション）でコンソールからログインします。デプロイ自体は AI
プロバイダの認証情報を同梱・共有しません。

## 画面

| | |
|---|---|
| ![起動ダイアログ。エージェント CLI・モデル・推論 effort・開始モード・worktree で始めるかを選ぶ](docs/img/launch-ja.webp) | ![チャットミラー。エージェントからの質問が、選択肢付きの回答カードとして表示されている](docs/img/mirror-ja.webp) |
| **起動ダイアログ**：エージェント、モデル、推論 effort、開始モード、新しい worktree で始めるか作業コピーのままかを選ぶだけで起動できます。 | **ブラウザから追って操縦**：質問・プラン・許可要求はカードで届き、その場で答えられます。 |
| ![3 ペイン表示。チャットミラー、shell セッションに繋がった稼働中ターミナル、作業ツリーの変更一覧とコミット欄](docs/img/split-ja.webp) | ![ペイン分割。左にブランチレーン付きのコミットグラフ、右に選択したコミットの差分](docs/img/scm-ja.webp) |
| **ペイン分割**：ミラー・ターミナル・変更一覧を並べて表示します。各ペインは別タブへ切り離せます。 | **git はコンソールの中で**：左にコミットグラフ、右にそのコミットの差分を表示します。stage とコミットも、作業コピー・worktree ごとに行えます。 |
| ![使用量タブ。30 日分の機能別トークンを積み上げ棒で表示し、消費トークン・呼び出し・キャッシュ読取・API 換算相当額・未計測の呼び出しの KPI タイル、機能別・エージェント別・モデル別の内訳が並ぶ](docs/img/usage-ja.webp) | ![shell セッションに繋がったターミナルペイン。ビルドと git status を流したところ](docs/img/terminal-ja.webp) |
| **トークンの使い道が見える**：機能別・エージェント別・モデル別に、24時間 / 7日 / 30日の範囲で見られます。トークンを報告しない呼び出しは 0 ではなく「未計測」として別に数えます。 | **ターミナルもそのまま**：エージェントでも素の shell でも、稼働中の PTY にアタッチできます。 |
| ![セッション一覧。稼働中のセッションをリポジトリごとに 1 枚ずつカードで並べ、状態チップ・モデル・コンテキスト使用率が載る](docs/img/overview-ja.webp) | ![フリート俯瞰図。1 セッション 1 レーンを時間軸に描き、子は親の下、セッション間のやり取りは矢印、各レーンに状態チップ](docs/img/fleetgraph-ja.webp) |
| **稼働中のセッションを一望**：1 セッション 1 枚のカードをリポジトリと家系ごとに並べ、あなたの返事を待っているものは色で目立ちます。 | **フリートを時間で見る**：1 セッション 1 レーンで描き、子は親の下に置き、セッション間のやり取りは矢印で示します。一日の中を動かして拡大縮小できます。 |
| ![開始画面。スペースで始める（開いている）・リポジトリで始める・その他の 3 つの区画、プロンプト欄、エージェント・経路・モデルを選ぶ帯、始める内容を名前にしたボタン](docs/img/start-ja.webp) | ![稼働中ビュー。いま動いているものとあなたを待っているセッションを、リポジトリとスペースごとのカードで並べ、自動実行の区画は畳まれている](docs/img/active-ja.webp) |
| **スペースかリポジトリで始める**：最初のプロンプトを書き、次に場所を選びます。エージェント・経路・モデルは 1 本の帯で選びます。 | **動いているもの、待っているもの**：リポジトリとスペースごとのカード。自動実行とスケジュール実行は、畳まれた専用の区画に入ります。 |

<sub>スクリーンショットはデモ用データです。英語表示の同じ画面は [README.md](README.md) にあります。</sub>

## エージェント種別ごとの機能対応

すべての機能がすべてのエージェント CLI で使えるわけではありません（一部は各
CLI 自体が外に出している機能の範囲に左右されます）。早見表は以下のとおりです（✓ = 対応、
— = 非対応 / 該当なし）:

| 機能 | Claude | Codex | Cursor | Copilot | Kiro | Antigravity | OpenCode | llama.cpp | Muse Code | Shell |
|---|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|
| マネージド（paneless）実行 | — | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | ✓ | — |
| ターミナル（CLI）実行 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | —⁴ | —⁴ | ✓ |
| 実行中のチャットミラー | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| 停止中の履歴表示（読み取り専用） | ✓ | ✓ | —³ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| 起動時のモデル選択 | ✓ | ✓ | ✓ | ✓¹ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| reasoning effort 指定 | ✓ | ✓ | —² | ✓ | — | —² | ✓ | — | ✓ | — |
| Plan モード | ✓ | ✓ | ✓ | ✓ | — | — | ✓ | ✓ | — | — |
| コンテキスト使用量ゲージ | ✓ | ✓ | — | — | ✓ | — | ✓ | ✓ | ✓ | — |
| 画像貼り付け | ✓ | ✓ | — | — | — | ✓ | ✓ | — | ✓ | — |
| 会話の引き継ぎ（handoff） | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | — |
| git worktree で起動 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| 定時実行（無人実行） | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | — |
| チャットブリッジ（Discord / Slack） | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | — |
| アシスタントチャットとして利用可 | ✓ | ✓ | ✓ | — | — | ✓ | ✓ | — | ✓ | — |
| WSバーの使用量 / 残量チップ | ✓ | ✓ | — | ✓ | — | ✓ | — | — | ✓ | — |

¹ Copilot のモデル選択はプラン依存です（Free は Auto のみ）。

² Cursor と Antigravity は reasoning effort をモデル名に内包するため、別途の指定は
ありません。Kiro は effort フラグを受け付けますが、モデル別の effort ピッカーは出しません。

³ Cursor はマネージド（既定）実行ではローカルに転写を残さないため、**停止中**の
Cursor セッションには表示できる履歴がありません（実行中のミラーは動作し、ターミナル
（CLI）で実行した場合は読み取り可能な履歴が残ります）。一方 Kiro はマネージド実行でも
読み取り可能な転写を残すため、停止中の Kiro セッションでも履歴が表示できます。

⁴ llama.cpp と Muse Code はマネージド実行のみです。llama.cpp は配備のチャットエンジン
（または LAN の llama-server）の上で動くフリート自身のハーネスで、ペインに置く CLI が
ありません。Muse Code は求めたときにホームへ導入され、自身のセッションプロトコルで
駆動されます。Muse の OS サンドボックスはワークスペースでは動かないため、Muse の
セッションはツールを動かす前に尋ねません。

WSバーの使用量チップはアカウント単位の残量枠がある場合に表示されます。
opencode（各自のプロバイダ API キー）・Cursor・Kiro にはその枠がありません。**SSM**
セッション（AWS SSM 経由のリモートログイン）は Shell と同様にターミナルのみで、
会話はなく、ワークスペースの worktree にも紐づきません。

**アシスタントチャットの既定モデル**：各アシスタントで個別に指定でき、claude の既定は
デプロイ全体で `AF_CHAT_MODEL` でも変更できます。指定しなければ、会話用途に合う高速・
低コストのティアを接続中のカタログから選ぶ「推奨」が使われます（設定画面に、そのとき
何に解決されているかが表示されます。執筆時点では Claude → Sonnet 5 · Codex →
`gpt-6-luna` · Antigravity → Gemini 3.5 Flash · Cursor → Cursor 自身の既定（Auto））。
なお Cursor のアシスタントは**読み取り専用**（`--mode ask`）です。
Kiro はアシスタントチャットとしては**利用できません**（headless チャットを持たないため）。

## はじめに — どの版を選ぶ？

| 状況 | 版 | 必要なもの |
|---|---|---|
| WSL2 や単一ユーザー Linux で個人利用・Docker なし | **Native**（下記） | unprivileged user namespaces が使える x86_64 または arm64 の Linux/WSL2（素の WSL2 は可）、`curl` か `wget`、ディスク ~1.5 GB。arm64 は CI でビルド・起動を確認しています。実機での報告を歓迎します |
| Apple Silicon の Mac で単独利用（colima・OrbStack・Docker Desktop、および Lima と OrbStack の VM での native で確認済み） | macOS 用 overlay を重ねた **Docker Compose**、または Linux VM（Lima、OrbStack のマシン）の中の **Native** | Docker Desktop・OrbStack・colima のどれか。`127.0.0.1:8099` で単独利用。手順は [macOS（Apple Silicon）で動かす](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/compose/macos.ja.md)。macOS で `install.sh` を実行するとインストールせずにこの 2 つを案内します。ほかの Mac での報告を歓迎します（[#2961](https://github.com/k-k1/agent-fleet/issues/2961)） |
| 自社の Linux サーバでチーム利用 | **Docker Compose**（下記） | Docker Engine + `docker compose`、ホストに向けた公開ドメイン（自動 TLS。内部 CA フォールバックあり）、ログイン用の IdP クライアント（Google OAuth 2.0 クライアントまたは OIDC アプリ） |
| 自分の AWS アカウントでチーム利用 | **AWS ECS**（下記） | CloudFormation のスタックと IAM ロールを作れる AWS アカウント、Console の名前を置く Route 53 の公開ホストゾーン、ログイン用の IdP クライアント |

全版共通: 各ワークスペースの初回起動時にエージェント CLI のピン版導入で一度だけ
外向きネットワークが必要です（air-gap の代替手順は各同梱 README に記載）。また
各利用者は自分のエージェントアカウント / シートが必要です。

## native 版の導入（Docker 不要・WSL2 / 単一ユーザー Linux）

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install.sh | bash
af start
# ブラウザで http://localhost:8099 を開く
```

- インストーラは最新リリースの tar を取得し、`SHA256SUMS` で検証してから
  `~/.local/opt/agent-fleet/<版>/` へ展開し、`~/.local/bin/af` に symlink します。
- 更新も同じコマンドです（データは `~/.local/share/agent-fleet` にあり、触りません）。`af update` でその場更新も可能です。
- **自動更新:** インストーラは日次の systemd user timer を有効化し、`af update` で最新版を *stage*（sha256 検証）します。走行中のサービスは再起動しません。適用は都合の良いときに `systemctl --user restart agent-fleet` か Console の「再起動して適用」で行い、実行中セッションを不意に切りません。無効化は `AF_NO_AUTOUPDATE=1 bash install.sh`。
- 版を指定する場合: `AF_VERSION=0.5.1 bash install.sh`（unit の `Environment=` に置けば自動更新もその版で停止）
- 詳細（ホスト要件・air-gap 導入・常駐化・VOICEVOX / ずんだもんによる読み上げ
  （任意）・制約）は tar 同梱の `README.md` を参照してください。

### private リポジトリのクローン（git プロバイダ OAuth）

各利用者は自分の GitHub / Bitbucket を Console（**⚙設定 → 「Gitホスティング」**）から接続します。
アクセストークン（PAT）を貼り付ける方式は何の設定もなしで動きます。加えて
ワンクリックの **「OAuth で接続」** ボタンを有効にするには、OAuth アプリを **Console で**
登録します（**テナント設定 → 連携 → git プロバイダ OAuth**）:

| プロバイダ | 入力するもの | 補足 |
|---|---|---|
| **GitHub**（device flow） | `client_id` のみ | OAuth App を作り **「Enable Device Flow」を ON**。client_id は**秘密ではありません**。コールバック URL 不要なので `localhost` でもそのまま動きます。 |
| **Bitbucket**（auth code） | Key と Secret | consumer の Callback URL を `<PUBLIC_BASE_URL>/api/oauth/bitbucket/callback` と完全一致で登録します（画面に貼り付け用の文字列が出ます）。 |

**環境変数はありません。** `GITHUB_OAUTH_CLIENT_ID` や `BITBUCKET_OAUTH_KEY`/`_SECRET`
は読まれません。テナント単位の設定なので、保存した時点で有効になり再起動も要りません。
native 版は単一の `AUTH=dev` ユーザーが super_admin なので、`af start` 直後からこの画面を
開けます。

登録は OAuth
ボタンを使えるようにするためのもので、**未登録でもトークン貼付は使えます**（OAuth は利便性のための機能です）。

フォアグラウンドの `af start` の代わりにサービス常駐させる場合（WSL2 は systemd が
既定で有効）は、`~/.config/systemd/user/agent-fleet.service` を作成します:

```ini
[Unit]
Description=Agent Fleet (native)

[Service]
ExecStart=%h/.local/bin/af start
Restart=on-failure

[Install]
WantedBy=default.target
```

```bash
systemctl --user daemon-reload && systemctl --user enable --now agent-fleet
systemctl --user status agent-fleet          # 期待: Active: active (running)
loginctl enable-linger "$USER"               # WSL セッションを閉じても常駐させる
```

`%h` はホームディレクトリに展開されます。`ExecStart` のパスは上のワンライナー導入
（`~/.local/bin/af` への symlink）に一致します。フォアグラウンドの `af start` が
残っていると port 8099 の bind に失敗するので先に止めてください。

## Docker Compose 版の導入（チーム・オンプレ）

compose バンドル（`agent-fleet-<版>.tar.gz`）は
[Releases](https://github.com/k-k1/agent-fleet-dist/releases) に添付しています。
コンテナイメージは **GHCR**（`ghcr.io/k-k1/agent-fleet/{control-plane,workspace}`）
から取得します（バンドル同梱の `.env.example` が既にそこを指しています）。
ヘルパーがバンドルを取得・検証して展開し、イメージを pull したあと、`.env` まで書きます:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
```

たずねるのは、Console の DNS 名、IdP のクライアント（Google、または Entra ID・Okta などの
OIDC）、最初の管理者、サインインを許す相手、データのディレクトリです。`AF_MASTER_KEY` と
`AF_COOKIE_SECRET` は生成し（マスターキーは 1 度だけ表示するので保管庫に入れてください）、
`DOCKER_GID` を埋め、`DATA_DIR` を 1000:1000 の持ち物として作り、`docker compose up -d` の
実行と `/healthz` の待機まで提案します。すでにある `.env` は上書きしません。ヘルパーが代わりに
できないのは DNS レコードと IdP クライアントの用意です（ガイドの「Docker Compose での配備を準備する」を参照）。

ターミナルがないときは、答えを `AF_INSTALL_*` 変数（または `AF_INSTALL_ANSWERS` で指すファイル）で渡します。
一覧は `install-compose.sh` の冒頭と、ガイドの「Docker Compose で構築する」にあります。版を固定するなら
`AF_VERSION=<版>` を前置します。`AF_SKIP_PULL=1` で pull を省け（`docker compose up` がどのみち pull します）、
`AF_SKIP_CONFIG=1` は取得だけを行い、`cp .env.example .env` と編集を手作業に残します。
手動で行う場合は、バンドルをダウンロードしてから `sha256sum -c --ignore-missing SHA256SUMS` で検証し、`tar xzf` で展開します。

レジストリに到達できないホストは、ソースからイメージをビルドして `docker load` して
ください（バンドル同梱の `load-images.sh` と、ソースリポジトリの
`deploy/compose/release.sh --save`）。

同梱の `README.md` が完全な runbook です: 前提条件・鍵生成・TLS / ドメイン設定・
バックアップ / リストア・アップグレード・トラブルシュート。（git プロバイダ OAuth は
`.env` ではなく、Console でテナント毎に登録します。）

## AWS ECS への導入（チーム・自分の AWS アカウント）

構築するアカウントとリージョンで AWS CloudShell を開き、次を実行します:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

バンドルを取得・検証し、Console の DNS 名と Route 53 のゾーン、IdP のクライアント、最初の管理者、
サインインを許す相手、`Persistence`、ワークスペースを EC2 スロットプールで動かすかをたずねます。
シークレットを SSM に入れ（マスターキーは 1 度だけ端末に表示するので保管庫に入れてください。質問なしで
実行したときは、読み出すコマンドを代わりに表示します）、途中でイメージを GHCR から ECR にコピーしながら CloudFormation のスタックを構築します（30 分ほど）。
中断した構築は同じコマンドで続きから進み、新しい `AF_VERSION=<版>` を付ければ更新します。
IdP には `https://<fqdn>/oauth2/callback` を登録します。残りと、質問なしで実行するための
`AF_INSTALL_*` の答えは、ガイドの「ECS に構築する」にあります。

同じコマンドで、Docker Compose 版を EC2 1 台に構築することもできます。最初の質問に `ec2-single` と
答えます（答えを変数で渡す実行では、その中に `AF_INSTALL_TARGET=ec2-single` を入れます）。インスタンスは初回の起動で、SSM から
シークレットを読んでリリースを入れます。新しい `AF_VERSION` での再実行は、Systems Manager の Run Command で
更新します（SSH は要りません）。残りはガイドの「EC2 1 台に構築する」にあります。

## アンインストール / データの消去（native 版）

```bash
# 1. systemd ユーザーユニットを設定していた場合は先に停止・削除
systemctl --user disable --now agent-fleet 2>/dev/null
rm -f ~/.config/systemd/user/agent-fleet.service
# （ユニット未設定なら `af start` を Ctrl-C で止めるだけ）

# 2. データ全消去 — DB・各ワークスペースの home（Claude ログイン含む）・展開済み rootfs
af reset --all

# 3. プログラム本体の削除
rm -f ~/.local/bin/af
rm -rf ~/.local/opt/agent-fleet
```

- 手順 2 と 3 は独立です。**データを残して**アンインストールしたい場合
  （再インストール前など）は手順 2 を飛ばしてください。データはプログラムとは
  別置きの `~/.local/share/agent-fleet`（`WS_DATA` で変更した場合はその場所）に
  あります。
- `af` を先に消してしまった場合は手動で削除します。ワークスペース home 内の
  Go モジュールキャッシュは書き込み禁止になっているため、先に書き込み権を
  戻してください:

  ```bash
  chmod -R u+w ~/.local/share/agent-fleet && rm -rf ~/.local/share/agent-fleet
  ```

## Releases の構成

| tag | 添付 | 用途 |
|---|---|---|
| `v<版>` | `agent-fleet-<版>.tar.gz`（compose バンドル）/ `agent-fleet-native-<版>-linux-{amd64,arm64}.tar.gz`（native）/ `agent-fleet-rootfs-<r>-linux-{amd64,arm64}.tar.zst`（workspace rootfs）/ `SHA256SUMS` | リリース本体。コンテナイメージはここではなく GHCR |
| `rootfs-<r>` | `agent-fleet-rootfs-<r>-linux-amd64.tar.zst` | 過去のリリースのみ: rootfs を別 tag で公開しており、それらの版は今もそこを参照します |

rootfs は native 版が初回起動時に取得するもので、**単体では使いません**（native tar 内の
`rootfs.json` が URL・版・sha256 を指定）。`<r>` は内容ハッシュで、展開済みの rootfs は
`<r>` ごとに保持されるため、rootfs が変わらない更新では追加のダウンロードはありません。取得物は必ず `SHA256SUMS` / `rootfs.json` の sha256 で
検証してください（install.sh と `af start` は自動で行います）。

各版の変更内容は個々のリリースのノートにあります。索引は
[CHANGELOG.ja.md](CHANGELOG.ja.md) です。

## ライセンス / 同梱物について

- Agent Fleet は **Apache License, Version 2.0** で提供されます。
  [LICENSE](LICENSE) と、帰属表示をまとめた [NOTICE](NOTICE) を参照してください。
- **本リポジトリが 1 次配布元です。** 公式のリリースはここでのみ公開されます:
  <https://github.com/k-k1/agent-fleet-dist>。Agent Fleet を再配布する場合、
  Apache-2.0 §4(d) により `NOTICE` の記載（上記 URL を含みます）を引き継ぐ必要が
  あります。受け取った人が原典を辿れるようにするためです。
- 本配布物のイメージと rootfs は **lean 構成**（エージェント CLI を焼き込まない
  ビルド）です。エージェント CLI（Claude Code / Codex / GitHub Copilot /
  Antigravity / Cursor / Kiro / OpenCode / Muse Code）の本体は同梱せず、利用者ごとに
  それぞれの公式配布元から検証済みのピン版を取得し、各自のアカウントでサインインします。
  取得するのは多くがワークスペースの初回起動時で、Kiro（約 855MB）は初めて Kiro
  セッションを起動したとき、Muse Code は利用者が接続カードからインストールしたときです。
  本配布物は、プロプライエタリな CLI を再配布しません。
- 同梱している OSS の帰属表示は、各 tar 内の `NOTICE` を参照してください。

## 免責事項 — エージェントの自律実行について

Agent Fleet は、利用者に代わって動作する AI コーディングエージェントを実行します。
エージェントはコマンドを実行し、ファイルを編集し、リモートリポジトリへ commit / push
します。これには、**無人での実行**（停止中のワークスペースを起こす定時実行）、
**権限確認を省くモード**での実行、**送った文字列をそのまま実行する shell / SSM
セッション**が含まれます。これらの操作は破壊的・不可逆になりうるもので（データの削除、
force push、インフラの変更など）、AI プロバイダやクラウドのアカウントに課金が発生する
こともあります。

接続するワークスペース・認証情報・リポジトリ・インフラ、およびエージェントの動作の
確認は、すべて利用者の責任で行ってください。最小権限の認証情報を使い、バックアップを
保持し、破壊的な操作には承認ゲート（shell コマンドの確認、チャットブリッジの承認 /
却下）を活用することを推奨します。

本ソフトウェアは **Apache License 2.0** の下で配布され、同ライセンスに定めるとおり
**「現状有姿（AS IS）」で、いかなる保証もなく**提供されます。作者および貢献者は、
本ソフトウェアの使用から生じるいかなる損害・データ損失・停止・費用についても
**一切の責任を負いません**（`LICENSE` の第 7〜8 条を参照）。接続するサードパーティの
エージェント CLI・サービスについても同様で、それらの利用は各提供元の規約に従います。
