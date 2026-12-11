# 140. Grok Build CLI（`kind=grok`）Track 0

- 状態: **Track 0 実施済み**（2026-12-10〜11、Grok Build unified 2.0.15、Linux amd64）。Terminal (CLI) と ACP の両方で実アカウントの応答を確認した。
- 対象: [#6110](https://github.com/k-k1/agent-fleet/issues/6110)、[ADR 0023](../decisions/0023-cursor-agent-kind.md)、[Cursor の Track 0](40-cursor-agent-kind.md)、[エージェント種別の追加 §20.1](../build/20-add-an-agent.md#201-decide-three-things-first)。
- ADR への提案: Terminal (CLI) と Managed を v1 から採用する。両経路で実アカウントのターンが通り、別プロセスで履歴を復元した。ACP は再開したターンで文脈も復元した。Managed は ACP の払い出し ID、Terminal は CLI の ID を捕捉する方法を優先する。Managed は ACP のターン境界、Terminal はフックを使う案。フックが出す JSONL は転写に使えるが、確認した行にはターン終了マーカーが無い。

## 測定条件

`D="$AF_WORK_DIR/grok-track-0"`。以下の `"$D/isolated"` は実行時の環境を作り直すラッパー。HOME、GROK_HOME、XDG の config/cache/data/state/runtime、CURSOR_CONFIG_DIR と TMPDIR をすべて `$D/home` 以下に向け、PATH は隔離ホームの `.local/bin` とシステムの bin のみ。必要な場合は HTTP(S) プロキシ設定だけを継承する。CLI の標準出力と RPC の抜粋では、隔離パスを `$D` と表記する。

`$D/work` は測定専用 Git リポジトリ、`$D/untrusted` と `$D/fixture-work` は空の測定用ディレクトリ。成功系の一部は実 CLI をローカルの OpenAI 互換 HTTP サーバーに向けた。固定文字列 `FIXTURE-PONG`、入力 12／出力 3 トークンの SSE 応答と `GET /v1/models` を用意し、テスト用の文字列だけをヘッダに使用した。モデル応答・トークン数はフィクスチャの値である。

```toml
[models]
default = "track0-fixture"

[model.track0-fixture]
model = "track0-fixture"
base_url = "http://127.0.0.1:<割り当てたポート>/v1"
api_backend = "chat_completions"
max_retries = 0
```

初回の headless フィクスチャでは同じ設定に `env_key = "TRACK0_FIXTURE_MARKER"` を加え、`/usr/bin/env TRACK0_FIXTURE_MARKER=loopback-fixture` を経由した。ACP の追試では `env_key` 無しでもローカルモデルを開けた。設定は測定後に復元した。

## 1. 配布・バージョン・更新

```sh
uname -sm
curl -fsSL https://x.ai/cli/unified/install.sh -o "$D/installer-primary.sh"
curl -fsSL https://storage.googleapis.com/grok-build-public-artifacts/cli/unified/install.sh -o "$D/installer-fallback.sh"
cmp "$D/installer-primary.sh" "$D/installer-fallback.sh"
"$D/isolated" /bin/bash "$D/installer-primary.sh" 2.0.15
"$D/isolated" grok --no-auto-update --version
sha256sum "$D/home/.grok/downloads/agent-host-2.0.15-linux-x86_64"
readelf -h "$D/home/.grok/downloads/agent-host-2.0.15-linux-x86_64"
```

- `Linux x86_64`。両配布元の `/cli/unified/latest` は HTTP 200 で `2.0.15`、installer は同一。installer は `Installing Grok 2.0.15...` → `Grok 2.0.15 installed.`、終了 0。
- `grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]`。ELF64、AMD x86-64、324,975,224 bytes。
- `find "$D/home/.local/bin" "$D/home/.grok/bin" -type l -printf '%p -> %l\n'` で、`$GROK_HOME/bin/agent-host` が `../downloads/agent-host-2.0.15-linux-x86_64` を指し、同じディレクトリの `grok`、`agent`、`gork` が `agent-host` を指した。`.local/bin` はその 4 本へのリンクと、空いていた名前への `cursor-agent -> agent-host` を作った。初回の展開とキャッシュは `$GROK_HOME/runtime` 以下にも書く。
- `curl -fsSL "$base/agent-host-2.0.15-$platform.sha256"` は、両配布元で以下の同一値を返した。amd64 の実ファイルは `sha256sum` で一致した。arm64 は installer の platform 一覧と配布側のチェックサムを確認した。

| Linux platform | 配布 SHA-256 |
|---|---|
| `linux-x86_64` | `20ffe0ce67642d8e24092ec0e63d7ae0c3108c8aaf804f929066a63f583cf7cf` |
| `linux-aarch64` | `97ab22d444ff3a30ec7ac54dd51b52eb6af8bc86679122c4d670be498efd8eb7` |

- installer は `[cli]` の `channel = "unified"` と `installer = "internal"`、`[cli.channels.unified]` を書いた。ここに `auto_update = false` を追加し、全プローブを実行した。`--no-auto-update` は root の短い help に出ないが、実行時に受理され、`grok update --check --json` は `currentVersion:"2.0.15",latestVersion:"2.0.15",updateAvailable:false` を返した。同梱 user guide の headless 章にも記載がある。[設定リファレンス](https://docs.grok.com/build/settings/reference#session-cli-and-hints)は永続設定 `[cli] auto_update = false` と環境変数 `GROK_DISABLE_AUTOUPDATER` を記載している。
- 自動更新を A/B 測定した。ループバックに `2.0.15` を返す HTTP サーバーを置き、隔離 tmux から `"$D/isolated" /usr/bin/env GROK_CLI_BASE_URL="$base" grok` を 5 秒ずつ起動した。無指定の起動では `GET /latest?nocache` が 1 件。`--no-auto-update` だけを追加した起動と、フラグ無しで `[cli] auto_update = false` だけを入れた起動は、ともに 0 件。対照の `"$D/isolated" /usr/bin/env GROK_CLI_BASE_URL="$base" grok update --check --json` は同じ URL に 1 件、終了 0。
- `"$D/isolated" "$D/usr/local/bin/grok" --no-auto-update --version` と同じリンクからの `--cwd "$D/work" inspect --json` は mode 0555 のバイナリ／bin ディレクトリで成功した。実際の root 所有下へのインストールは未測定。焼き込み時は [Cursor の配備](../../workspace/Dockerfile) と同じく、版付き URL と各アーキテクチャの SHA を固定し、root 所有の `/usr/local/share/grok/versions/<version>/agent-host` を `/usr/local/bin/grok` だけから参照する案。実行時の展開先 `$GROK_HOME` には dev の書き込みが必要。

## 2. tmux の TUI・保存形式・状態

tmux 3.5a、120×30、測定専用の `tmux -f /dev/null -S "$D/tmux.sock"` を使用した。`new-session`／`new-window` に渡したペインコマンドは次の形。unset 以外はラッパーに渡す `env -u CI` を `env CI=true`、`env CI=`、`env CI=false` に置き換えた。

```sh
"$D/isolated" /usr/bin/env -u CI grok --no-auto-update
"$D/isolated" /usr/bin/env -u CI grok --no-auto-update --no-alt-screen
tmux -S "$D/tmux.sock" list-panes -s -F '#{window_name} #{pane_dead} #{alternate_on} #{mouse_any_flag}'
tmux -S "$D/tmux.sock" send-keys -t probe:unset.0 Escape
tmux -S "$D/tmux.sock" send-keys -t probe:unset.0 y
tmux -S "$D/tmux.sock" set-buffer -b track0 'Reply with the word PONG.'
tmux -S "$D/tmux.sock" paste-buffer -d -p -b track0 -t probe:unset.0
tmux -S "$D/tmux.sock" send-keys -t probe:unset.0 Enter
tmux -S "$D/tmux.sock" capture-pane -p -t probe:unset.0
```

| 条件 | 観測 |
|---|---|
| CI unset、`true`、空、`false` | 全ケースで alternate screen=1、mouse=1。サインイン選択 → Esc → ディレクトリの trust（`y`／`n`）→ `y` → 入力欄。貼り付けた文字列が入力欄に表示され、Enter で `Queued 1` に移動した |
| `--no-alt-screen` | alternate screen=0、mouse=1。同じ入力と送信を観測 |
| サインアウトのターン | `Authentication required: your session has expired or your credentials were rejected.` |
| ローカルモデルのターン | `FIXTURE-PONG` が描画され、ストリーム中は `Ctrl+c:cancel`、終了後は `Worked for 4.1s`、モデル名と `15 / 200k` が表示された |

ローカルモデルで、同じ tmux の貼り付け操作を `grok --no-auto-update --no-memory --no-subagents --session-id "$sid"` のペインに送った。投入前にはセッション DB が無く、応答が描画される途中で `$GROK_HOME/agent-host/sessions/$sid/session.sqlite` ができ、ターン終了後も残った。既存のプロセスを開いたまま同じ ID で `grok --resume "$sid"` を起動した場合は `This session is open in another Grok window`。この確認は測定専用ペイン 2 本で実施した。先行ペインを終了させた後、別ソケットで開いた `--resume 09b86a77-7227-4b83-8a77-6b5b6fb6789b` は以前の発言と回答を描画し、同じ ID で次のターンも完了した。

`find "$GROK_HOME" \( -name updates.jsonl -o -name session.sqlite -o -name prompt_history.jsonl \)` では TUI、ACP、headless のすべてで `agent-host/sessions/<id>/session.sqlite` が増え、`sessions/<URL encoded cwd>/prompt_history.jsonl` も存在した。`updates.jsonl` は一件も無かった。TUI の DB を Python の `sqlite3` で読み取り専用に開くと `ItemTable` と `cursorDiskKV` があり、両方とも `key TEXT, value BLOB`。

隔離ユーザーの `config.toml` で `[[hooks.SessionStart]]`、`[[hooks.UserPromptSubmit]]`、`[[hooks.Stop]]`、`[[hooks.Notification]]` に同じ短いコマンドを登録した。入力 JSON からイベント名、ID、転写パスとその存在だけを記録した。

```toml
[[hooks.SessionStart]]
hooks = [{type = "command", command = "/usr/bin/python3 <隔離パス>/hook_fixture.py"}]
```

- `--resume` 後の普通のターンで `SessionStart` → `UserPromptSubmit` → `Stop` が発火し、すべてが同じ `session_id` と実在する `transcript_path` を返した。
- パスは `$GROK_HOME/agent-host/projects/<cwd slug>/agent-transcripts/<id>/<id>.jsonl`。4 行は `{role,message:{content:[{type:"text",text:…}]}}` の user／assistant 2 往復で、`turn_ended` や usage は無かった。新規セッションでは `SessionStart` と `UserPromptSubmit` が CLI 採番の UUID を返す。転写パスは最初の `Stop` で観測した。3 秒遅延させた新規ターンを 100 ms 間隔で観測すると、応答文字列を描画中に JSONL が空の時点と user／assistant の 2 行がある時点の両方があった。描画中に assistant 行が見え、終了マーカーも無いので、末尾の role だけでは idle を判定できない。
- `"$D/isolated" grok --cwd "$D/work" export 09b86a77-7227-4b83-8a77-6b5b6fb6789b "$D/tui-export.md"` は `Conversation exported`、終了 0。Markdown に質問と `FIXTURE-PONG` が含まれた。同じ ID の `grok … usage <id>` は JSON に `session.totalTokens:15` と `turns[0].primaryModelId:"track0-fixture"` を返した。

TUI の状態は `UserPromptSubmit` と終了系フックを候補とし、JSONL は転写として読む。同梱ガイドの `updates.jsonl` は今回の unified が書いた形式とは異なる。停止・失敗・許可待ちの状態遷移は、通常完了と同じ扱いにする前に検証する。[公式のセッション操作](https://docs.grok.com/build/features/sessions)、[公式のフック](https://docs.grok.com/build/features/hooks)。

## 3. ID・ACP の契約

以下の headless コマンドはそれぞれ別プロセス。ローカルモデル設定を有効にして `$D/fixture-work` から実行した。採番時は `-p … --output-format streaming-json` の末尾 `end.sessionId` に UUID が出た。

```sh
sid=8b1d08c5-097c-4125-b3c1-0dda5e9e6911
"$D/isolated" /usr/bin/env TRACK0_FIXTURE_MARKER=loopback-fixture grok --no-auto-update -p 'Reply with the word PONG.' --no-memory --no-subagents --resume "$sid"
"$D/isolated" /usr/bin/env TRACK0_FIXTURE_MARKER=loopback-fixture grok --no-auto-update -p 'Reply with the word PONG.' --no-memory --no-subagents --session-id "$sid"
```

1. 未使用 ID の `--resume` は `No session found with ID: …`、終了 1。
2. 同じ ID の `--session-id` は `FIXTURE-PONG`、終了 0、指定 ID に DB 作成。
3. `--session-id` を再実行すると `Session ID … is already in use.`、終了 1。無効な ID は `Invalid session ID. Must be a valid UUID.`、終了 1。
4. 作成済み ID の `--resume` は `FIXTURE-PONG`、終了 0、同一 DB を更新。Cursor のように `--resume` 一つで新規作成と再開を兼ねる挙動は観測されなかった。

`$D/work` を cwd として `"$D/isolated" grok --no-auto-update agent stdio` を起動し、stdin に 1 行 1 JSON-RPC リクエスト。stdout も 1 行 1 メッセージ。`grok --no-auto-update acp` でも同じ `initialize` が成功した。下の params の `$D` は実際には絶対パス。

| JSON-RPC メソッドと主な params | 観測 |
|---|---|
| `initialize {"protocolVersion":1,"clientCapabilities":{}}` | version 1、`loadSession:true`、`promptCapabilities:{image:true,audio:false,embeddedContext:true}`、`mcpCapabilities:{http:true,sse:true}`、`sessionCapabilities:{list:{},resume:{},close:{}}`。未認証の `authMethods` は `id:"grok.com",name:"Cursor"` |
| `session/new {"cwd":"$D/work","mcpServers":[]}` | 未認証で `-32000 Authentication required`（`no auth method id provided`）。ローカルモデル設定では `sessionId`、`modes`（`default`、`plan`、`ask`）、`models.currentModelId:"track0-fixture"` が返った |
| `session/new` に `mcpServers:[{"name":"track0-stdio","command":"/usr/bin/python3","args":["$D/mcp_fixture.py"],"env":[]}]` | ローカルの MCP サーバーが起動して `initialize`／`tools/list` を処理。ACP に `_x.ai/mcp_initialized` が来た |
| `session/set_mode {"sessionId":"<id>","modeId":"plan"}` | 結果 `{}` と `current_mode_update` の `currentModeId:"plan"`。`default` への戻しも成功 |
| `session/prompt {"sessionId":"<id>","prompt":[{"type":"text","text":"Reply with the word PONG."}]}` | `agent_message_chunk` に `FIXTURE-PONG`。応答 `stopReason:"end_turn"`、`_meta.modelId:"track0-fixture"`、`inputTokens:12`、`outputTokens:3`、`totalTokens:15`。拡張通知 `_x.ai/session_notification` の `turn_completed` にも `usage` |
| `session/request_permission`（サーバー起点） | `params.sessionId`、`toolCall:{toolCallId,kind:"execute",title,rawInput}`、`options:[{optionId,name,kind},…]`。実測 option ID は `always-allow`、`allow-once`、`reject-once`、`reject-always` |
| ストリーム中の `session/cancel {"sessionId":"<id>"}` 通知 | `session/prompt` の結果が `stopReason:"cancelled"`、`cancellationCategory:"MidTurnAbort"` |
| 初回プロセスの stdin を閉じて終了 0、別プロセスで `initialize` と `session/load {"cwd":"$D/work","sessionId":"<id>","mcpServers":[]}` | ユーザーとアシスタントの履歴が `_meta.isReplay:true` で再生され、結果の `_meta["x.ai/resumeQuality"].replay_disposition` は `"full"`。再開後のリクエストに以前のユーザーメッセージが含まれることをフィクスチャ側で確認した。未知 ID では `-32603 Path not found.`（`FS_NOT_FOUND`） |

許可のプローブは `initialize` に `clientInfo:{name:"agent-fleet-track0",version:"0.0.0"}` を含め、`[permission] ask = ["Bash(printf *)"]` のもとでフィクスチャが `Shell` のテスト呼び出しを返した。サーバーの `id:0` に `{"jsonrpc":"2.0","id":0,"result":{"outcome":{"outcome":"selected","optionId":"reject-once"}}}` と返信すると、`tool_call_update` に `status:"failed"` と `_meta.toolNotRun:"rejected"` が出てファイルは作成されなかった。

[共有 ACP driver](../../workspace/agent/internal/agents/acp/driver.go) の初期化・空の `mcpServers` を持つ new/load・ターン境界と互換の形。Managed のモデル／トークン数は `session/prompt` の `_meta` で拾える候補。Terminal は `grok usage <id>` をターン終了後の機械可読な使用量取得に使う案。実況表示の `15 / 200k` は別の経路。

## 4. Headless・ディレクトリの trust

```sh
"$D/isolated" grok --no-auto-update --cwd "$D/untrusted" -p 'Reply with the word PONG.' --output-format "$fmt" </dev/null
```

| `$fmt` | 未認証 stdout／終了 | 正常系 |
|---|---|---|
| `plain` | stdout 空、1 | `FIXTURE-PONG`、0 |
| `json` | `{"type":"error","message":"Not signed in. …"}`、1 | 実モデルで `result`、`stopReason:"end_turn"`、`usage`、`modelUsage`、0（§6） |
| `streaming-json` | 同じ error レコード、1 | `available_commands`、`text`、`usage`、`end`、0。末尾に `stopReason`、`sessionId`、`usage`、`modelUsage` |
| `stream-json` | stdout 空、1 | `system/init`、`user`、`assistant`、`result`、0。`model` と `session_id` は init に出る |
| `streaming-messages-json` | `system/init`（model unknown）、`result/error_during_execution`、1 | `system/init`、`assistant`、`result`、0 |
| `bogus` | stdout 空、引数エラー、2 | — |

未認証の有効な書式は stderr に `Error: Not signed in.`。2 つの JSON ストリーム名は両方有効で、出力スキーマが違う。[Headless リファレンス](https://docs.grok.com/build/cli/headless-scripting)。

未 trust のディレクトリで `-p` を実行しても TUI の trust 質問は出なかった。別の空ディレクトリ `$D/fixture-work` では、ローカルモデルで `--trust` 無しの headless ターンが完了。`-p … --trust` を明示した未認証実行は認証エラーで終了したが、`$GROK_HOME/trusted_folders.toml` に `$D/untrusted` の `trusted = true` を書いた。TUI の trust 操作と headless のフラグは結果に副作用がある。

## 5. 設定・認証・ネットワーク

```sh
cd "$D/work"
"$D/isolated" grok mcp add track0-user -- /bin/false
"$D/isolated" grok mcp add --scope project track0-project -- /bin/false
"$D/isolated" grok mcp list --json
"$D/isolated" grok --cwd "$D/work/child" inspect --json
```

- MCP のユーザー設定先は `$GROK_HOME/config.toml`。プロジェクト設定先は `$D/work/.grok/config.toml`。両方が `[mcp_servers.<name>]` に `command = "/bin/false"`、`args = []`、`enabled = true` を書き、一覧の `scope` は `user`／`project`。フィクスチャの登録は削除した。[MCP 設定](https://docs.grok.com/build/features/mcp-servers)。
- `inspect --json` の `projectInstructions` は、trust 前には `$GROK_HOME/AGENTS.md` のみ。TUI で `y` を押した後はさらにリポジトリルートと cwd の `AGENTS.md` を `scope:"project"` として列挙した。ユーザー共通の指示は `$GROK_HOME/AGENTS.md` が候補。[指示ファイルの探索順](https://docs.grok.com/build/features/project-rules)。
- `"$D/isolated" grok --no-auto-update login --device-auth` はブラウザでの承認案内と `cursor.com` の URL を表示して待機した。同梱ガイドにある短い device code は表示されなかった。測定用 tmux のサインイン選択で `Sign in with Grok` を選んでも `cursor.com` のブラウザ認証に進んだ。承認前の隔離ホームで見えたのは `$GROK_HOME/auth.json.lock`。同梱ガイド `02-authentication.md` は `auth.json`、`mcp_credentials.json`、`auth-xai-subscription-token.json` を mode 0600 のファイルとして記載している。認証 URL の `redirect_uri` は `/loginDeepControl` で、ループバックへのリダイレクトは無かった。利用者の通常ブラウザで承認したところ、CLI は終了 0。D-Bus セッション変数を継承しない隔離環境で `find "$GROK_HOME" -maxdepth 2 -name auth.json -printf '%m %P\n'` は `600 auth.json` を返した。ファイルの内容は開かず、測定後に `"$D/isolated" grok --no-auto-update logout` は `Logged out` と出力し、認証ファイルは 2 byte になった。denylist はファイル単位に絞らず、既定の `.grok` 全体を候補とする。セッション・構成・認証が同じルートにあるため。
- `curl -sS --max-time 8 -o /dev/null -w '%{http_code} %{url_effective}\n' "https://$host/"` で `grok.com` 200、`auth.x.ai` 403、`cli-chat-proxy.grok.com` 404、`api.x.ai` 421、`docs.grok.com` 308。いずれも HTTP 応答で、ルートパスのステータスから認証／推論 API の許可は判断できない。unified 2.0.15 の対話ログインは、上記の通り `cursor.com` にも誘導された。配布で必要だった `x.ai`、照合した `storage.googleapis.com` は installer、latest、両アーキテクチャのチェックサムで HTTP 200。Grok の公開資料では、サインインに `auth.x.ai`、推論に `cli-chat-proxy.grok.com`、直接 API キー経路に `api.x.ai` が挙がっている。[Enterprise の通信要件](https://docs.grok.com/build/enterprise#network-requirements)。

## 6. 実アカウントのターン（2026-12-11）

利用者が通常のブラウザでログインを承認し、同じ隔離ホームにある 2.0.15 で実行した。フィクスチャ用のモデル設定は復元済み。実行時に API キーを渡していない。

### Terminal (CLI)

```sh
sid=20b798cc-c2a5-4546-a869-301f0838acba
tmux -f /dev/null -S "$D/live-tui.sock" new-session -d -s live -x 120 -y 30 -c "$D/work" "$D/isolated grok --no-auto-update --no-memory --no-subagents --session-id $sid"
tmux -S "$D/live-tui.sock" set-buffer -b probe 'Reply with exactly TUI-VERIFIED-451. Do not use tools.'
tmux -S "$D/live-tui.sock" paste-buffer -p -d -b probe -t live:0.0
tmux -S "$D/live-tui.sock" send-keys -t live:0.0 Enter
"$D/isolated" grok --no-auto-update --cwd "$D/work" usage "$sid"
```

ペインに応答 `TUI-VERIFIED-451` と完了表示 `Worked for …` が出た。`usage` は `primaryModelId:"grok-4.7"`、`inputTokens:13447`、`outputTokens:44`、`totalTokens:13491`。ペイン終了後、別ソケットの新規プロセスを同じ cwd と `--resume "$sid"` で起動し、ペインに以前の応答 `TUI-VERIFIED-451` が再表示された。

### Managed の実行経路（ACP）

`$D/work` から `"$D/isolated" grok --no-auto-update agent stdio` を起動し、§3 と同じ JSON-RPC params で `initialize` と `session/new` を送った。後者は ID と `models.currentModelId:"grok-4.7"` を返した。

| プロセス | `session/prompt` のテキスト | 実際の応答とターン結果 |
|---|---|---|
| 初回 | `Remember CINNAMON-MANGO-731. Reply with exactly ACP-VERIFIED-612. Do not use tools.` | `ACP-VERIFIED-612`、`end_turn`、モデル `grok-4.7`、入力 15,041／出力 747／計 15,788 |
| 初回の stdin を閉じて終了 0、別プロセスで `initialize` → 同じ ID の `session/load` | `Reply with exactly the phrase I asked you to remember. Do not use tools.` | ロードの `replay_disposition:"full"` で以前の回答を再生。次のターンで `CINNAMON-MANGO-731`、`end_turn`、同モデル、入力 15,848／出力 55／計 15,903 |

[§20.1](../build/20-add-an-agent.md#201-decide-three-things-first) の実応答の条件は両経路で満たした。

### Headless JSON

```sh
"$D/isolated" grok --no-auto-update --no-memory --no-subagents --cwd "$D/fixture-work" -p 'Reply with exactly HEADLESS-VERIFIED-193. Do not use tools.' --output-format json </dev/null
```

終了 0、`result:"HEADLESS-VERIFIED-193"`、`stopReason:"end_turn"`。JSON は `usage` と `modelUsage["grok-4.7"]` を持ち、後者は `inputTokens:12115`、`outputTokens:44`、`cacheReadInputTokens:1152`。

## ADR 前に残る確認

- Terminal の終了、失敗、キャンセル、許可待ちをフックで区別できるか確認する。SQLite は内部構造への依存を避ける。Terminal の `SessionStart` で ID 捕捉を優先し、事前採番が必要になった場合は `--session-id` の新規作成と `--resume` の再開を区別し、最初のターン前に終了して DB が作成されなかった場合の回復を同時に設計する。
- arm64 の実行と root 所有のイメージの初回起動を確認する。JSONL を記載する同梱ガイドと unified の保存形式の違い、認証時に選ばれるランタイム、ID ロックはバージョンピン更新時の契約測定に含める。
