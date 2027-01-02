# Settings a link can open

Made from the Console's list of settings; do not edit by hand.

In an answer in the Console, `[name](?settings=<id>)` becomes a link that opens the setting. Only the
ids below work, and the Console writes the name itself, in the reader's language. The link only opens:
it changes nothing, and it gives no access to a setting the reader's role does not have.

A setting is changed by the reader, on its page. Never offer to change one, and never say that you did.

## Personal settings (every member)

### 表示 / Display

- `display.language` 言語 / Language
- `display.region-format` 地域の形式 / Region format
- `display.time-zone` タイムゾーン / Time zone
- `display.pane-layout` メイン領域の配置 / Main area layout
- `display.swipe-switch` スワイプで切り替え / Switch by swiping
- `display.theme` テーマ / Theme
- `display.text-contrast` 文字のコントラスト / Text contrast
- `display.session-theme` セッションのテーマ / Session theme
- `display.shared-theme` 共有セッションのテーマ / Shared session theme
- `display.per-tenant` テナントごとに外観を分ける / Separate appearance per tenant
- `display.shuffle` 色をランダムに / Random colors
- `display.color.topbarColor` 上部バーの背景 / Top bar background
- `display.color.leftpaneColor` 左ペインの背景 / Left pane background
- `display.color.viewerColor` ファイルビューアの背景 / File viewer background
- `display.color.chatColor` セッションの背景 / Session background
- `display.color.sharedColor` 共有セッションの背景 / Shared session background
- `display.cjk-font` 和文フォント / Japanese font
- `display.terminal-font` ターミナル / Terminal: フォント / Font
- `display.terminal-font-size` ターミナル / Terminal: 文字サイズ / Font size
- `display.terminal-copy-paste` ターミナル / Terminal: Ctrl+C / Ctrl+V でコピー・貼り付け / Ctrl+C / Ctrl+V copy and paste
- `display.viewer-font` ファイルビューア / File viewer: フォント / Font
- `display.viewer-font-size` ファイルビューア / File viewer: 文字サイズ / Font size
- `display.tab-width` ファイルビューア / File viewer: タブ幅 / Tab width
- `display.line-numbers` ファイルビューア / File viewer: 行番号 / Line numbers
- `display.wrap` ファイルビューア / File viewer: 折り返し / Wrap
- `display.minimap` ファイルビューア / File viewer: ミニマップ / Minimap
- `display.markdown-wrap` Markdown 表示 / Markdown: コードブロックを折り返す / Wrap code blocks
- `display.session-font` セッションのチャット / Session chat: フォント / Font
- `display.session-font-size` セッションのチャット / Session chat: 文字サイズ / Font size
- `display.nyan-spinner` 進行中の表示 / Progress indicator: 猫のスピナー / Cat spinner
- `display.reader-font` 朗読ビュー / Reader view: フォント / Font
- `display.reader-font-size` 朗読ビュー / Reader view: 文字サイズ / Font size
- `display.icon-set` ファイルアイコン / File icons: アイコンセット / Icon set

### アカウント / Account

- `account.sign-in` サインイン方法 / Sign-in method

### キー操作 / Keyboard

- `keys.terminal-priority` 端末フォーカス中はアプリより端末を優先 / Prefer the terminal over the app while the terminal is focused
- `keys.shell-passthrough` shell / SSM 端末へキーをすべて渡す（Ctrl+K・Ctrl+P 含む） / Pass all keys to shell / SSM terminals (incl. Ctrl+K, Ctrl+P)
- `keys.send-key` 送信キー / Send key
- `keys.reply-suggestions` 返信サジェストを表示（コンポーザー上に候補チップ） / Show reply suggestions (candidate chips above the composer)
- `keys.learned-replies` 学習済みの返信候補 / Learned replies
- `keys.shortcuts` ショートカットの割り当て / Shortcut assignments

### 読み上げ / Read aloud

- `tts.enabled` 音声読み上げ / Read aloud
- `tts.background` バックグラウンドでの再生 / Playback in the background
- `tts.background-volume` バックグラウンドの音量 / Background volume
- `tts.stereo` ペイン位置に合わせて左右へ振る / Pan left/right to match the pane position
- `tts.engine` 音声エンジン / Voice engine
- `tts.language` 読み上げ言語 / Read-aloud language
- `tts.voicevox-voice` 話者（ずんだもん） / Speaker (Zundamon)
- `tts.zundamon-volume` ずんだもんの音量 / Zundamon volume
- `tts.polly-voice` 話者（Polly） / Speaker (Polly)
- `tts.voice-per-session` セッションごとに声を変える / Use a different voice per session
- `tts.voice-pool` キャラクター / Characters
- `tts.emotion` 内容で感情を変える / Vary emotion by content
- `tts.speed` 読み上げ速度 / Reading speed
- `tts.read-replies` 新しい回答を自動で読み上げ / Auto-read new replies
- `tts.read-work` 作業過程を小声で読む / Read the work-in-progress quietly
- `tts.work-volume` 作業過程の音量 / Work-in-progress volume
- `tts.read-all-panes` 開いている全ペインで読む / Read across all open panes
- `tts.summarize` 長い回答は要約して読む / Summarize long replies before reading
- `tts.read-questions` 確認・質問を読み上げる / Read confirmations/questions
- `tts.shorten-code` コード片を省略して読む / Abbreviate code snippets when reading
- `tts.particle-pause` 助詞のあとで一呼吸 / Pause after particles
- `tts.english-kana` 英語をカタカナ読み / Read English in katakana
- `tts.dictionary` 読み仮名辞書 / Reading dictionary
- `tts.cache` 音声キャッシュ / Audio cache
- `tts.reset` 設定を初期状態にリセット / Reset settings to initial state

### 通知 / Notifications

- `notifications.os-permission` OS の通知 / OS notification
- `notifications.voice` セッションの音声通知 / Session voice notifications
- `notifications.turn-own.unread` 未読ドット / Unread dot: ターン完了 / Turn finished
- `notifications.turn-own.os` OS の通知 / OS notification: ターン完了 / Turn finished
- `notifications.turn-own.voice` 読み上げ / Read aloud: ターン完了 / Turn finished
- `notifications.turn-child.unread` 未読ドット / Unread dot: ターン完了（子セッション） / Turn finished (child session)
- `notifications.turn-child.os` OS の通知 / OS notification: ターン完了（子セッション） / Turn finished (child session)
- `notifications.turn-child.voice` 読み上げ / Read aloud: ターン完了（子セッション） / Turn finished (child session)
- `notifications.needs-input.os` OS の通知 / OS notification: 回答が必要 / Needs your answer
- `notifications.needs-input.voice` 読み上げ / Read aloud: 回答が必要 / Needs your answer
- `notifications.usage-reset.unread` 未読ドット / Unread dot: 利用上限のリセット / Usage limit reset
- `notifications.usage-reset.os` OS の通知 / OS notification: 利用上限のリセット / Usage limit reset
- `notifications.usage-reset.voice` 読み上げ / Read aloud: 利用上限のリセット / Usage limit reset
- `notifications.session-report.unread` 未読ドット / Unread dot: セッションからの報告 / Session report
- `notifications.session-report.os` OS の通知 / OS notification: セッションからの報告 / Session report
- `notifications.session-report.voice` 読み上げ / Read aloud: セッションからの報告 / Session report
- `notifications.pull-request.unread` 未読ドット / Unread dot: プルリクエスト / Pull requests
- `notifications.pull-request.os` OS の通知 / OS notification: プルリクエスト / Pull requests
- `notifications.pull-request.voice` 読み上げ / Read aloud: プルリクエスト / Pull requests
- `notifications.rate-limit.unread` 未読ドット / Unread dot: レート制限 / Rate limit
- `notifications.rate-limit.os` OS の通知 / OS notification: レート制限 / Rate limit
- `notifications.rate-limit.voice` 読み上げ / Read aloud: レート制限 / Rate limit
- `notifications.schedule.unread` 未読ドット / Unread dot: スケジュール実行 / Scheduled runs
- `notifications.schedule.os` OS の通知 / OS notification: スケジュール実行 / Scheduled runs
- `notifications.schedule.voice` 読み上げ / Read aloud: スケジュール実行 / Scheduled runs
- `notifications.handoff.os` OS の通知 / OS notification: 引き継ぎ / Handoffs
- `notifications.handoff.voice` 読み上げ / Read aloud: 引き継ぎ / Handoffs
- `notifications.cloud-login.os` OS の通知 / OS notification: クラウドへのログイン / Cloud sign-in
- `notifications.cloud-login.voice` 読み上げ / Read aloud: クラウドへのログイン / Cloud sign-in
- `notifications.terminal.unread` 未読ドット / Unread dot: ターミナルの通知 / Terminal notifications
- `notifications.terminal.os` OS の通知 / OS notification: ターミナルの通知 / Terminal notifications
- `notifications.terminal.voice` 読み上げ / Read aloud: ターミナルの通知 / Terminal notifications
- `notifications.spend-budget.os` OS の通知 / OS notification: 予算による停止 / Budget stops
- `notifications.spend-budget.voice` 読み上げ / Read aloud: 予算による停止 / Budget stops
- `notifications.auto-run.os` OS の通知 / OS notification: 自動実行 / Auto-run
- `notifications.auto-run.voice` 読み上げ / Read aloud: 自動実行 / Auto-run
- `notifications.assistant.unread` 未読ドット / Unread dot: アシスタント / Assistant
- `notifications.assistant.os` OS の通知 / OS notification: アシスタント / Assistant
- `notifications.assistant.voice` 読み上げ / Read aloud: アシスタント / Assistant
- `notifications.other.unread` 未読ドット / Unread dot: その他のお知らせ / Other notices
- `notifications.other.os` OS の通知 / OS notification: その他のお知らせ / Other notices
- `notifications.other.voice` 読み上げ / Read aloud: その他のお知らせ / Other notices
- `notifications.project-turn-own.unread` プロジェクト: 未読の点 / Projects: Unread dot: ターン完了（コーディネーター） / Turn finished (coordinator)
- `notifications.project-turn-own.os` プロジェクト: OS 通知 / Projects: OS notification: ターン完了（コーディネーター） / Turn finished (coordinator)
- `notifications.project-turn-own.voice` プロジェクト: 読み上げ / Projects: Read aloud: ターン完了（コーディネーター） / Turn finished (coordinator)
- `notifications.project-turn-child.unread` プロジェクト: 未読の点 / Projects: Unread dot: ターン完了（コーディネーターより下） / Turn finished (below the coordinator)
- `notifications.project-turn-child.os` プロジェクト: OS 通知 / Projects: OS notification: ターン完了（コーディネーターより下） / Turn finished (below the coordinator)
- `notifications.project-turn-child.voice` プロジェクト: 読み上げ / Projects: Read aloud: ターン完了（コーディネーターより下） / Turn finished (below the coordinator)
- `notifications.project-needs-input.os` プロジェクト: OS 通知 / Projects: OS notification: 回答が必要 / Needs your answer
- `notifications.project-needs-input.voice` プロジェクト: 読み上げ / Projects: Read aloud: 回答が必要 / Needs your answer
- `notifications.project-session-report.unread` プロジェクト: 未読の点 / Projects: Unread dot: セッションからの報告 / Session report
- `notifications.project-session-report.os` プロジェクト: OS 通知 / Projects: OS notification: セッションからの報告 / Session report
- `notifications.project-session-report.voice` プロジェクト: 読み上げ / Projects: Read aloud: セッションからの報告 / Session report
- `notifications.project-pull-request.unread` プロジェクト: 未読の点 / Projects: Unread dot: プルリクエスト / Pull requests
- `notifications.project-pull-request.os` プロジェクト: OS 通知 / Projects: OS notification: プルリクエスト / Pull requests
- `notifications.project-pull-request.voice` プロジェクト: 読み上げ / Projects: Read aloud: プルリクエスト / Pull requests
- `notifications.project-rate-limit.unread` プロジェクト: 未読の点 / Projects: Unread dot: レート制限 / Rate limit
- `notifications.project-rate-limit.os` プロジェクト: OS 通知 / Projects: OS notification: レート制限 / Rate limit
- `notifications.project-rate-limit.voice` プロジェクト: 読み上げ / Projects: Read aloud: レート制限 / Rate limit
- `notifications.project-schedule.unread` プロジェクト: 未読の点 / Projects: Unread dot: スケジュール実行 / Scheduled runs
- `notifications.project-schedule.os` プロジェクト: OS 通知 / Projects: OS notification: スケジュール実行 / Scheduled runs
- `notifications.project-schedule.voice` プロジェクト: 読み上げ / Projects: Read aloud: スケジュール実行 / Scheduled runs
- `notifications.project-cloud-login.os` プロジェクト: OS 通知 / Projects: OS notification: クラウドへのログイン / Cloud sign-in
- `notifications.project-cloud-login.voice` プロジェクト: 読み上げ / Projects: Read aloud: クラウドへのログイン / Cloud sign-in
- `notifications.project-terminal.unread` プロジェクト: 未読の点 / Projects: Unread dot: ターミナルの通知 / Terminal notifications
- `notifications.project-terminal.os` プロジェクト: OS 通知 / Projects: OS notification: ターミナルの通知 / Terminal notifications
- `notifications.project-terminal.voice` プロジェクト: 読み上げ / Projects: Read aloud: ターミナルの通知 / Terminal notifications
- `notifications.project-spend-budget.os` プロジェクト: OS 通知 / Projects: OS notification: 予算による停止 / Budget stops
- `notifications.project-spend-budget.voice` プロジェクト: 読み上げ / Projects: Read aloud: 予算による停止 / Budget stops
- `notifications.project-auto-run.os` プロジェクト: OS 通知 / Projects: OS notification: 自動実行 / Auto-run
- `notifications.project-auto-run.voice` プロジェクト: 読み上げ / Projects: Read aloud: 自動実行 / Auto-run
- `notifications.project-other.unread` プロジェクト: 未読の点 / Projects: Unread dot: その他のお知らせ / Other notices
- `notifications.project-other.os` プロジェクト: OS 通知 / Projects: OS notification: その他のお知らせ / Other notices
- `notifications.project-other.voice` プロジェクト: 読み上げ / Projects: Read aloud: その他のお知らせ / Other notices
- `notifications.push.device` この端末へのプッシュ通知 / Push to this device: この端末でプッシュ通知を受け取る / Push notifications on this device
- `notifications.push.kind.question` プッシュする通知 / Send a push for: 質問が待っているとき / A question is waiting
- `notifications.push.kind.plan-approval` プッシュする通知 / Send a push for: プランの承認待ちのとき / A plan is waiting for approval
- `notifications.push.kind.permission-request` プッシュする通知 / Send a push for: 権限の許可待ちのとき / A permission request is waiting
- `notifications.push.kind.answer-ready` プッシュする通知 / Send a push for: ターンが終わったとき / A turn has finished
- `notifications.push.kind.turn-failed` プッシュする通知 / Send a push for: 自動実行のターンが失敗したとき / An auto-run turn has failed
- `notifications.push.origin.own` 自分で起動 / You: そのセッション / The session
- `notifications.push.origin.own-child` 自分で起動 / You: そのセッションが起動したセッション / Sessions it starts
- `notifications.push.origin.autorun` 自動実行 / Auto-run: そのセッション / The session
- `notifications.push.origin.autorun-child` 自動実行 / Auto-run: そのセッションが起動したセッション / Sessions it starts
- `notifications.push.origin.schedule` スケジュール / Schedule: そのセッション / The session
- `notifications.push.origin.schedule-child` スケジュール / Schedule: そのセッションが起動したセッション / Sessions it starts
- `notifications.push.origin.project` プロジェクト / Projects: コーディネーター / Coordinator
- `notifications.push.origin.project-child` プロジェクト / Projects: 配下のセッション / Sessions below it
- `notifications.push.origin.project-child-turns` プロジェクト / Projects: 配下のターン終了も / Their finished turns too
- `notifications.push.origin.assistant` アシスタント / Assistant: メッセージ / Its messages
- `notifications.push.devices` この端末へのプッシュ通知 / Push to this device: 端末 / Devices
- `notifications.service.discord` サービス通知 / Service notifications: Discord
- `notifications.service.slack` サービス通知 / Service notifications: Slack

### 利用枠ボード / Limit board

- `limits.audience` 見せる相手 / Who sees it
- `limits.members` 見せる相手 / Who sees it: 選んだメンバー / Chosen members
- `limits.level` 見せる範囲 / How much

### セッション / Sessions

- `sessions.archive-stopped` 停止中セッションのアーカイブ / Archive stopped sessions after
- `sessions.budget` 新しいセッションの予算 / Budget for new sessions
- `sessions.messages` セッション間メッセージ / Messages between sessions
- `sessions.start-sessions` セッションからのセッション起動 / Starting sessions from sessions
- `sessions.pr-feedback` PR へのフィードバックをセッションに伝える / Tell sessions about their PR's feedback
- `sessions.child-limit` 子セッションの同時本数 / Children per session
- `sessions.search` 過去セッションの検索 / Past-session search

### アシスタント / Assistant

- `assistant.reply-language` 回答言語 / Reply language
- `assistant.agent-order` エージェント優先順位 / Agent priority
- `assistant.model.claude` アシスタントのモデル / Assistant models: Claude
- `assistant.model.codex` アシスタントのモデル / Assistant models: Codex
- `assistant.model.opencode` アシスタントのモデル / Assistant models: OpenCode
- `assistant.model.cursor` アシスタントのモデル / Assistant models: Cursor
- `assistant.model.agy` アシスタントのモデル / Assistant models: Antigravity
- `assistant.model.muse` アシスタントのモデル / Assistant models: Muse
- `assistant.auto-reply` セッション報告への自動応答 / Auto-respond to session reports
- `assistant.auto-reply-limit` 自動応答の上限回数 / Unattended auto-reply limit
- `assistant.auto-reply-model` 自動応答のモデル / Auto-reply model
- `assistant.auto-reply-delay` 自動応答の束ね時間 / Auto-reply bundling window
- `assistant.quiet-reports` 静かな完了報告 / Quiet completion reports
- `assistant.auto-pilot` 自動進行（質問・プランの自動対応） / Auto-pilot (auto-handle questions & plans)
- `assistant.auto-resume` 中断時の自動再開 / Auto-resume interrupted turns
- `assistant.compact` コンテキストの自動圧縮 / Auto-compact chat context
- `assistant.compact-at` 自動圧縮の閾値（トークン） / Auto-compact threshold (tokens)
- `assistant.output-limit` セッション出力の取得上限 / Session output fetch limit
- `assistant.theme` アシスタントのテーマ / Assistant theme
- `assistant.color` アシスタントの背景 / Assistant background
- `assistant.writes` メインの会話 / Main conversation: アシスタントから書く / Let the Assistant write by itself
- `assistant.summary-hour` メインの会話 / Main conversation: 毎日のまとめの時刻 / Daily summary at
- `assistant.wake` メインの会話 / Main conversation: まとめのためにワークスペースを起動する / Start the workspace for the daily summary
- `assistant.mcp-sources` MCP ソース / MCP sources
- `assistant.day-limit` メインの会話 / Main conversation: 日中のメッセージの上限（1 日） / Messages during the day, at most
- `assistant.quiet-from` メインの会話 / Main conversation: 静かな時間の開始 / Quiet hours from
- `assistant.quiet-to` メインの会話 / Main conversation: 静かな時間の終了 / Quiet hours until
- `assistant.extracts` メインの会話 / Main conversation: セッションの質問と最後の回答を読ませる / Let it read your sessions’ questions and last answers
- `assistant.source.sessions` アシスタントが見るもの / What the Assistant looks at: セッション / sessions
- `assistant.source.working_copies` アシスタントが見るもの / What the Assistant looks at: 作業コピー / working copies
- `assistant.source.pull_requests` アシスタントが見るもの / What the Assistant looks at: プルリクエスト / pull requests
- `assistant.source.agent_sign_ins` アシスタントが見るもの / What the Assistant looks at: エージェントのサインイン / agent sign-ins
- `assistant.source.mcp_sign_ins` アシスタントが見るもの / What the Assistant looks at: MCP サーバーのサインイン / MCP server sign-ins
- `assistant.source.cloud_sign_ins` アシスタントが見るもの / What the Assistant looks at: クラウドのサインイン / cloud sign-ins
- `assistant.source.work_items` アシスタントが見るもの / What the Assistant looks at: 作業項目 / work items
- `assistant.source.schedules` アシスタントが見るもの / What the Assistant looks at: スケジュール / schedules
- `assistant.source.queues` アシスタントが見るもの / What the Assistant looks at: メッセージキュー / message queues

### AI 補助 / AI assistance

- `aiassist.agent-order` エージェント優先順位 / Agent priority
- `aiassist.short-model.claude` 短文生成のモデル / Model for short labels: Claude
- `aiassist.short-model.codex` 短文生成のモデル / Model for short labels: Codex
- `aiassist.short-model.opencode` 短文生成のモデル / Model for short labels: OpenCode
- `aiassist.short-model.cursor` 短文生成のモデル / Model for short labels: Cursor
- `aiassist.short-model.agy` 短文生成のモデル / Model for short labels: Antigravity
- `aiassist.short-model.muse` 短文生成のモデル / Model for short labels: Muse
- `aiassist.prose-model.claude` 文章生成のモデル / Model for prose: Claude
- `aiassist.prose-model.codex` 文章生成のモデル / Model for prose: Codex
- `aiassist.prose-model.opencode` 文章生成のモデル / Model for prose: OpenCode
- `aiassist.prose-model.cursor` 文章生成のモデル / Model for prose: Cursor
- `aiassist.prose-model.agy` 文章生成のモデル / Model for prose: Antigravity
- `aiassist.prose-model.muse` 文章生成のモデル / Model for prose: Muse
- `aiassist.title.session.enabled` セッション件名の提案 / Session title suggestion
- `aiassist.title.session.agent` セッション件名の提案 / Session title suggestion: エージェント / Agent
- `aiassist.title.session.model` セッション件名の提案 / Session title suggestion: モデル / Model
- `aiassist.title.chat.enabled` 会話タイトルの提案 / Chat title suggestion
- `aiassist.title.chat.agent` 会話タイトルの提案 / Chat title suggestion: エージェント / Agent
- `aiassist.title.chat.model` 会話タイトルの提案 / Chat title suggestion: モデル / Model
- `aiassist.branch.suggest.enabled` ブランチ名の提案 / Branch name suggestion
- `aiassist.branch.suggest.agent` ブランチ名の提案 / Branch name suggestion: エージェント / Agent
- `aiassist.branch.suggest.model` ブランチ名の提案 / Branch name suggestion: モデル / Model
- `aiassist.suggest.session.enabled` 返信候補（セッション） / Reply suggestions (session)
- `aiassist.suggest.session.agent` 返信候補（セッション） / Reply suggestions (session): エージェント / Agent
- `aiassist.suggest.session.model` 返信候補（セッション） / Reply suggestions (session): モデル / Model
- `aiassist.suggest.chat.enabled` 返信候補（チャット） / Reply suggestions (chat)
- `aiassist.suggest.chat.agent` 返信候補（チャット） / Reply suggestions (chat): エージェント / Agent
- `aiassist.suggest.chat.model` 返信候補（チャット） / Reply suggestions (chat): モデル / Model
- `aiassist.suggest.edit.enabled` 変更提案（エディタ） / Edit suggestions (editor)
- `aiassist.suggest.edit.agent` 変更提案（エディタ） / Edit suggestions (editor): エージェント / Agent
- `aiassist.suggest.edit.model` 変更提案（エディタ） / Edit suggestions (editor): モデル / Model
- `aiassist.plan.update.enabled` 作業計画の更新 / Work-plan update
- `aiassist.plan.update.agent` 作業計画の更新 / Work-plan update: エージェント / Agent
- `aiassist.plan.update.model` 作業計画の更新 / Work-plan update: モデル / Model
- `aiassist.translate.mirror.enabled` 回答の翻訳（ミラー） / Answer translation (mirror)
- `aiassist.translate.mirror.agent` 回答の翻訳（ミラー） / Answer translation (mirror): エージェント / Agent
- `aiassist.translate.mirror.model` 回答の翻訳（ミラー） / Answer translation (mirror): モデル / Model
- `aiassist.auto-translate` 自動翻訳 / Translate automatically

### 画像生成 / Image generation

- `imagegen.enabled` 画像生成 / Image generation
- `imagegen.provider-order` 画像生成の優先順位 / Image provider order

### エージェントへの指示 / Agent instructions

- `instructions.enabled` ユーザー指示を使う / Use my instructions
- `instructions.text` 指示の内容（Markdown） / Instructions (Markdown)
- `instructions.targets` 配り先 / Where it goes
- `instructions.fleet` ワークスペースの方針 / Workspace guide

### スキル / Skills

- `skills.list` スキル / Skills

### エージェントメモリ / Agent memory

- `memory.enabled` セッションに Agent Fleet のメモリを使わせる / Let sessions use Agent Fleet memory
- `memory.claude-sync` Claude Code のメモリとの同期 / Sync with Claude Code's own memory
- `memory.outside` Agent Fleet の外からメモリを使わせる / Use Agent Fleet memory from outside Agent Fleet
- `memory.tidy-up` メモリの自動整理（提案） / Memory tidy-up (suggestions)
- `memory.tidy-up-run` 整理の状況 / Tidy-up status
- `memory.lint` lint の自動マーク / Automatic lint marks
- `memory.task.claude` 取り込み・書き出し / Import & export: Claude Code から取り込む / Import from Claude Code
- `memory.task.muse` 取り込み・書き出し / Import & export: muse から取り込む / Import from muse
- `memory.task.bundle` 取り込み・書き出し / Import & export: このバンドルの Agent Fleet のメモリ / Agent Fleet memory in this bundle
- `memory.task.writeback` 取り込み・書き出し / Import & export: Claude Code へ書き戻す / Write back to Claude Code
- `memory.task.move` 取り込み・書き出し / Import & export: フォルダがなくなったリポジトリのメモリを移す / Move memories of a repository whose folder is gone
- `memory.task.lint` 取り込み・書き出し / Import & export: メモリのリントレポート / Memory lint report
- `memory.task.promote` 取り込み・書き出し / Import & export: リポジトリの文書へ昇格 / Promote to repository documents

### メモリのスナップショット / Memory snapshots

- `memorysnapshots.codex` Codex 自身のメモリ機能 / Codex's own memories
- `memorysnapshots.auto` 自動スナップショット / Automatic snapshots
- `memorysnapshots.now` 今すぐスナップショット / Snapshot now
- `memorysnapshots.history` 履歴 / History
- `memorysnapshots.transfer` 書き出し・取り込み / Export & import

### このアプリについて / About

- `about.page` このアプリについて / About

### 接続状態 / Connection status

- `credentials.remove-unusable` 削除する / Remove them
- `credentials.reset-own` 自分の設定をリセット / Reset my settings

### Claude Code

- `credentials.claude` Claude Code
- `agents.claude.enabled` Claude Code: このエージェントを使う / Use this agent
- `agents.claude.route` Claude Code: デフォルトの経路 / Default route
- `agents.claude.model` Claude Code: デフォルトモデル / Default model
- `agents.claude.effort` Claude Code: デフォルトの推論の強さ / Default effort
- `agents.claude.start-mode` Claude Code: 開始モード / Start mode
- `agents.claude.permission-prompts` Claude Code: 権限確認 / Tool permissions
- `agents.claude.hidden-models` Claude Code: 使わないモデル / Models to exclude
- `agents.claude.thinking` Claude Code: 思考を展開して表示 / Show thinking expanded
- `agents.claude.rtk` Claude Code: RTK（トークン節約） / RTK (token savings)
- `agents.claude.custom-models` Claude Code: Claude の追加モデル / Additional Claude models
- `agents.claude.stream` Claude Code: 返答をストリーミング表示 / Stream replies in the chat view
- `agents.claude.resume-cut-off` Claude Code: 中断したターンの自動再開 / Auto-resume a cut-off turn
- `agents.claude.resume-after-limit` Claude Code: 利用上限リセット後の自動再開 / Auto-resume after a usage limit resets
- `agents.claude.remote-control` Claude Code: リモートコントロール / Remote control
- `agents.claude.notifications` Claude Code: 通知 / Notifications
- `agents.claude.idle-compaction` Claude Code: アイドル中の自動圧縮 / Idle compaction
- `agents.claude.compact-window` Claude Code: 約 40 万トークンでの自動圧縮 / Auto-compact at about 400K

### Codex

- `credentials.codex` Codex
- `agents.codex.enabled` Codex: このエージェントを使う / Use this agent
- `agents.codex.route` Codex: デフォルトの経路 / Default route
- `agents.codex.model` Codex: デフォルトモデル / Default model
- `agents.codex.effort` Codex: デフォルトの推論の強さ / Default effort
- `agents.codex.start-mode` Codex: 開始モード / Start mode
- `agents.codex.hidden-models` Codex: 使わないモデル / Models to exclude
- `agents.codex.thinking` Codex: 思考を展開して表示 / Show thinking expanded
- `agents.codex.rtk` Codex: RTK（トークン節約） / RTK (token savings)
- `agents.codex.remember-defaults` Codex: Codex 自身のモデルと推論レベルを記憶 / Remember Codex's own model and reasoning level
- `agents.codex.resume-after-limit` Codex: 利用上限リセット後の自動再開 / Auto-resume after a usage limit resets
- `agents.codex.model-nudge` Codex: 利用制限時のモデル切替案内 / Model-switch nudge at usage limits

### OpenCode

- `credentials.opencode` OpenCode
- `credentials.opencode.enabled` OpenCode: opencode を使う / Use opencode
- `credentials.opencode.usage` OpenCode: opencode.ai への課金 / opencode.ai billing
- `credentials.provider-keys` OpenCode: その他のプロバイダのキー / Other provider keys
- `agents.opencode.enabled` OpenCode: このエージェントを使う / Use this agent
- `agents.opencode.route` OpenCode: デフォルトの経路 / Default route
- `agents.opencode.model` OpenCode: デフォルトモデル / Default model
- `agents.opencode.effort` OpenCode: デフォルトの推論の強さ / Default effort
- `agents.opencode.start-mode` OpenCode: 開始モード / Start mode
- `agents.opencode.hidden-models` OpenCode: 使わないモデル / Models to exclude
- `agents.opencode.thinking` OpenCode: 思考を展開して表示 / Show thinking expanded
- `agents.opencode.rtk` OpenCode: RTK（トークン節約） / RTK (token savings)

### Antigravity

- `credentials.agy` Antigravity
- `agents.agy.enabled` Antigravity: このエージェントを使う / Use this agent
- `agents.agy.route` Antigravity: デフォルトの経路 / Default route
- `agents.agy.model` Antigravity: デフォルトモデル / Default model
- `agents.agy.permission-prompts` Antigravity: 権限確認 / Tool permissions
- `agents.agy.hidden-models` Antigravity: 使わないモデル / Models to exclude
- `agents.agy.rtk` Antigravity: RTK（トークン節約） / RTK (token savings)

### GitHub Copilot

- `credentials.copilot` GitHub Copilot
- `agents.copilot.enabled` GitHub Copilot: このエージェントを使う / Use this agent
- `agents.copilot.route` GitHub Copilot: デフォルトの経路 / Default route
- `agents.copilot.model` GitHub Copilot: デフォルトモデル / Default model
- `agents.copilot.effort` GitHub Copilot: デフォルトの推論の強さ / Default effort
- `agents.copilot.start-mode` GitHub Copilot: 開始モード / Start mode
- `agents.copilot.permission-prompts` GitHub Copilot: 権限確認 / Tool permissions
- `agents.copilot.hidden-models` GitHub Copilot: 使わないモデル / Models to exclude
- `agents.copilot.rtk` GitHub Copilot: RTK（トークン節約） / RTK (token savings)

### Pi

- `credentials.pi` Pi · ChatGPT
- `agents.pi.enabled` Pi: このエージェントを使う / Use this agent
- `agents.pi.route` Pi: デフォルトの経路 / Default route

### Cursor

- `credentials.cursor` Cursor
- `agents.cursor.enabled` Cursor: このエージェントを使う / Use this agent
- `agents.cursor.route` Cursor: デフォルトの経路 / Default route
- `agents.cursor.model` Cursor: デフォルトモデル / Default model
- `agents.cursor.start-mode` Cursor: 開始モード / Start mode
- `agents.cursor.permission-prompts` Cursor: 権限確認 / Tool permissions
- `agents.cursor.hidden-models` Cursor: 使わないモデル / Models to exclude

### Grok Build

- `credentials.grok` Grok Build
- `agents.grok.enabled` Grok Build: このエージェントを使う / Use this agent
- `agents.grok.route` Grok Build: デフォルトの経路 / Default route
- `agents.grok.install` Grok Build: CLI のインストール / Install the CLI
- `agents.grok.model` Grok Build: デフォルトモデル / Default model
- `agents.grok.start-mode` Grok Build: 開始モード / Start mode
- `agents.grok.hidden-models` Grok Build: 使わないモデル / Models to exclude
- `agents.grok.rtk` Grok Build: RTK（トークン節約） / RTK (token savings)

### Kiro

- `credentials.kiro` Kiro
- `agents.kiro.enabled` Kiro: このエージェントを使う / Use this agent
- `agents.kiro.route` Kiro: デフォルトの経路 / Default route
- `agents.kiro.install` Kiro: CLI のインストール / Install the CLI
- `agents.kiro.model` Kiro: デフォルトモデル / Default model
- `agents.kiro.start-mode` Kiro: 開始モード / Start mode
- `agents.kiro.permission-prompts` Kiro: 権限確認 / Tool permissions
- `agents.kiro.hidden-models` Kiro: 使わないモデル / Models to exclude

### Muse Code

- `credentials.muse` Muse Code
- `agents.muse.enabled` Muse Code: このエージェントを使う / Use this agent
- `agents.muse.route` Muse Code: デフォルトの経路 / Default route
- `agents.muse.install` Muse Code: CLI のインストール / Install the CLI
- `agents.muse.model` Muse Code: デフォルトモデル / Default model
- `agents.muse.effort` Muse Code: デフォルトの推論の強さ / Default effort
- `agents.muse.hidden-models` Muse Code: 使わないモデル / Models to exclude
- `agents.muse.contributor` Muse Code: contributor モード / Contributor mode

### llama.cpp

- `credentials.lcpp` llama.cpp
- `agents.lcpp.enabled` llama.cpp: llama.cpp を使う / Use llama.cpp
- `agents.lcpp.route` llama.cpp: デフォルトの経路 / Default route
- `agents.lcpp.model` llama.cpp: デフォルトモデル / Default model
- `agents.lcpp.permission-prompts` llama.cpp: 権限確認 / Tool permissions
- `agents.lcpp.hidden-models` llama.cpp: 使わないモデル / Models to exclude

### Anthropic API キー / Anthropic API key

- `credentials.anthropic` Anthropic API キー / Anthropic API key

### OpenAI API キー / OpenAI API key

- `credentials.openai` OpenAI API キー / OpenAI API key

### Gemini API キー / Gemini API key

- `credentials.google` Gemini API キー / Gemini API key

### Amazon Bedrock

- `credentials.amazon-bedrock` Amazon Bedrock

### このデプロイメントのエンジン / This deployment's engine

- `credentials.af-engine` このデプロイメントのエンジン / This deployment's engine

### 接続を追加 / Add a connection

- `addconnection.page` 接続を追加 / Add a connection

### GitHub

- `git.github` GitHub

### Bitbucket

- `git.bitbucket` Bitbucket

### GitLab / Gitea / Forgejo

- `git.forge` GitLab / Gitea / Forgejo

### Subversion

- `git.svn` Subversion

### デフォルトのコミット identity / Default commit identity

- `git.identity` デフォルトのコミット identity（すべての Git） / Default commit identity (all Git)

### Slack

- `chat.slack` Slack
- `chat.slack.threads` Slack: セッション毎にスレッド分割 / Thread per session
- `chat.slack.member-id` Slack: 自分の Slack メンバー ID / Your Slack member ID
- `chat.slack.receive` Slack: 返信で操縦（双方向） / Reply to steer (two-way)
- `chat.slack.mirror` Slack: 入力もスレッドへ写す / Mirror your input to the thread
- `chat.slack.event.answer-ready` Slack: 回答あり（入力待ち） / Answer ready (awaiting input)
- `chat.slack.event.question` Slack: 質問・計画承認 / Questions & plan approvals
- `chat.slack.event.permission-request` Slack: 許可リクエスト / Permission requests
- `chat.slack.event.exit` Slack: 異常終了 / Abnormal exits
- `chat.slack.event.session-report` Slack: 完了報告 / Session reports
- `chat.slack.full-text` Slack: 全文モード（応答本文をチャットに載せる） / Full-text mode (post the answer body to chat)

### Discord

- `chat.discord` Discord
- `chat.discord.threads` Discord: セッション毎にスレッド分割 / Thread per session
- `chat.discord.mention` Discord: メンション先ユーザー ID / User ID to @mention
- `chat.discord.receive` Discord: 返信で操縦（双方向） / Reply to steer (two-way)
- `chat.discord.mirror` Discord: 入力もスレッドへ写す / Mirror your input to the thread
- `chat.discord.event.answer-ready` Discord: 回答あり（入力待ち） / Answer ready (awaiting input)
- `chat.discord.event.question` Discord: 質問・計画承認 / Questions & plan approvals
- `chat.discord.event.permission-request` Discord: 許可リクエスト / Permission requests
- `chat.discord.event.exit` Discord: 異常終了 / Abnormal exits
- `chat.discord.event.session-report` Discord: 完了報告 / Session reports
- `chat.discord.full-text` Discord: 全文モード（応答本文をチャットに載せる） / Full-text mode (post the answer body to chat)

### Microsoft Teams

- `chat.teams` Microsoft Teams

### Jira / Confluence

- `tracker.jira` Jira

### PagerDuty

- `ops.pagerduty` PagerDuty
- `ops.pagerduty.eu` PagerDuty: EU リージョン / EU region

### Grafana

- `ops.grafana` Grafana

### Zabbix

- `ops.zabbix` Zabbix

### Amazon CloudWatch

- `ops.cloudwatch` Amazon CloudWatch

### Agent Toolkit for AWS

- `ops.aws` Agent Toolkit for AWS
- `ops.aws.write` Agent Toolkit for AWS: 書き込みツール / Write tools

### AWS プロファイル / AWS profiles

- `ssm.profiles` プロファイル（共通設定） / Profiles (shared settings)
- `ssm.runs` 最近の実行 / Recent runs

### SSM ホスト / SSM hosts

- `ssm.hosts` SSM ホスト（個別） / SSM hosts (per instance)
- `ssm.host-color` SSM ホスト（個別） / SSM hosts (per instance): 端末の色 / Terminal color

### Google Cloud

- `gcp.profiles` プロファイル / Profiles
- `gcp.runs` 最近の実行 / Recent runs

### MCP サーバー / MCP servers

- `mcp.servers` MCP サーバー / MCP servers
- `mcp.catalog` MCP カタログ / MCP catalog

### MCP トークン / MCP tokens

- `tokens.issue` トークンを発行 / Issue token
- `tokens.list` 発行済みのトークン / Issued tokens

### 接続済みアプリ / Connected apps

- `tokens.apps` 接続済みアプリ / Connected apps

### Workspace SSH

- `ssh.devices` SSH 接続用の端末 / SSH devices
- `ssh.workspace` SSH とワークスペース / SSH and your Workspace
- `ssh.install` ヘルパーのインストール / Install the helper

### マシン / Machine

- `machine.boost` 次回起動のマシンサイズ / Machine size for the next start
- `machine.home` home の内訳 / Where home went
- `machine.trash` Agent Fleet が使っているディスク / Disk used by Agent Fleet
- `machine.old-folders` ~/.af-work の古いフォルダ / Old folders in ~/.af-work
- `machine.tool-caches` ツールのキャッシュ / Tool caches
- `machine.go-cache` ホームの空きが少なくなったら Go ビルドキャッシュを整理する / Trim the Go build cache when home runs low
- `machine.leftovers` 使われなくなったファイル / Leftover files

### ツールチェーン / Toolchains

- `env.update` Agent Fleet の更新 / Agent Fleet updates
- `env.tool-versions` ツールのバージョン / Tool versions
- `env.time-zone` タイムゾーン (TZ) / Timezone (TZ)
- `env.go` Go (GOROOT)
- `env.rust` Rust
- `env.java` Java (JAVA_HOME)
- `env.node` Node.js
- `env.installed` インストール済みのバージョン / Installed versions
- `env.start-at-sign-in` サインインしたとき、ワークスペースを自動で起動する / Start my workspace automatically when I sign in
- `env.image-refresh` 使われていないとき、新しいイメージへ自動で再起動する / Restart automatically onto a new image when idle
- `env.agent-update` 起動時にエージェント CLI と rtk を最新へ更新する / Update the agent CLIs and rtk to the latest on start

### データベース / Databases

- `database.engines` データベース / Databases
- `database.autostart` ワークスペース起動時に開始 / Start with the workspace

### プレビュー用サブドメイン / Preview subdomains

- `preview.ports` 公開するポート / Exposed ports
- `preview.fixed-url` URL を固定する / Keep the URL stable
- `preview.tenant` 同じテナントのメンバーに見せる / Show it to your tenant
- `preview.public` サインインなしで公開する / Open without signing in
- `preview.cross-origin` ポート間の呼び出しを許可する / Allow calls between ports
- `preview.reissue` URL の再発行 / Re-issue the URL
- `preview.dev-idp` 開発用 OIDC IdP（Google ログインの代役） / Development OIDC IdP (stands in for Google sign-in)
- `preview.personas` テスト用ペルソナ / Test personas

### 内部リポジトリ / Internal repos

- `internalrepos.list` 内部 Git / Internal Git

### 書き出し / 取り込み / Export / import

- `backup.export` 書き出す / Export
- `backup.copies` 自動コピー / Automatic copies
- `backup.import` 取り込む / Import

### 危険な操作 / Danger zone

- `danger.recreate` ワークスペースを作り直す / Recreate the workspace
- `danger.clean-home` ホームをクリーンアップする / Clean home

### エージェント使用量 / Agent usage

- `usage.page` エージェント使用量 / Agent usage

### サブスク使用量 / Subscription usage

- `subscription.history` サブスクリプションの利用枠 / Subscription limits
- `subscription.nickname` このアカウントの呼び名 / Nickname for this account

### クラウド費用 / Cloud cost

- `cost.page` クラウド費用 / Cloud cost

### 稼働時間 / Running time

- `uptime.page` 稼働時間 / Running time

### MCP 呼び出し数 / MCP call counts

- `mcpcalls.page` MCP 呼び出し数 / MCP call counts

## Tenant settings (tenant and deployment administrators)

### 上限・自動停止 / Limits & idle

- `tenant.limits.workspaces` 上限 / Limits: 最大ワークスペース数 / Max workspaces (deployment administrators only)
- `tenant.limits.sessions` 上限 / Limits: 最大セッション数 / Max sessions (deployment administrators only)
- `tenant.limits.repositories` 上限 / Limits: 最大内部リポジトリ数 / Max internal repositories (deployment administrators only)
- `tenant.limits.lfs` 上限 / Limits: 最大 LFS 容量 / Max LFS size (deployment administrators only)
- `tenant.limits.workspace-memory` 上限 / Limits: ワークスペースごとのメモリ上限 / Per-workspace memory cap (deployment administrators only)
- `tenant.limits.token-days` 上限 / Limits: PAT の最長有効期間 / Max PAT lifetime (deployment administrators only)
- `tenant.limits.memo-runs` 自動実行 / Auto-run: メンバーごとの自動実行上限（デフォルト値） / Default open auto-runs per member (deployment administrators only)
- `tenant.limits.session-halt` アイドル自動停止 / Idle auto-stop: セッション停止まで / Session halt after (deployment administrators only)
- `tenant.limits.decision-halt` アイドル自動停止 / Idle auto-stop: 判断待ちでの停止まで / Halt when awaiting a decision (deployment administrators only)
- `tenant.limits.background-hold` アイドル自動停止 / Idle auto-stop: バックグラウンド作業で保持する上限 / Max hold by background work (deployment administrators only)
- `tenant.limits.workspace-stop` アイドル自動停止 / Idle auto-stop: ワークスペース停止まで / Workspace stop after (deployment administrators only)
- `tenant.limits.image-refresh` アイドル自動停止 / Idle auto-stop: イメージ自動更新までの静止時間 / Quiet time before an automatic image refresh (deployment administrators only)
- `tenant.limits.home-hibernate` 使われない home の退避 / Hibernate unused homes: 退避するまで / Hibernate after (deployment administrators only)
- `tenant.limits.home-backup` home の予備を取る / Keep a spare copy of each home: 取る間隔 / Copy every (deployment administrators only)
- `tenant.limits.terminal-log` ターミナルログの保存 / Terminal-log retention: 保持期間 / Retention (deployment administrators only)
- `tenant.limits.sign-in-start` サインイン時の自動起動 / Start at sign-in: メンバーがサインインしたとき、停止中のワークスペースを自動で起動する / Start a member’s stopped workspace when they sign in (deployment administrators only)
- `tenant.limits.agent-update` エージェント CLI の更新 / Agent CLI updates: メンバーがエージェント CLI と rtk を自分で最新へ更新するのを許可 / Allow members to update the agent CLIs and rtk themselves (deployment administrators only)
- `tenant.limits.engine-ingest` 推論エンジンのモデル取り込み / Inference engine model ingest: このテナントの管理者がモデルを取り込むのを許可 / Allow this tenant's administrators to take models in (deployment administrators only)
- `tenant.limits.engine-chat` 推論エンジンの利用可否 / Inference engine use: セルフホストのチャットエンジン（llm）の利用を許可 / Allow using the self-hosted chat engine (llm) (deployment administrators only)
- `tenant.limits.engine-image` 推論エンジンの利用可否 / Inference engine use: セルフホストの画像生成エンジン（image）の利用を許可 / Allow using the self-hosted image engine (image) (deployment administrators only)
- `tenant.limits.machine` デフォルトのマシン種別 / Default machine
- `tenant.limits.boost` ブースト / Boost: メンバーのブーストを許可する / Allow members to boost
- `tenant.limits.boost-size` ブースト / Boost: ブーストで届く最大のサイズ / Highest size a boost may reach
- `tenant.limits.boost-hours` ブースト / Boost: メンバーごとの月間の枠（ブーストして実際に稼働した時間、0 = 枠なし） / Monthly budget per member (boosted running hours, 0 = none)
- `tenant.limits.push-text` プッシュ通知 / Push notifications: プッシュ通知に質問の文面を含める / Include the question text in push notifications
- `tenant.limits.delete` テナントを削除 / Delete tenant (deployment administrators only)

### 利用枠ボード / Limit board

- `tenant.limit-board.use` 利用枠ボード / Limit board: このテナントで利用枠ボードを使う / Use the limit board in this tenant

### サインイン方法 / Sign-in methods

- `tenant.signin.methods` このテナントで使えるサインイン方法 / Sign-in methods this tenant can use
- `tenant.signin.accept` このテナントで使えるサインイン方法 / Sign-in methods this tenant can use: 受け入れる / Accept
- `tenant.signin.show` このテナントで使えるサインイン方法 / Sign-in methods this tenant can use: ボタンに出す / Show button
- `tenant.signin.approve` このテナントで使えるサインイン方法 / Sign-in methods this tenant can use: 承認して有効化 / Approve and activate (deployment administrators only)

### サインイン規則 / Sign-in rules

- `tenant.rules.auto-join` サインイン規則 / Sign-in rules: 自動参加ドメイン / Auto-join domains
- `tenant.rules.invite` サインイン規則 / Sign-in rules: 招待できるドメイン / Invite domains

### 接続元の制限 / Allowed networks

- `tenant.network.addresses` 接続元ネットワーク / Source networks: 許可するネットワーク / Allowed networks
- `tenant.network.mcp-oauth` MCP OAuth: MCP OAuth によるアプリの接続を許可する / Allow apps to connect through MCP OAuth
- `tenant.network.ssh` Workspace SSH: メンバーが SSH で自分の Workspace に接続することを許可する / Allow members to connect to their own Workspace over SSH

### 連携アプリの OAuth / Integration OAuth apps

- `tenant.git-oauth.github` GitHub
- `tenant.git-oauth.bitbucket` Bitbucket
- `tenant.git-oauth.jira` Jira
- `tenant.git-oauth.teams` Microsoft Teams

### メンバー / Members

- `tenant.members.add` メンバー追加 / Add member
- `tenant.members.add-role` メンバー追加 / Add member: 追加するメンバーの権限 / Role of the new member (deployment administrators only)
- `tenant.members.size` サイズと上限 / Size and limits
- `tenant.members.engine-access` 推論エンジンを使えるメンバー / Who may use the inference engines
- `tenant.members.role` 権限 / Permissions (deployment administrators only)
- `tenant.members.stop` ワークスペースを強制停止 / Force-stop the workspace
- `tenant.members.git-token` git トークンを再発行 / Rotate git token
- `tenant.members.clean-home` ホームのクリーンアップ / Clean home
- `tenant.members.delete-backups` home のバックアップを削除 / Delete home backups
- `tenant.members.remove` メンバーを外す / Remove member
- `tenant.members.destroy` ワークスペースを破棄 / Destroy workspace
- `tenant.members.delete-record` メンバーを完全に削除 / Delete this member

### 推論エンジンの利用者 / Engine access

- `tenant.engine-access.llm` 推論エンジンを使えるメンバー / Who may use the inference engines: チャット（llm） / Chat (llm)
- `tenant.engine-access.image` 推論エンジンを使えるメンバー / Who may use the inference engines: 画像生成（image） / Image generation (image)
- `tenant.engine-access.members` 推論エンジンを使えるメンバー / Who may use the inference engines: メンバー / Members

### モデルの利用 / Model access

- `tenant.model-access.cap` デプロイメント管理者からこのテナントへの制限 / Deployment admin's restriction on this tenant (deployment administrators only)
- `tenant.model-access.rule` このテナントの制限 / This tenant's restriction
- `tenant.model-access.grant` このテナントへの許可と月の枠 / Grant to this tenant and monthly pool (deployment administrators only)
- `tenant.model-access.who` 提供モデルと予算 ― デプロイメントが料金を払う Amazon Bedrock / Provided models and budgets: Amazon Bedrock paid by the deployment: 使えるメンバー / Who may use them
- `tenant.model-access.budgets` 提供モデルと予算 ― デプロイメントが料金を払う Amazon Bedrock / Provided models and budgets: Amazon Bedrock paid by the deployment: メンバーごとの許可と予算 / Each member's grant and budget

### セッション / Sessions

- `tenant.sessions.page` セッション / Sessions

### 稼働時間 / Running time

- `tenant.usage.page` 稼働時間 / Running time

### クラウド費用 / Cloud cost

- `tenant.cost.page` クラウド費用 / Cloud cost

### MCP 呼び出し数 / MCP call counts

- `tenant.mcp-calls.page` MCP 呼び出し数 / MCP call counts

### 監査 / Audit

- `tenant.audit.page` 監査 / Audit

### MCP 配布 / MCP distribution

- `tenant.mcp.catalog-policy` MCP カタログ / MCP catalog
- `tenant.mcp.featured` おすすめの MCP サーバー / Featured MCP servers
- `tenant.mcp.featured-auto` おすすめの MCP サーバー / Featured MCP servers: 新しい公開を自動で適用する / Apply newer publications automatically
- `tenant.mcp.servers` 配布中の MCP サーバー / Distributed MCP servers

### ブランチ命名ルール / Branch naming rules

- `tenant.branch-rules.rules` ブランチ命名ルール / Branch naming rules

### メンバーのデフォルト / Member defaults

- `tenant.member-defaults.agent` 新しいメンバーに案内するエージェント / Agent to point new members at: デフォルトのエージェント / Default agent
- `tenant.member-defaults.model` 起動のデフォルト値 / Launch defaults: モデル / Model
- `tenant.member-defaults.driver` 起動のデフォルト値 / Launch defaults: 実行方式 / Execution method
- `tenant.member-defaults.permission` 起動のデフォルト値 / Launch defaults: 権限の確認 / Permission prompts
- `tenant.member-defaults.budget` 起動のデフォルト値 / Launch defaults: 予算（USD、0 = なし） / Budget (USD, 0 = none)
- `tenant.member-defaults.repositories` チームのリポジトリ / Team repositories
- `tenant.member-defaults.ops-grafana_url` 運用ツールの設定 / Operations settings: Grafana の URL / Grafana URL
- `tenant.member-defaults.ops-aws_sso_start_url` 運用ツールの設定 / Operations settings: AWS SSO の開始 URL / AWS SSO start URL
- `tenant.member-defaults.ops-aws_account_id` 運用ツールの設定 / Operations settings: AWS アカウント ID / AWS account ID
- `tenant.member-defaults.ops-aws_role_name` 運用ツールの設定 / Operations settings: AWS ロール名 / AWS role name

### 外部からのメモリ利用 / External memory access

- `tenant.external-memory.use` Agent Fleet の外からのメモリ利用 / Memory from outside Agent Fleet

### ウォッチのソース / Watch sources

- `tenant.watch-sources.use` MCP サーバーをウォッチのソースにする / MCP servers as watch sources

### アシスタントのソース / Assistant sources

- `tenant.assistant-sources.use` MCP サーバーをアシスタントのソースにする / MCP servers as sources of the Assistant

### メモの自動実行 / Memo auto-run

- `tenant.memo-queues.use` メモの自動実行 / Memo auto-run

### 推論エンジンのモデル / Inference engine models

- `tenant.engines.page` 推論エンジンのモデル / Inference engine models

## Admin (deployment administrators only)

### テナント一覧 / Tenants

- `deployment.tenants.add` 新規テナント / New tenant

### サインイン方法の登録簿 / Sign-in method register

- `deployment.register.methods` テナント定義のサインイン方法 / Tenant-defined sign-in methods

### 通信 / Egress

- `deployment.egress.mode` 通信 / Egress: モード / Mode
- `deployment.egress.proposed` 提案中（要承認） / Proposed (needs approval)
- `deployment.egress.suggested` 有効なエージェントに必要なホスト / Suggested for the enabled agents
- `deployment.egress.allowlist` 許可リスト（追加分） / Allowlist (added)

### MCP ログイン許可ホスト / MCP sign-in hosts

- `deployment.mcp-trusted.hosts` 信頼する MCP クライアントのホスト / Trusted MCP client hosts: ホストまたは URL プレフィックス（1 行に 1 つ） / Hosts or URL prefixes (one per line)

### 読み上げ / Read aloud

- `deployment.tts.engine` VOICEVOX エンジン（ずんだもん） / VOICEVOX engine (Zundamon)
- `deployment.tts.dictionary` テナント共通の読み仮名辞書 / Tenant-wide reading dictionary

### 見た目 / Appearance

- `deployment.brand.color` このデプロイメントの色と名前 / This deployment's colour and name: 色 / Colour
- `deployment.brand.label` このデプロイメントの色と名前 / This deployment's colour and name: ラベル / Label

### 開発用ログイン / Dev sign-in

- `deployment.dev-idp.serve` 開発用 OIDC IdP を提供する / Serve the development OIDC IdP

### 新リリースの通知 / New releases

- `deployment.release-notice.tell` 新しいリリースが出たらデプロイメント管理者に知らせる / Tell deployment administrators when a newer release is out

### モデルの利用 / Model access

- `deployment.model-access.rule` 全テナント共通の制限 / Restriction for all tenants
- `deployment.model-access.source` 接続元（Amazon Bedrock を呼ぶ IAM ロール） / Source (the IAM role that calls Amazon Bedrock)

### 推論エンジン / Inference engines

- `deployment.engines.lan` LAN の ComfyUI（画像エンジン） / LAN ComfyUI (image engine)
- `deployment.engines.mode` エンジンの動かし方（オン・オフ・オンデマンド） / Engine on, off or on demand
- `deployment.engines.idle` 推論エンジン / Inference engines: 自動停止まで / Stop after
- `deployment.engines.class` インスタンスのクラス / Instance class
- `deployment.engines.spot` 中断を許容する（Spot インスタンスの調達を許可する） / Accept interruption (this role may buy Spot instances)
- `deployment.engines.negative` 推論エンジン / Inference engines: 全画像から除外する語 / excluded from every image
- `deployment.engines.borrowing-token` 借用トークンを発行して見せる / Issue a borrowing token and show it

### API トークン / API tokens

- `deployment.engine-tokens.huggingface` Hugging Face のトークン / Hugging Face token
- `deployment.engine-tokens.civitai` Civitai のトークン / Civitai token
- `deployment.engine-tokens.civitai-red` Civitai Red（NSFW の姉妹ドメイン） / Civitai Red (the NSFW sister domain): モデル検索に Civitai Red のタブを出す / Offer the Civitai Red tab in the model search

### スロット / Slots

- `deployment.pool.slots` スロット / Slots

### セッション / Sessions

- `deployment.sessions.page` セッション / Sessions

### 稼働時間 / Running time

- `deployment.usage.page` 稼働時間 / Running time

### クラウド費用 / Cloud cost

- `deployment.cost.page` クラウド費用 / Cloud cost

### 監査 / Audit

- `deployment.audit.page` 監査 / Audit

### MCP 配布 / MCP

- `deployment.mcp.page` MCP 配布 / MCP
