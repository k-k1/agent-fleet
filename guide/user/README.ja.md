---
audience: "Console からエージェントを実行するユーザー"
source_of_truth: "Console の画面（記述と画面が異なる場合は画面が正）"
---

# やりたいことから探す

[English](README.md) | 日本語

機能や操作ごとに 1 ページでまとめています。

## はじめに

| ページ | 主な内容 |
|---|---|
| [Agent Fleet でできること](start/overview.ja.md) | 主な機能と最初に読むページの案内 |
| [最初のセッションを始める](start/quickstart.ja.md) | サインインから最初の応答を受け取るまでの手順 |
| [用語と全体像](start/concepts.ja.md) | テナント、ワークスペース、セッション、エージェントの階層関係 |
| [Console の画面構成を確認する](start/console-tour.ja.md) | 上部バー、ワークスペース操作バー、アクティビティバー、左ペイン、メイン領域の配置 |
| [キーボードとコマンドパレットで操作する](start/shortcuts.ja.md) | ショートカットとコマンドパレットを使ったキーボード操作 |
| [画面を分けて並べる](start/panes.ja.md) | ペイン分割によるセッションやファイルの並列表示と配置の選択 |
| [スマートフォンで使う](start/phone.ja.md) | モバイルブラウザでの進捗確認と応答手順 |
| [一日の終わりにワークスペースを止める](start/end-of-day.ja.md) | 作業を保持したワークスペース停止と「要再起動」への対応 |
| [ターミナルを使わない人のための入口](start/without-terminal.ja.md) | チャット、閲覧、進捗確認のみで行う基本操作 |

## セッション

| ページ | 主な内容 |
|---|---|
| [セッションを始める](sessions/start.ja.md) | 「はじめる」からエージェント、モデル、最初のプロンプトを指定してセッションを起動する |
| [スペースで作業を始める](sessions/spaces.ja.md) | リポジトリのない作業用に `~/spaces` の専用フォルダを用意し、「はじめる」から開始する |
| [プロジェクトでセッションに共通の指示を渡す](sessions/projects.ja.md) | 指示とリポジトリの一覧を一度だけ書き、両方が渡るセッションを始める |
| [worktree で並行して作業する](sessions/worktrees.ja.md) | セッションごとに専用のワークツリーを作成し、同じリポジトリで並行作業する |
| [Issue やチケットから始める](sessions/from-issues.ja.md) | 課題管理一覧の課題やプルリクエストからセッションを開始する |
| [セッションの状態を確認する](sessions/status.ja.md) | バッジや通知から応答待ちのセッションを確認する |
| [セッションに返事をする](sessions/reply.ja.md) | 会話を確認し、質問、プラン、許可のカードに応答して次の指示を送る |
| [送る内容を保留する・ターンを止める](sessions/queue.ja.md) | ターン中の指示を溜めて順に送り、キューがあるときにターンを止める |
| [プランにコメントする・レビューさせる](sessions/plans.ja.md) | プランの箇所にコメントを付けて返し、別のエージェントにレビューさせる |
| [スキルやコマンドを呼び出す](sessions/skills.ja.md) | セッションで呼べるスキルやコマンドを、一覧から選んで入力欄に入れる |
| [過去のメッセージから分岐する](sessions/branch-message.ja.md) | 自分の過去の発言から、そこまでの会話を持った新しいセッションを始める |
| [セッションが変えた内容を見る](sessions/changes.ja.md) | セッションが実際に触ったファイルを一覧で見る |
| [会話を Markdown で保存する](sessions/export.ja.md) | 会話全体を Markdown のファイルとしてダウンロードする |
| [回答を自分の言語で読む](sessions/translate.ja.md) | 別の言語で書かれた回答を、セッションに新しい指示を送らずに翻訳して読む |
| [セッションを止める・再開する](sessions/stop-resume.ja.md) | セッションをいったん止めて、あとで止めたところから続ける |
| [終わったら止める・動かしたままにする](sessions/auto-stop.ja.md) | 作業が終わったら止まるようにする。長い作業を自動停止させない |
| [終わったセッションを片付ける](sessions/cleanup.ja.md) | セッションをアーカイブし、不要なワークツリーやブランチを削除する（削除した項目はごみ箱から復元可能） |
| [使いすぎたセッションを予算で止める](sessions/budget.ja.md) | 推定の費用が予算に達したら、セッションを止める |
| [別のセッションやエージェントに引き継ぐ](sessions/handoff.ja.md) | 会話を新しいセッションや別の種類のエージェントで続ける |

## コード

| ページ | 主な内容 |
|---|---|
| [Git のサービスを接続する](code/connect-git.ja.md) | GitHub、Bitbucket、GitLab、Gitea、Forgejo を接続して、private リポジトリをクローン・push する |
| [リポジトリをクローンする](code/clone.ja.md) | リポジトリをワークスペースに持ってくる。何もないところから始める |
| [内蔵の Git を使う](code/internal-git.ja.md) | 外部のサービスを使わずに、テナントの中にリポジトリを置く |
| [リポジトリからセッションを起動する](code/launch-from-repo.ja.md) | 対象リポジトリからセッションを起動し、バッジで状態を確認する |
| [Git Flow を初期化する](code/git-flow.ja.md) | 課題から作るブランチを、git-flow の流儀にそろえる |
| [コミットグラフでコミットする](code/commit.ja.md) | 履歴と差分を見て、ターミナルを開かずにコミットする |
| [Subversion のリポジトリを使う](code/svn.ja.md) | Subversion のリポジトリをチェックアウトして、セッションで作業する |

## ファイルとターミナル

| ページ | 主な内容 |
|---|---|
| [ファイルを見る・ダウンロードする](files/browse.ja.md) | ワークスペースのファイルをたどって開き、ファイルやフォルダをダウンロードする |
| [ドキュメントや図を表示する](files/view.ja.md) | Markdown・スライド・`.drawio` の図・PDF・Office の文書を Console で読む |
| [ファイルを編集する](files/edit.ja.md) | 開いたファイルをその場で直して保存する。AI に書き換えを提案させる |
| [ファイルをセッションに渡す](files/send.ja.md) | 選んだ範囲を、指示を添えてセッションやアシスタントに送る |
| [ターミナルを使う](files/terminal.ja.md) | ブラウザのターミナルでコピー・貼り付けをし、入力の遅延を確かめ、フォントを変える |

## プレビュー

| ページ | 主な内容 |
|---|---|
| [起動した Web アプリを見る](preview/browser-pane.ja.md) | ワークスペースで起動した Web アプリを、ブラウザペインや軽量プレビューで開く |
| [プレビュー用のサブドメインを使う](preview/subdomains.ja.md) | アプリをルート直下の URL で開き、同僚やテナントの外の人に見せる |
| [プレビューで Google ログインを試す](preview/dev-signin.ja.md) | プレビューの URL や自分の PC のアプリで、Google ログインを試す |
| [エージェントが開いたブラウザを操作する](preview/agent-browser.ja.md) | エージェントのブラウザで、ログインなど人にしかできない操作を引き受ける |

## エージェント

| ページ | 主な内容 |
|---|---|
| [エージェントを選ぶ](agents/choose.ja.md) | 契約に合うエージェントを選んで接続し、デフォルトモデルや使わないモデルを決める |
| [Claude を接続する](agents/claude.ja.md) | Claude Code をセッションで動かす。リモートコントロールを使う |
| [Codex を接続する](agents/codex.ja.md) | ChatGPT のサブスクか API キーで Codex を動かす |
| [OpenCode を接続する](agents/opencode.ja.md) | いくつものプロバイダーのモデルを、OpenCode で切り替えて使う |
| [GitHub Copilot を接続する](agents/copilot.ja.md) | GitHub の接続だけで Copilot CLI を動かす |
| [Cursor を接続する](agents/cursor.ja.md) | Cursor のアカウントで Cursor CLI を動かす |
| [Grok Build を接続する](agents/grok.ja.md) | Grok Build でマネージドまたはターミナル（CLI）のセッションを始める |
| [Kiro を接続する](agents/kiro.ja.md) | Kiro を導入し、Builder ID などで動かす |
| [Antigravity を接続する](agents/agy.ja.md) | Google アカウントで Antigravity CLI を動かす |
| [Muse Code を接続する](agents/muse.ja.md) | Muse Code を導入し、Meta のアカウントか API キーで動かす |
| [Pi を接続する](agents/pi.ja.md) | API キーか ChatGPT のサブスクで Pi を動かし、ツールの実行を毎回承認する |
| [lcpp を使う](agents/lcpp.ja.md) | デプロイメントの llama.cpp エンジンや自分の llama-server でセッションを動かす |
| [料金と使用量を確かめる](agents/usage.ja.md) | モデルの定価、利用枠の残り、トークンを何に使ったかを見る。RTK で節約する |
| [作業方法を一度だけ書いておく](agents/instructions.ja.md) | 毎回の頼みごとを、すべてのエージェントに伝わるように書いておく |
| [手元の Claude Code の設定を持ち込む](agents/bring-claude-setup.ja.md) | 自分のスキル・サブエージェント・フックをワークスペースでも使う |

## フリート

| ページ | 主な内容 |
|---|---|
| [セッションをカードで見る](fleet/overview.ja.md) | 動いているセッションをカードで並べ、返事を待っているものを見つける |
| [セッションのつながりを時系列で見る](fleet/graph.ja.md) | どのセッションがどれを起動し、何が行き来したかを時間軸の図で見る |
| [作業グループで絞り込む](fleet/working-sets.ja.md) | 案件ごとにリポジトリや会話をまとめ、左ペインの表示を切り替える |
| [セッションから子セッションを起動する](fleet/child-sessions.ja.md) | セッションに別のセッションを起動させ、仕事を分けて渡させる |
| [セッション同士でやりとりさせる](fleet/messages.ja.md) | 並行して動くセッションの間で、短いメッセージを送らせる |
| [PR のレビューをセッションに伝える](fleet/pr-feedback.ja.md) | PR の CI の失敗やレビューの指摘を、PR を出したセッションに知らせる |
| [セッションに全体を見せる](fleet/fleet-visibility.ja.md) | セッションに、ほかのセッションの状態を見せ、気づいたことをメモに残させる |
| [フリート・オペレーターに任せる](fleet/operator.ja.md) | チャットから、セッションの起動・指示・報告の受け取りを任せる |
| [フリート・オペレーターの使いかたの例](fleet/operator-patterns.ja.md) | 並列の実装やクロスレビューなど、よく効く頼み方の型を知る |
| [決まった時刻に実行する](fleet/schedules.ja.md) | 決まった時刻や間隔で、エージェントに作業させる |
| [メモの自動実行で、見ていなくても作業を進める](fleet/memo-auto-run-practices.ja.md) | 指示・メモ・大きな作業・マージの書きかたなど、誰も見ていなくても回る型を知る |

## 連携

| ページ | 主な内容 |
|---|---|
| [AWS SSO を使う](integrations/aws-sso.ja.md) | ユーザーの権限でエージェントに AWS のコマンドを実行させる |
| [SSM で EC2 にログインする](integrations/aws-ssm.ja.md) | EC2 に、ブラウザのターミナルからログインする |
| [Google Cloud を使う](integrations/gcloud.ja.md) | ユーザーの権限でエージェントに Google Cloud のコマンドを実行させる |
| [セッションに MCP サーバーを追加する](integrations/mcp-servers.ja.md) | 社内のツールや外部のサービスを、MCP サーバーとしてエージェントに使わせる |
| [課題管理サービスを接続する](integrations/issue-tracker.ja.md) | Jira の課題や GitHub の Issue を「課題管理」ビューに並べ、そこからセッションを始める |
| [Jira を使う](integrations/jira.ja.md) | エージェントに、Jira の課題を読んだり起票したりしてもらう |
| [Confluence を使う](integrations/confluence.ja.md) | エージェントに、Confluence のページを探したり書いたりしてもらう |
| [GitHub の CLI を使う](integrations/github-cli.ja.md) | エージェントに、`gh` で GitHub のプルリクエストを作ったり読んだりしてもらう |
| [Bitbucket の CLI を使う](integrations/bitbucket-cli.ja.md) | エージェントに、`bkt` で Bitbucket のプルリクエストを作ったり、パイプラインを見たりしてもらう |
| [GitLab と Gitea の CLI を使う](integrations/gitlab-gitea-cli.ja.md) | エージェントに、`glab` と `tea` で GitLab のマージリクエストや Gitea / Forgejo のプルリクエストを扱ってもらう |
| [Discord・Slack とつなぐ](integrations/chat-bridge.ja.md) | セッションの通知を Discord や Slack で受け、返信やボタンで答える |
| [Microsoft Teams を使う](integrations/teams.ja.md) | エージェントに、チャネルのスレッドを読んだり、投稿や返信をしたりしてもらう。定時実行からも投稿できる |
| [監視ツールとつなぐ](integrations/ops-monitoring.ja.md) | PagerDuty・Grafana・CloudWatch・Zabbix・AWS を見ながら、アシスタントにインシデントの整理を手伝ってもらう |

## 画像

| ページ | 主な内容 |
|---|---|
| [画像ギャラリーを使う](images/gallery.ja.md) | フォルダの画像をカードで並べて見比べる |
| [画像を生成する](images/generate.ja.md) | エージェントを使わずに、デプロイメントのエンジンで画像をまとめて生成する |
| [スタジオで画像を仕上げる](images/studio.ja.md) | エージェントと話しながら、画像生成の下書きを直す |
| [セッションに画像を作らせる](images/from-session.ja.md) | 会話の中で、エージェントに画像を作ってもらう |

## ワークスペース

| ページ | 主な内容 |
|---|---|
| [ワークスペースを作り直す](workspace/recreate.ja.md) | 壊れた環境を、最新のイメージで作り直す |
| [マシンと使用状況を見る](workspace/machine.ja.md) | マシンのサイズと、メモリ・ディスクの使い方を確かめ、ディスクの空きを作る |
| [ツールチェーンを選ぶ](workspace/toolchains.ja.md) | Node.js・Java・Go のバージョンとタイムゾーンを選ぶ |
| [データベースを使うテストを動かす](workspace/databases.ja.md) | ワークスペースの中の PostgreSQL と MySQL でテストを動かす |
| [AWS のコードを手元のエミュレーターで試す](workspace/aws-emulator.ja.md) | 本物のアカウントに触らずに、AWS のコードを試す |
| [SSH でワークスペースに接続する](workspace/ssh.ja.md) | ヘルパーを入れ、このパソコンをサインインさせて、`ssh` でワークスペースに入る |
| [ssh・sftp・デスクトップアプリで使う](workspace/ssh-clients.ja.md) | `ssh`、`sftp`、Claude Code Desktop、Codex Desktop での使い方と、ワークスペースが拒否するもの |
| [SSH ヘルパーの更新と端末の管理](workspace/ssh-devices.ja.md) | ヘルパーを最新に保ち、変わったホストキーに対応し、パソコンをサインアウトする |
| [設定を書き出す・取り込む](workspace/export-import.ja.md) | 自分の設定を、別の環境やアカウントへ持っていく |
| [稼働時間とクラウド費用を見る](workspace/cost.ja.md) | ワークスペースがいつ動いていて、いくらかかっているかを見る |

## チーム

| ページ | 主な内容 |
|---|---|
| [セッションをメンバーに渡す](team/hand-over.ja.md) | 共有しているメンバーに、セッションの続きを引き継いでもらう |
| [受信箱でチームメイトに頼む](team/inbox.ja.md) | メンバーにメッセージや依頼を送り、引き受けた人がセッションを始める |
| [会話を共有する](team/share.ja.md) | 会話を読み取り専用で見せ、必要なら提案を受け付ける |
| [使用量の上限の状況を見せ合う](team/usage-limits.ja.md) | 利用上限にどれだけ近いかを、選んだメンバーに見せる |

## チャット

| ページ | 主な内容 |
|---|---|
| [アシスタントに質問する](chat/assistant.ja.md) | リポジトリなしで質問する。長い会話を圧縮し、作業計画を残す |
| [翻訳や専用のアシスタントを使う](chat/purpose-assistants.ja.md) | ファイルを翻訳・要約する。自分用のアシスタントを作り、[設定 › AI 補助](chat/purpose-assistants.ja.md#ai-補助を設定する) で機能を選ぶ |
| [メモをためて渡す](chat/memos.ja.md) | 思いついた指示をためて整理し、まとめてセッションに送る |
| [メモを自動で実行する](chat/memo-auto-run.ja.md) | カテゴリのメモを、指定した指示でセッションとして実行する（「今すぐ実行」または自動実行） |
| [自動実行の設定をリポジトリに置く](chat/memo-auto-run-repo-file.ja.md) | カテゴリの自動実行の設定を `.agent-fleet/autorun.yaml` に置き、違いを Console で承認する |

## メモリ

| ページ | 主な内容 |
|---|---|
| [どのメモリを使うか決める](memory/which-memory.ja.md) | 指示のファイル・エージェント自身のメモリ・Agent Fleet のメモリの違いを知り、どれを使うか決める |
| [エージェントのメモリを見る・直す](memory/overview.ja.md) | エージェントが覚えたことを読み、書き直し、ピン留めし、忘れさせる |
| [メモリの変更を確かめる](memory/changes.ja.md) | 誰が・いつ・何を変えたかを確かめ、まずい変更を元に戻す |
| [メモリの使いかたを設定する](memory/settings.ja.md) | セッションにメモリを使わせる。Claude Code のメモリを引き継ぐ |
| [古くなったメモリを見つける](memory/lint.ja.md) | なくなったパスや廃止した用語を使うメモリを点検し、印を付ける |
| [メモリの自動整理を使う](memory/tidy-up.ja.md) | メモリを直す提案をモデルに作らせ、1 件ずつ承認する |
| [メモリを取り込む・書き出す](memory/import-export.ja.md) | Claude Code や muse のメモリを取り込み、Claude Code へ書き戻す。フォルダがなくなったリポジトリのメモリを移す |
| [スナップショットでメモリを戻す](memory/snapshots.ja.md) | Claude Code や Codex 自身のメモリの履歴を見て、ある時点に戻す。別の環境へ持っていく |
| [外部のエージェントからメモリを使う](memory/external.ja.md) | 手元の Claude Code や claude.ai から Agent Fleet のメモリを使う。手元のメモリを持ち込む |

## 外からつなぐ

| ページ | 主な内容 |
|---|---|
| [外部の Claude からワークスペースを動かす](outside/external-claude.ja.md) | 手元の Claude Code や Claude Desktop から、トークンでセッションを動かす |
| [リモートの MCP クライアントをサインインでつなぐ](outside/oauth-client.ja.md) | claude.ai・ChatGPT・Claude Code・Codex を、トークンなしでつなぐ |
| [手元の Claude Code の作業をワークスペースに移す](outside/move-work-in.ja.md) | 手元で始めた作業を push して、ワークスペースのセッションで続ける |

## 設定

| ページ | 主な内容 |
|---|---|
| [表示とアカウントを変える](settings/display.ja.md) | 言語・タイムゾーン・テーマ・フォントを変え、サインイン方法を追加する |
| [通知を受け取る](settings/notifications.ja.md) | 通知の種類ごとに、未読ドット・OS の通知・読み上げを選ぶ |
| [読み上げを使う](settings/read-aloud.ja.md) | 回答を声で読み上げる。声と読み方を選ぶ |

## セキュリティ

| ページ | 主な内容 |
|---|---|
| [認証情報を安全に扱う](security/credentials.ja.md) | トークンやキーをどこに置き、どこに書かないかを知る |
| [ライセンスの置き場所](security/licenses.ja.md) | Console、イメージ、rootfs のライセンス表示を探す |

## トラブルシューティング

| ページ | 主な内容 |
|---|---|
| [ワークスペースが起動しない・止まった](troubleshooting/workspace.ja.md) | 電源ボタンの横のバッジや、起動・ディスクのメッセージから直し方を探す |
| [セッションが再開できない・見当たらない](troubleshooting/sessions.ja.md) | 消えた・再開できない・途中で止まったセッション、共有や定時実行の不調を直す |
| [エージェントにログインできない・モデルが出ない](troubleshooting/agents.ja.md) | ログインの期限切れ、選べないモデル、止まったアシスタントを直す |
| [クローンや認証に失敗する](troubleshooting/git.ja.md) | クローン、private リポジトリの認証、submodule の失敗を直す |
| [プレビューやブラウザが表示されない](troubleshooting/preview.ja.md) | ブラウザペインやプレビューの URL に出るエラーから直し方を探す |
| [MCP・クラウド・Jira が動かない](troubleshooting/integrations.ja.md) | MCP サーバー、AWS・Google Cloud のコマンド、`jira`、外から接続するアプリの不調を直す |
| [失敗する Workspace SSH の接続を直す](troubleshooting/ssh.ja.md) | ヘルパーや `ssh` が表示するメッセージから対処を探す |
| [ターミナルやスマートフォンで操作できない](troubleshooting/terminal-phone.ja.md) | キー操作、コピー＆ペースト、スマートフォンでの操作、出ないメニューを直す |
| [よくある質問](troubleshooting/faq.ja.md) | 最初に試すことと、よく聞かれる質問の答えを読む |
| [不具合を報告する・要望を出す](troubleshooting/report.ja.md) | Agent Fleet そのものの不具合や、ほしい機能を Issue で伝える |
