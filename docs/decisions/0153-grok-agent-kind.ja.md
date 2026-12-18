# 0153. `kind=grok`（Grok Build CLI）を新しいエージェント種別として追加する

[English](0153-grok-agent-kind.md) | 日本語

- 状態: **提案中**（2026-12-19）。Track 0（unified 2.0.15）と pre-ADR チェックリスト（unified 2.0.21、両経路での実 Free プラン grok-4.7 ターン）はどちらも合格。種別の実装はまだ無く、採択後に #6110 の下で着手する。
- Follow-ups: #6110（umbrella＋実装）、#6130（arm64＋root 所有初回起動）、#6569（xAI OAuth ログイン経路、未測定）
- 関連: [0023](0023-cursor-agent-kind.ja.md)（cursor — 最も近い surface・本件のテンプレ）、[0019](0019-copilot-agent-kind.ja.md)（copilot — 共有 ACP driver の最初の種別）、[0015](0015-agent-managed-driver.ja.md)（managed driver 抽象）。

## 背景

Grok Build（xAI の CLI。2026-11-30 に Cursor CLI を吸収）は単一 `agent-host` バイナリで配布され、semver の `unified` チャネルと公開 arch 別チェックサムを持つ。`agent stdio` 上の ACP（stdio 越しの JSON-RPC）、`session_id` と `transcript_path` を渡す config ファイル hooks を備えたフルスクリーン TUI、Terminal セッションごとの可読 JSONL 転写を持ち、現状の認証は cursor.com デバイスフローである。Track 0（[docs/140](../log/140-grok-agent-kind.md)）は 2.0.15 での実ターンを記録し、pre-ADR チェックリスト（[docs/141](../log/141-grok-agent-kind-preadr.md)）は 2.0.21 で全 integration surface（許可順序、セッションロック、hook 帰属、資格情報取扱い、live egress）を再検証した。契約 surface のほぼ全てが `kind=cursor` と異なる（バイナリ配置、版管理、`$GROK_HOME`、認証、ACP 選択肢順序）ため `cursor` の流用は却下し、独自 kind とする。未統合の Cursor プラン利用者は `cursor` チャネルが release を止めるまで `cursor` に残る。

## 決定

1. **独自 kind `grok`、v1 から Terminal（CLI）＋Managed。** ACP 越しのクロスプロセス resume は両版で合格（`loadSession:true`。`session/load` が履歴と文脈を別プロセスへ再生 — docs/141 §3, §10）。TUI は貼付け・逐次入力のどちらでも投入でき、`/quit` で正常停止する（docs/141 §6）。
2. **表示は `cursor` の直後。命名 `Grok`／短縮 `gk`。色は実装時に決定。** 関連する 2 kind が隣り合うよう `SESSION_KINDS` と Console カード順で cursor の次に置く。色は実装時に `scripts/kindcolor` sweep（muse 方式）で決める。teal・グレー系・青・紫・ローズ・橙・緑・黄・orchid は全て使用中のため手選びはしない。
3. **会話 ID は採番（capture）し、押し付け（impose）ない。** Managed は `session/new` 応答から、Terminal は `SessionStart` hook から取得する。押し付け `--session-id` も動くが create/resume 分岐を強いられる（2.0.21 以降 store は起動時に存在し、ID 再利用は `already in use` で失敗 — docs/141 §5）。capture が確実なら不要な bookkeeping のため v1 不採用。capture の確実性は trust 事前固定（決定 4）と hook 帰属の柵（決定 5）が担保する。
4. **Terminal 起動は folder trust を事前固定する。** trust が無いと自前 hooks・project hooks・project MCP・project instructions が全て抑止される。起動前に `[folders."<dir>"] trusted = true` を `trusted_folders.toml` に書き（実測形状 — docs/141 §4）、起動のたび再固定する。
5. **hook 帰属は route marker で柵する。** global hooks は `agent stdio` や `grok -p` でも発火し、独自セッション ID で `AF_SESSION_NAME` を継承する（docs/141 §7）。TUI ペインプログラムにのみ route marker 変数（名前は実装時、例 `AF_GROK_ROUTE=tui`）を設定し、状態書込み hook スクリプトはそれを必須とする。Managed driver と全 headless 起動はこれを除去する。`AF_SESSION_NAME` だけを鍵にすると初ターンで上書きされる。
6. **Terminal 状態は 5 hook 登録から取り、JSONL は表示用。** `UserPromptSubmit` で busy、`Stop`（`reason == "end_turn"` に絞る — 終了時にもう一度 `shutdown` で発火する）、`StopFailure`、`StopCancelled` で settle、`idle_prompt` `Notification` を backstop とし、`promptId` で突き合わせ `subagentType` を除外する（docs/141 §7）。転写 reader は `agent-transcripts/<id>/<id>.jsonl` の行（`<user_query>` 包みの user テキスト、assistant テキストと `tool_use`。`tool_result`・ターン標識・usage 無し）を parse する。ペイン文字列は `PaneModeReader`／`ModalProbe` 専用（実測フッタ。許可ダイアログは `2`／`3`／`4` で回答 — docs/141 §6）。hooks が存在し発火するため `PolledTurnEnd` は立てない。
7. **Managed は共有 ACP driver を再利用し、2 件の改修を先行させる。** driver はセッションごとに `grok --no-auto-update agent --model <id> stdio` を起動する。`DynamicMode:true`（`default`／`plan`／`ask` が `current_mode_update` 付きで往復）、`DynamicModel:false`、effort は v1 未設定（未測定）。Managed 着手前に (a) 単発 Allow 選択を option `kind`（`allow_once`）基準にし、`kind` を持たない種別向けに旧 substring 照合へ fallback する — 素朴な substring Allow は `always-allow` を repo 規模で付与してしまう（docs/141 §2）。(b) `session/prompt` 応答 `_meta` 由来のターン usage コールバックを追加する（モデル・トークン・モデル別 usage が全応答に載る — docs/141 §2）。ロック誤差は `data.code == "held_by_other_process"` 照合＋有界リトライ（Kiro 形）。メッセージ文字列照合はしない。
8. **認証は cursor.com デバイス start→poll、v1 は login-only。** `NO_OPEN_BROWSER=1 grok login --device-auth` が承認 URL を stderr に出して poll する（短 code は出ない — docs/141 §8）。状態は `whoami --format json`（両状態とも構造化 JSON）。`about --format json` が tier を足す。キー登録 UI は作らない。アンビエント `XAI_API_KEY` は既に fallback として働き、cursor.com セッション token は custom endpoint に送出されない（docs/141 §8）ため、保存・注入すべきものが無い。staging HOME は `config.toml`＋`auth.json` の2点だけ昇格する（十分性を実測）。資格情報は mode 0600 `$GROK_HOME/auth.json` にあり、`.grok` の `fsDeny` で隠す。v1 は既定 `$GROK_HOME` のみ対応し、custom path は静的 denylist をすり抜ける（文書化のみ、未解決）。
9. **モデルは live `grok models` カタログ＋明示 default。** 未収録の正規 hosted ID も受理される（`acceptsUnlistedModelIds`）ため起動 default は明示 pin する — default 未設定だと最初の custom `[model.*]` が無言で選ばれる（docs/141 §10）。この経路の Free に named モデル壁は無い（`grok-4.7` ターン成功 — docs/141 §8, §10）。
10. **usage 表示は実測の2 source を使い、プラン残量は見送る。** Managed は prompt 応答 `_meta`（決定 7b）、Terminal は `grok usage <id>`（永続のセッション／ターン別 JSON）。無引数 `usage` は使える残量値を出さない（`Usage limits are managed by your team.`）ため v1 にプランチップ無し。
11. **MCP は config ファイルのみで `${VAR}` 参照。** writer は `[mcp_servers.*]` を `$GROK_HOME/config.toml` に merge する。空 `mcpServers` 配列でも読まれるため wire 経路は使わない（wire は union されて非決定的 — docs/141 §4）。secret は子／ペインのプロセス env に対する `${VAR}` で渡し、リテラルを書かない。子 env は filtered で暗黙継承は無い。
12. **指示と skills は native。** ユーザ指示は `$GROK_HOME/AGENTS.md`（trust 前 `inspect` の候補 — docs/140 §5）。skills は `$GROK_HOME` 下の native `skills/<name>/SKILL.md` 配置（doc 確認済み、実装時に駆動検証）。custom `GROK_HOME` は両方を移動させる（決定 8 参照）。
13. **配備は版 pin バイナリを焼き、`grok` だけを晒す。** unified semver＋両 arch digest を pin する（Dockerfile ARG、`versions.json`、CLI manifest）。配置は root 所有 `/usr/local/share/grok/versions/<version>/agent-host` と単一 `/usr/local/bin/grok` リンク — `agent`・`gork`・`agent-host`・とりわけ `cursor-agent` リンクは張らない。更新抑止は3重（全起動に `--no-auto-update`、`auto_update = false` 再固定、`GROK_DISABLE_AUTOUPDATER=1`）。bake 時に installer の `unpack`＋`warm` を実行する。契約 workflow（`grok-contract.yml`）・release watcher 登録・pin-bump の `resolve_grok` は §20.5 どおり。egress は installer hosts に `x.ai` を追加する。runtime の `cursor.com`＋`api2.cursor.sh` は既許可（live 実測 — docs/141 §9）。初回起動と arm64 は #6130 に残す。
14. **fleet 職掌と重なる Grok 自前機能は使わない**: `-w/--worktree`、`worker`、cloud 送り、Agent ダッシュボード dispatch。rtk は v1 指示ベース（backend 固定。hooks seam は後続）。
15. **`kind=cursor` と共存し、後で退役させる。** 両 kind は runtime を共有しない（home state 分離、PATH 名分離、配備で上流 installer を走らせない）。grok は利用者自身の `~/.cursor/hooks.json` matcher 群も読むが、fleet は cursor 向け hooks を配線しないため fleet 由来の cross-fire は無い。`cursor` 退役はその更新チャネルが release を止めた時点の別決定（#6110 下、本 ADR 外）。

## リスク（受容）

- 週次 release の CLI drift（hooks／JSONL／ACP 契約＋live 契約テストで緩和）。
- cursor.com ログインは過渡的（xAI が短 code や xAI native ログインへ移行しうる）。URL 抽出と xAI 経路（#6569）が hedge。
- hosted カタログと `sessions list` は到達可能な background service に依存し、無いと誤動作する（docs/141 §3, §10）。fleet は default モデルを明示 pin し sid store を自前保持するため、どちらも load-bearing でない。
- linux arm64 と root 所有初回起動は未検証（#6130）。

## 結果

- 記録 [docs/141](../log/141-grok-agent-kind-preadr.md) に pre-ADR 全証拠。#6110 チェックリストは実測で解消。本 ADR 採択後、#6110 の下に実装トラック（agent パッケージ＋read 層、Managed driver＋共有 driver 改修、配備、CP/Console）が続く。
