---
audience: "API の境界に触れる人"
source_of_truth: "コード（本書は地図と普遍設計。個々の要求 / 応答の形は code-as-contract）"
---

# 05. API 境界と中継 — 契約はコードが正

[English](05-api.md) | 日本語

境界は 2 つ: **公開面**（Console ↔ CP）と**内部面**（CP ↔ Workspace Agent）。その周りに
Workspace から CP への呼び出しがある（§5.2）。ルートは CP に約 550 本、Agent に約 320 本あり、
多数のファイルに分かれて登録されている。全一覧は各モジュールの `testdata/routes.golden` で、
`TestRouteTableGolden` が生成し直す。ルートを変えればここに差分が出るので、それがレビューの合図になる。
CP の一覧は環境変数で切り替わる登録（MCP・native の自己更新・エンジンゲートウェイ）を
すべて有効にして採っており、一部の配備にしか無いルートも含む。どの行がそれに当たるかは
`TestRouteTableConditionalRoutesAreKnown` が固定している。全列挙は保守不能なので、本書は
「グループ → 代表パス → 処理する側 → 詳細の所在」の**地図**に徹する。

パス・JSON のキー・エラーコード文字列を変えるのはワイヤの変更。形はルート一覧の隣のゴールデンが
固定している: `testdata/wire.golden`（Console が読む DTO のキー集合）と `testdata/wiremap.golden`
（まだ map を直接返す JSON の書き込み箇所）。

## 5.1 公開面（Console ↔ CP）

L1 ゲート（[07 §7.3](07-security.ja.md)）を通った後に到達する。認可は「自分のリソースのみ」＋
membership 検証（§5.4）。「中継」は CP が呼び出しをそのまま Agent へ転送すること（§5.3）、
「CP」は CP 自身が（多くは DB から）答えることを指す。

| グループ | 代表パス | 処理 | 詳細 |
|---|---|---|---|
| identity / tenant | `GET /api/whoami`・`GET /api/tenants`・`GET /api/version`・`GET/DELETE /api/me/login-methods`・`GET/PATCH /api/me/ui-state`（`?if_absent=1` はまだ無いキーだけを埋める。[ADR 0114](../decisions/0114-member-ui-state-in-the-cp.ja.md)） | CP | [03](03-control-plane.ja.md) |
| events | `GET /api/events`（SSE。下記）| CP | [ADR 0084](../decisions/0084-engine-indicator-and-tenant-gate.ja.md) |
| workspace | `GET /api/workspace`・`POST /api/workspace/{start,stop,recreate,clean-home,attention}`・`GET /api/workspace/{stats,machine}` | CP（Runtime）。`stats` は CP がホストの cgroup を読めない所では Agent に聞く。`machine` は Agent の実測と設定上の宣言を並べて返す | [03](03-control-plane.ja.md) |
| sessions | `GET/POST /api/sessions`・`DELETE /api/sessions/{name}`（ごみ箱へ。`?stop=1` で先に止める。`POST …/stop` はこの旧名）・ライフサイクル `POST …/{halt,recreate,archive,restore,fork,start,lock}`・意味論操作 `POST …/{turn,respond,settings,driver,plan-respond,carried-answer}`・端末操作 `POST …/{input,paste-image}`・`GET …/{status,output,messages,settings,skills,plan-file}`・`POST …/{keep-awake,stop-after-turn,spend-cap}`・`GET …/spend`（予算、#1054）・タイトル／ブランチ／マーク／翻訳／引き継ぎ提案・`GET /api/sessions/archived` | 生成・fork・start・carried-answer は CP のハンドラ（セッション上限と自動起動）を通ってから中継。他は中継。生成の `kind` は完全一致で、空なら claude、未登録（`Codex`・` codex`・`kiro-cli` など）は受け付け可能な kind を並べた `400 bad_kind` で断る（CP も Agent も同じ） | [04](04-agent.ja.md) / [ADR 0101](../decisions/0101-session-delete-via-trash.ja.md) |
| ↳ fork の任意ボディ | `POST …/fork` は `{"at": <anchorId>, "include": bool}` を取ると**発言時点からの分岐**になる（[ADR 0039](../decisions/0039-fork-at-message.ja.md)）。省略時は会話まるごとの分岐で後方互換。**壊れた JSON は `400 bad_request`（黙って全体分岐に倒さない）**。分岐点が使えない＝`400 fork_bad_anchor`、その種別／実行方式に時点指定が無い＝`400 fork_at_unsupported` | CP はボディを素通しで中継 | [04](04-agent.ja.md) |
| 共有と引き継ぎ | `/api/session-shares*`・`/api/shared-sessions*`（messages・marks・proposals）・`/api/session-share-proposals*`・`/api/session-handoff-offers*`・`GET /api/sessions/{name}/handoff-recipients`（`?context=skip` で push 判定を省く）・`GET /api/sessions/{name}/handoff-context`（判定のみ。所有者の Agent から） | CP。ACL は CP の DB にあり、所有者の Agent は CP 自身が読みに行く（§5.2）| [ADR 0050](../decisions/0050-transcript-marks.ja.md) / [ADR 0057](../decisions/0057-member-handoff.ja.md) |
| repos (SCM) | `GET/POST /api/repos`・`POST /api/repos/svn`・取り込みジョブ `GET /api/repo-jobs`・`DELETE /api/repo-jobs/{id}`・取り込み元なしの新規作業コピー `POST /api/repos/init`（`{name}` → `201 {repo}`。mkdir + `git init` だけなので**同期**＝取り込みジョブを経由しない）・`/api/repos/{name}/{status,branches,checkout,fetch,ff,parent-ff,changes,diff,log,graph,show,stage,unstage,discard,commit,identity,prompt-templates,skills,recreate,lock}`・`/api/repos/{name}/{svn-update,svn-cleanup,svn-auth,svn-log,svn-show,svn-changes,svn-diff}`・プロジェクト MCP `/api/repos/{name}/mcp*`・`GET/PUT /api/git/identity` | 中継 | [04](04-agent.ja.md) / [ADR 0059](../decisions/0059-repo-import-jobs.ja.md) |
| スペース | `GET /api/spaces`（`{root, spaces: [{folder, name, dir, createdAt}]}`。新しい順。`root` は `~/spaces` の絶対パス）・`POST /api/spaces`（`{name}` → `201 {space}`。空のスペースを作る）・`PATCH /api/spaces/{folder}`（`{name}` → `200 {space}`。変えるのは表示名だけで、フォルダ名は変わらない。`400 bad_name`（`name` のない本文も）・`404 space_not_found`（シンボリックリンクや、通常ファイルでないマーカーも）・`409 space_changed`（書いている間にスペースが置き換わった）。空の名前も可で、そのときはフォルダ名を表示する）・`DELETE /api/spaces/{folder}`（フォルダをごみ箱へ `<id>.space` として移し、中の停止中のセッションも一緒に移す：shell / ssm はごみ箱へ、AI セッションはアーカイブへ。`200 {deleted, archive}`。`404 space_not_found`・`409 space_sessions_running`（実行中のセッションがある。本文の `error.sessions` にセッション名で挙げる。挙げられないときは付かない）・`403 space_locked_sessions`・`409 delete_in_progress`・`500 space_sessions_trash_failed` / `space_trash_failed` / `space_trash_other_filesystem`。どれも何かを消す前に断る。ただし、あとの手順で失敗したとき、先にごみ箱へ移した shell / ssm はごみ箱に残る。ごみ箱の行を復元するとフォルダが戻り、その名前の場所に何かがあれば `409 space_restore_exists`、フォルダがごみ箱になければ `409 space_restore_missing`）。セッションは `POST /api/sessions` の `space` でスペースに作る：既存は `{"folder": "<f>"}`（無ければ `404 space_not_found`）、新規は `{"name": "…"}`。`dir`・`worktree`・`remote_url` との併用と SSM セッションは `400 bad_space`。別のセッションが起こした作成は、`folder` に `new_subdir` を足せる。親が動くスペースの中にその名前の新しいフォルダを作り、子はそこで作業する（`409 space_subdir_exists` / `space_subdir_not_own`。あとでフォルダがないまま起動すると `409 space_subdir_gone`）。セッション一覧の行は、ディレクトリがスペースのとき `space`（フォルダ名）を、SSM セッションのとき `ssm`（`{target, region?, accountId?, profile?, document?}`。`session.SSMMeta` の秘密でない部分）を持つ。ターミナルのビューはこれでグループ分けする（ADR 0142 決定 10）。停止中のワークスペースのミラーから返す一覧はどちらも持たない。スペースのセッションへの `POST /api/sessions/{name}/paste-image` は、ファイルを `<space>/attachments/` にも元の名前でコピーし、`path` と並べて `spaceCopy`（コピーの場所）を返す。コピーに失敗すると `500 space_copy_failed` で、アップロードも取り消す | 中継。`POST` は `space.create`、`PATCH` は `space.rename`、`DELETE` は `space.delete`（対象はフォルダ名）として監査する | [ADR 0142](../decisions/0142-spaces-start-hub-terminal-view.ja.md) |
| プロジェクト | `GET /api/projects`（`{projects: [{id, name, instructions, repos: [{folder, state}], revision, createdAt, updatedAt, pause?: {at, lifted, stopping, stopped}}]}`。作った順。`state` は `ok`・`missing`・`replaced`・`unconfirmed` のどれかで、起動に使えるのは `ok` だけ。1 回の要求で git に尋ねるのは最大 20 秒で、分からなかったものは `unconfirmed`）・`POST /api/projects/create`（`{name, instructions, repos: [{folder}]}` → `201 {id, revision}`）・`POST /api/projects/update`（同じ本文に `id` と `revision` を足す。全体を置き換えるので、どの項目も必須 → `200 {id, revision}`。プロジェクトがすでに持つ行は、`relink: true` と書かない限り結び付きを保つ）・`POST /api/projects/delete`（`{id, revision}` → `200 {id, revision: 0}`。セッションにも作業コピーにも触らない）・`POST /api/projects/launch`（`POST /api/sessions` の本文の `dir` の代わりに、`project_id` と、一覧にあるフォルダ `project_repo` を渡す。worktree の指定は使える。ほかの場所や起点の指定は拒む。応答はセッション作成と同じ。最初の依頼の前にプロジェクトのブロックが付く。スラッシュコマンドには付かない。`project_files: true` のときはまだ何も送らず、セッションの行に `projectPrompt: {id, waiting}` が載る）・`POST /api/projects/deliver`（`{session, prompt, files?, again?, mayDuplicate?}` → `{session, state, mayDuplicate?, held?}`。保存してあるその最初のプロンプトを、アップロード済みのパスと一緒に 1 回だけ送る。繰り返しの要求には最初の配達の状態を返す。すでに届いたかもしれないものは、`again: true` のときだけもう一度送る。失敗したと分かっている場合を除き、`mayDuplicate: true` も要る。Managed への入力は、停止で捨てられることもランタイムに拒まれることもあるので、ランタイムが受け取ったと分かるまでは `unknown` としてこれに当たる。`held` は、実行中のターンの後ろで待っていることを示す）・`POST /api/projects/pause` と `POST /api/projects/lift`（`{id}` → `200 {id, revision, pause}`。一時停止は、プロジェクトのすべてのセッションとその子を、再開できる形で止める。`stopping` は、まだ動いているものがあるかもしれないことを示し、停止は応答の後も続く。`lifted` は、一時停止中は空。解除しても何も起動しない。`stopped` は一時停止が止めたセッションで、解除後も残る）・`POST /api/projects/resume`（`{session}` → `200 {ok, session}`。拒否は `POST /api/sessions/{name}/start` と同じ。一時停止中のプロジェクトのセッションを起動できる唯一の方法）・`POST /api/projects/take-up`（`{session}` → `200 {ok, session}`。解除のあと、そのセッションのためにまだ止めてあるメッセージと見張りを通し、止まっていれば起動する。待っているものがなければ `409 nothing_held`、一時停止中は `409 project_paused`）。一時停止中は、そのプロジェクトのセッションのほかの起動はすべて `409 project_paused` になる。本人のものではない入力や回答と、そのセッションからほかのセッションへのメッセージや起動も同じ。解除のあと、受け取りを待つ古いメッセージがある間は、メッセージのための `POST /api/sessions/{name}/start`（`peer_from`）は `409 held_back` になり、そのメッセージは後ろに並ぶ。起動の拒否は `409 project_repo_not_listed` / `project_repo_not_usable`・`400 project_kind_refused`（シェルと SSM）。`POST /api/sessions` に `project_id` を渡すと `403 project_launch_only`。配達の拒否は `404 project_prompt_not_found`・`409 project_prompt_sent` / `project_prompt_busy`・`400 project_prompt_bad_file`。`404 project_not_found`・`409 project_changed`（保存されているのは別の revision）・`400 project_bad_name` / `project_bad_instructions` / `project_instructions_too_large` / `project_too_many_repos`・`409 too_many_projects`・`422 project_repo_bad_folder` / `_twice` / `_missing` / `_worktree` / `_no_answer` / `_no_id`（`error.folder` がその行を示す）・`503 projects_busy`（25 秒以内に保存の順番が来なかった。何も保存していない）・`500 projects_unavailable`（保存ファイルを読めない。空とは扱わない） | 中継。書き込みには本人の印（§7.5.1）が付くので、セッションはこのルートを使えない。`project.create` / `.update` / `.delete` として監査する（対象は、Agent の応答にある ID）。起動は `POST /api/sessions` と同じ起動・上限の確認を通り、`session.create` として監査する。配達は `session.project.deliver`、一時停止と解除は `project.pause` / `.lift`、再開は `session.start`、待っていたものの受け取りは `session.project.take_up` | [ADR 0158](../decisions/0158-projects.ja.md) |
| ブランチ命名 | `GET /api/repos/{name}/branch-rule`（効いている規則・`?refresh=1` で Bitbucket を読み直す）・`POST /api/repos/{name}/branch-name`（`{item?, session?, kind?, slug?}` → `{name, name_empty, base, base_branch, kind, provisional, warnings, sources}`）・`POST /api/repos/{name}/branch-name/check`（`{name}` → `{warnings}`、拒否はしない）・`GET/PUT /api/branch-rules/user`（利用者層。ui-prefs とは別のストア）・`POST /api/branch-rules/preview`（`{template, items}` → `{names}`。課題管理の設定のプレビュー用で、利用者層・テナント層・組み込み既定だけで描く）・`GET /api/repos/{name}/gitflow`（「Git Flow を初期化」の初期状態 `{current, prefill, local, origin, native, committed}`）・`POST /api/repos/{name}/gitflow/init`（`{expected, values}` → `{written, created, state}`。`created` は origin にだけある本番／開発ブランチを追跡させて作ったローカルブランチ。キーが `expected` と違えば 409 `gitflow_changed`、400 `branch_missing` / `invalid_value` は `field` 付き、500 `branch_failed` / `write_failed` は `created` と `written` 付き。上流を設定できずに残ったブランチは `untracked`）。`branch-name` は `gitflow` も返す（`suggest` でダイアログを勧める）。非 ASCII の題の英語スラグをブランチ名の AI 補助が作っている間は `provisional` が真になる（あとで聞き直すと得られ、そのとき `sources.slug` は `ai`）。テナント層から来た項目は `sources` で `tenant: <match>` になり、`sources.tenant_fetched_at` はその層を CP が最後に確かめた時刻（CP が落ちていた後は古いことがある。Agent は最後の写しを持ち続ける）。作業項目からの起動は `POST /api/sessions` に `work_item` を載せてセッションの meta に残し、`POST /api/sessions/{name}/suggest-branch` は `kind` と `slug` も返す | 中継 | [ADR 0103](../decisions/0103-branch-naming-rules.ja.md) |
| fs | `GET /api/fs/{tree,search,file,download,changes,linemarks}`・`PUT /api/fs/file`・`POST /api/fs/{upload,mkdir,newfile,rename,resolve,suggest-edit}`・`DELETE /api/fs/delete` | 中継。`PUT /api/fs/file` だけは CP が先に封筒と稼働状態を検査する | [04](04-agent.ja.md) / [ADR 0027](../decisions/0027-markdown-code-editor.ja.md) |
| connections | `GET /api/connections`・ホスト別 git `PUT/DELETE /api/connections/git/{host}`・エージェント CLI のログイン（`/api/connections/{claude,codex,opencode,agy,cursor,kiro,muse}/…`）・ops／チャットブリッジ／SVN／Jira／llama.cpp の資格情報・`GET /api/git-oauth`（自テナントでどの OAuth ボタンを出せるか）| 中継。**ただし** git プロバイダの OAuth（GitHub の device flow、Bitbucket のコードグラントとコールバック）と Jira の OAuth の開始とコールバックは CP 自身が処理する（[ADR 0052](../decisions/0052-tenant-git-oauth.ja.md)）。ログインの start / poll は、状態が Agent プロセスのメモリにしか無いため、Workspace が落ち着くまで `409 workspace_starting` を返す | [08](08-integrations.ja.md) |
| 作業項目 | `GET /api/work-items`・`POST /api/work-items/{refresh,search,detail,comment}`・`/api/work-item-queries*`・`/api/work-item-sessions*` | CP。保存クエリと台帳は CP の行。取得は CP が Agent を呼ぶ（§5.2）。detail と comment は人の押下のときだけ中継 | [ADR 0061](../decisions/0061-work-item-inbox.ja.md) |
| アシスタントの事実 | `GET /api/assistant/facts` | CP。CP の行のうち利用者を待っているもの：完了していないキャッシュ済みの作業項目、失敗・見送り・承認待ちのスケジュール、人の手が要るメッセージキュー（待てば解ける待ちは出さない）。事実は `key` と、今回の発生を表す `version` を持ち、3 つの `sources` は読めなかったもの（`unreadable`・`never_measured`・`stale`・`partial`）を持つ。項目の古い観測が新しい観測を置き換えることはなく、その項目は `stale` の欠けになる。読み取りが書くのは version の台帳だけ。DB だけから読むので、停止中のワークスペースを起動も照会もしない。Console は次の行を通して読む。Agent 側の半分は `GET /assistant/facts`（[04 §4.5](04-agent.ja.md#刷新後のアシスタントが使う事実)） | [ADR 0159](../decisions/0159-assistant-renewal.ja.md) |
| アシスタントのメインの会話 | `POST /api/assistant/main`・`POST /api/assistant/read`・`POST /api/assistant/screen`・`GET /api/assistant/messages/{id}`・`GET`／`POST /api/assistant/voice`・`POST /api/assistant/start`・`POST /api/assistant/answer`・`POST /api/assistant/hide` | `main`：CP が自分の事実を集めて動いている Agent に渡し、Agent が会話と待っているものすべてを返す（[04 §4.5](04-agent.ja.md#メインの会話)）。`workspace` が、何を読めたかを表す：`read`、`stopped`（Agent には尋ねず、起動もしない）、`failed`（ワークスペースやその状態を読めないか、古いイメージなどで使える答えが無かった。渡した事実や情報源が欠けたり変わったりした答えと、Agent の情報源が足りない答えも使わない）。あとの 2 つでは CP の事実だけを返し、メッセージは無い。本文の `{"refresh": id}` は「新しいまとめ」の操作で、1 つの id が書くのは 1 通。`{"refresh": "look"}` は画面が自分で読み直すときのもので、まとめを書かない。`messages/{id}` はメッセージ 1 通で、モデルが書いているまとめの経過を読む。`voice` は、アシスタントがいつ書くか、何を読んでよいか、メンバーに見せた送り先。その `POST`（`seen`・`terms`・`off`・`extracts`・`limit`・`quiet`・`source`、どれも省略可）は署名付き。`hide` は、1 回の出来事に対する「あとで」「不要」「また表示する」（`key`・`version` と、`until`＝`day`・`change`・空）で、署名付き。隠しているものすべてを返す。`terms` は画面に出た最初の案内の版で、送り先を名指ししない案内なら `seen` を付けない。`read`・`messages`・`voice`・`hide` は活動に数えない中継で、ワークスペースが稼働中でなければ 409、無ければ 404 を返す。`start` は、提案されたセッションを始めるメンバーの操作：署名付きで、監査には `session.create` と残す。起動の内容か、ほかに見られる人（リポジトリやワークツリーの共有）が表示と違えば 409 `assistant_start_stale` で断り、ワークスペースは起動しない。`answer` は、セッションの質問の選択肢を押す操作：署名付きで、監査には `session.answer` と残し、質問や回答の文は残さない。その問いが表示どおりに待っていなければ 409 `assistant_answer_stale`、セッションが受け付けなければ `assistant_answer_refused`、ここで先に押されていれば `assistant_answer_given`、ワークスペースが稼働中でなければ `assistant_answer_stopped` で断る | [ADR 0159](../decisions/0159-assistant-renewal.ja.md) |
| 毎日のまとめのための停止中ワークスペースの起動 | `GET`·`POST /api/assistant/wake` | `{available, held, wake, paused}`。`POST` は `wake` と `paused` のどちらか 1 つを取り、`held` になった後は停止中も使える。最初の許可には、最初の案内を表示済みの動いているワークスペースが必要。スケジューラは予約した時刻にワークスペースを起動し、Agent に `{date, version}` を送る（`POST /assistant/summary-run`） | [ADR 0159](../decisions/0159-assistant-renewal.ja.md) |
| chat / assistants | `/api/chat/conversations*`（ストリーミングは SSE、削除ロック `POST …/{id}/lock`）・`POST /api/chat/ask`・`/api/assistants*` | 中継 | [04](04-agent.ja.md) |
| 画像生成 | `GET /api/imagegen/{status,jobs,props,history,knowledge}`・`POST /api/imagegen/{jobs,queue,groups/{id}}`・`DELETE /api/imagegen/jobs/{id}`・`POST/PUT /api/imagegen/knowledge`・スタジオ `/api/imagegen/studios*`（`bind`・`press`・`rewind`・`draft-log`・`persona`。スタジオの `PUT` は `If-Match` を運ぶ）| 中継。すべて素の REST で、投入は即答しペインがポーリングする。Agent のブロッキングな `POST /imagegen/generate` は MCP ツールの入口で、CP にルートは無い | [ADR 0081](../decisions/0081-image-generation-pane.ja.md) / [ADR 0100](../decisions/0100-image-generation-studio.ja.md) |
| エンジン（メンバー）| `GET /api/engines/status` | CP。`engines` イベントストリームの REST フォールバック | [ADR 0084](../decisions/0084-engine-indicator-and-tenant-gate.ja.md) |
| AWS ログイン | `GET /api/aws-login`・`POST /api/aws-login/{id}/{start,cancel}`・`GET /api/aws-login/{id}/attempts/{attempt}`・`GET /api/aws-login/profiles`・`POST /api/aws-login/profiles/{name}/start` とその試行のポーリング | 中継。start と試行のポーリングは接続のログインと同じく `409 workspace_starting` を返しうる | [ADR 0102](../decisions/0102-aws-login-through-the-console.ja.md) |
| env / settings | `POST /api/env/ui-prefs/edit`（`{changes:[{path,was?,now?}]}` → 設定の全体。値が違えば 409 `prefs_conflict` で何も書かない。全体を保存する `PUT /api/env/ui-prefs` には Agent が 410 `reload_required` を返す。編集のルートをまだ持たない Agent には Console がこれで保存するので、中継は残す）・`/api/env/{toolchains,ui-prefs,databases,jdk-install,node-install,tool-versions}`・`GET/PUT /api/env/ws-settings`・`POST /api/env/ws-settings/preview/reissue`・`/api/{claude,codex}/settings`・`GET /api/{claude,codex,copilot,muse}/usage`（agy は `GET /api/connections/agy/usage`）・`/api/agents/rtk`・`GET /api/agents/rtk/gain`・`GET /api/agents/{kind}/models`・`GET /api/agents/kinds`・`/api/user-notes*`・`GET /api/ai-assist/resolution` | `ws-settings` は CP（停止中も編集でき、起動時に適用）。他は中継 | [04](04-agent.ja.md) |
| memo | `GET/POST/PATCH/DELETE /api/memos*`・`/api/memo-categories*`・`POST /api/memos/flush`・`POST /api/memos/paste-image`・`GET /api/memos/images/{file}`・`GET/POST /api/memos/images/gc`・`POST /api/memos/images/hold` | CP。flush と画像添付は Agent へ届く | [03](03-control-plane.ja.md) |
| notifications | `GET /api/notifications`・`POST /api/notifications/{seen,usage-observations}` | CP。Agent の送信箱を CP が吸い上げる（§5.2）| [03](03-control-plane.ja.md) |
| schedules | `GET /api/schedules`・`GET …/{id}/runs`・`PATCH/DELETE …/{id}`・`POST …/{id}/{pause,resume,run-now}`。**Console は一覧と編集だけで、作成は MCP ツール経由** | CP（DB とスケジューラ）| [ADR 0021](../decisions/0021-scheduled-execution.ja.md) |
| 掃除とごみ箱 | `GET /api/sessions/{usage,cleanup}`・ごみ箱 `GET /api/cleanup/archives`・`POST …/archives/{id}/restore`・`DELETE …/archives/{id}`・`DELETE /api/cleanup/archives?older_than_days=N`・`GET /api/cleanup/usage`・`DELETE /api/cleanup/cache/{feature}`・`/api/cleanup/{tool-caches,leftovers}*`・home の内訳 `GET /api/cleanup/home`・`POST /api/cleanup/home/measure`・休眠 worktree の再生成可能なビルド出力の削除 `GET /api/cleanup/worktree-output`・`POST /api/cleanup/worktree-output?worktree=NAME&dry_run=1&dormant_days=N`（監査対象・元に戻せない。規則は `workspace/agent/internal/wtoutput`、#3202）。 削除したディレクトリの中身は、自分で置いた ignore 済みファイル（`.env` のコピーやメモなど）も含めてすべて消える。対象は 4 つの名前だけだが、そのディレクトリは丸ごと消える。監査は実際に削除したときだけ| 中継 | [ADR 0101](../decisions/0101-session-delete-via-trash.ja.md) |
| フリート俯瞰図 | `GET /api/fleet-graph` | 中継 | [ADR 0096](../decisions/0096-fleet-session-graph.ja.md) |
| agent memory | `GET /api/agents/memory/{roots,snapshots,diff,tree,export}`・`POST …/{snapshots,restore,import,import/apply}`・`PUT …/settings` | 中継 | [ADR 0022](../decisions/0022-agent-memory-management.ja.md) |
| MCP レジストリ | `GET/POST /api/mcp-servers`・`PUT/DELETE …/{id}`・`POST …/{test,tenant-refresh}`・`POST …/{id}/enabled`・`PUT …/{id}/secrets` | 中継（実効レジストリは Agent が組む）。テナント配布の定義は admin API の `/api/admin/mcp-servers*` | [ADR 0031](../decisions/0031-mcp-registry.ja.md) |
| 使用量と費用 | `GET /api/usage/series`・`GET /api/usage/me/hourly`・`GET /api/cost/{profile,me}`・自分の MCP ツール呼び出し `GET /api/usage/mcp-calls`（日付と定義ごとの件数、新しい日付から）と `GET /api/usage/mcp-calls/{date}?limit=&before=`（その日のツール・呼び出し元・結果ごとの内訳と、明細の行を、ログに書かれた逆順（最後に書かれた行から）に。`next` が次の古いページの `before`） | 時系列と MCP ツール呼び出しは中継（MCP の画面はワークスペースの持ち主にだけ。CP は保存せず、管理者にも見せない）。時間別の稼働とクラウド費用は CP | [ADR 0029](../decisions/0029-usage-accounting.ja.md) / [ADR 0066](../decisions/0066-uptime-heatmap.ja.md) / [ADR 0048](../decisions/0048-member-cloud-cost.ja.md) / [ADR 0149](../decisions/0149-mcp-call-metering.ja.md) |
| pat | `GET/POST /api/pat`・`DELETE /api/pat/{id}` | CP | [07 §7.6](07-security.ja.md) |
| ssm | `GET/POST/PUT/DELETE /api/ssm/{profiles,hosts}*`・`POST /api/ssm/instances`・`GET /api/sessions/{name}/ssm-login` | プロファイルとホストは CP。インスタンス照会は CP がプロファイルを解決してから中継。ログイン状態は中継 | [08](08-integrations.ja.md) |
| egress（メンバー）| `GET /api/egress/check`・`POST /api/egress/propose` | CP。提案で作られるのは *proposed* の許可リスト項目だけで、承認は super_admin | [07 §7.8](07-security.ja.md) |
| TTS | `POST /api/tts/{synthesize,wake}`・`GET /api/tts/{status,speakers,dict}` | CP（音声エンジンを呼ぶ）| [ADR 0070](../decisions/0070-tts-ondemand-engine.ja.md) |
| internal git | `/api/internal-git/repos*`（管理と読み取り専用の閲覧）・`/git/{slug}/{repo...}`（smart HTTP）・`/git/{slug}/{repo}/info/lfs/*` | CP（**Agent を経由しない**）| [91](91-internal-git.ja.md) |
| admin | テナント（メンバー・上限・ログイン規則・ネットワーク・スロットクラス・サインイン手段・git OAuth アプリ・ブランチ命名ルール: `GET/PUT /api/admin/tenants/{slug}/branch-rules`。一覧全体 `{rules}`、tenant_admin。`rules` が無い・null・後ろに余分なデータ・知らない項目は 400 `invalid_rule` で何も変えないので、全削除は明示の `[]` だけ。400 `invalid_rule` は該当ルールを名指す。メンバーの既定: `GET/PUT /api/admin/tenants/{slug}/member-defaults`。`{agent, launch, repos, ops}`（起動の既定値、「開始」で先頭に出すチームのリポジトリ、秘密ではない運用ツールの設定値）、tenant_admin。PUT で省いた（または null の）グループは保存済みの値を保ち、消すときは `{}`／`[]` を明示する。大文字小文字の違うキーは 400。メンバーの PATCH では null の `launch`／`ops` は何もせず、`{}` で上書きを消す。知らない項目・一覧外のエージェント・秘密を載せられる運用ツールの値は 400 `invalid_defaults`。メンバーは `GET /api/me/ui-state` の `defaults` で読み、CP がメンバー自身の `launch`/`ops` と重ねた結果を `effective` で読む。[ADR 0114](../decisions/0114-member-ui-state-in-the-cp.ja.md) 決定 8）・membership と Workspace（ホームの掃除・破棄・メンバーのホームのバックアップ `GET/DELETE /api/admin/tenants/{slug}/members/{key}/home-backups`）・利用者上限とロール・ホスト・EC2 プール・Workspace サイズ・稼働とクラウド費用・セッション・監査・egress・MCP 配布・ブランディング・TTS・エンジン（`/api/admin/engines*`）| CP、ロールで制限（§5.4）| [03](03-control-plane.ja.md) |
| MCP | `/mcp`（Streamable HTTP JSON-RPC・Bearer PAT・セッションゲートの外）。`AF_MCP_ENABLED=true` のときだけ登録 | CP | [03 §3.5](03-control-plane.ja.md) / [ADR 0006](../decisions/0006-mcp-unified.ja.md) |
| preview | `/preview/{port}/{rest...}`（`/preview/{port}` は末尾 `/` を足す 301）・ホストモード `{slug}-{port}.<AF_PREVIEW_DOMAIN>` と `/preview-auth`・`/preview-open`・`GET /api/preview/shared` | CP → Agent `/proxy/{port}/…` | §5.3 / [ADR 0062](../decisions/0062-preview-subdomain.ja.md) |
| browser | `POST /api/browser/pages`・`GET/DELETE /api/browser/pages/{id}`・`GET /api/browser/attach-targets`・`/api/browser/attachments*`・`GET /ws/browser`・`GET /ws/browser-attachments`。`GET /open/browser-attachment/{id}` は Console のシェルを返す | CP → Agent | §5.3 / [ADR 0018](../decisions/0018-container-browser-pane.ja.md) / [ADR 0038](../decisions/0038-chromium-attach-view.ja.md) |
| dev-idp | `/dev-idp/{.well-known/openid-configuration,jwks,authorize,token,userinfo}`・Console オリジンのみ。既定で有効（super admin が Admin モーダルでオフにでき、`AF_DEV_IDP=0` でオフに固定）。オフの間は全ルートが 404。有効なら、オプトインしていないワークスペースは `authorize` が 400、`token`／`userinfo` が 401。discovery と `jwks` は公開。`authorize` はセッションゲートの内側、`token` はクライアントシークレット、`userinfo` は Bearer | CP（Agent を経由しない） | [ADR 0116](../decisions/0116-dev-oidc-idp.ja.md) |
| terminal | `GET /ws/terminal?session=&tenant=` | CP → Agent `/ws/pty` | §5.3 |
| その他 | `GET /api/drawio/stencils*`（CP 側のキャッシュ。[ADR 0046](../decisions/0046-drawio-viewer.ja.md)）・`GET /api/update/status`・`POST /api/update/apply`（native のみ。[ADR 0025](../decisions/0025-native-auto-update.ja.md)）・ログインと OAuth（`/login`・`/login/{slug}`・`/oauth2/{login,callback,logout,link}`）・`GET /healthz` と `GET /readyz`（[09 §9.9](09-deploy.ja.md)）・`/manifest.webmanifest` と `/brand/*`・`/agent-fleet*`（旧ブックマーク向けにルート直下の同じパスへ 302）・`/`（Console）| CP | [07](07-security.ja.md) |

- **`GET /api/events`** はタブごとに 1 本の SSE で、Console の常設ポーリングを置き換える。4 秒ごとに
  JSON が変わったストリームだけを `data: {"stream": <名前>, "data": <対応する REST の本文>}` で送る（ただし `provided_routes` の data は購読者自身のテナントの `{"rev": <不透明なダイジェスト>}` だけで、そのテナントの管理者にしか送らない。`provided_routes_admin` は全テナントと deployment source にまたがるダイジェストで、super_admin にしか送らない。ダイジェストが変わったら Console は REST のビューを読み直す。[ADR 0129](../decisions/0129-provided-model-routes.ja.md) D3）。
  ストリームは `workspace`・`stats`・`sessions`・`notifications`・`workitems`・`engines`・`provided_routes`・`provided_routes_admin` で、
  20 秒黙るとコメントの ping を送る。このルートを持たない CP は 404 を返し、Console は REST の
  ポーリングに戻る。このストリームはアイドル停止の活動に数えない。
- **長い操作は即答してポーリングする。** Workspace の起動は返った後に状態を見張る。clone と svn
  checkout は取り込みジョブ（`202 {job}`、`GET /api/repo-jobs` でポーリング）。画像生成は投入して
  ペインがキューをポーリングする。汎用のジョブキューは無い。
- **自動起動。** `AF_AUTOSTART` が有効（既定）なら、セッションの生成・fork・start・carried-answer と
  `POST /api/ssm/instances` は停止中の Workspace を先に起動する。これ以外は起こさない:
  端末の接続も、`attention` も、イベントストリームも起こさない。
- **保持ルート**: モデルの応答は ingress の idle timeout（60 秒）より長くかかり得るため、
  `POST /api/chat/conversations/{id}/{compact,plan/refresh}`・`POST /api/chat/ask`・
  `POST /api/fs/suggest-edit` は `Accept: text/event-stream` 付きの要求に 200 で応じ、
  20 秒ごとに `: keepalive` コメントを送り、最後に
  `data: {"status": <ステータス>, "body": <JSON 本文>}` を 1 フレーム返す。ヘッダが無ければ
  素の JSON（MCP の `ask_assistant` ツールはこちら）。CP は flush する stream 中継で通す
  （Agent 側は `httpx.HeldOpen`）。リクエスト本文はストリーム開始の前に（最大 2 MiB、超過は
  最終フレームで 413）読み切る。HTTP/1 サーバはヘッダを書いた時点で未読の本文を捨てるため。
- `GET /api/workspace/stats` は稼働中なら `{running: true, mem_used, mem_max?, cpu_pct?,
  oom_kill_total?, oom_recent?}` を返す。`docker` では CP がホストからコンテナの cgroup を読み、
  それ以外では Agent の `GET /workspace/stats` に聞く。`oom_recent` はどちらの経路でも CP が
  kill カウンタの増加から導く。停止中は `{running: false}` で、停止したコンテナを CP が検査できる
  `docker` でだけ `oom_killed` と `exit_code` が加わる（[ADR 0014](../decisions/0014-agent-exit-recording.ja.md)）。
  セッション単位の終了理由（`exitReason`・`exitCode`・`exitSignal`）は `GET /api/sessions` の各要素に載る。
- `GET /api/sessions` は稼働中は Agent から、停止中は CP が最後に写した一覧から返すので、
  止まったセッションも見えて再開できる。

## 5.2 内部面（CP ↔ Agent）

- **到達性。** Agent は `AGENT_ADDR`（既定 `:7700`）で待ち受ける。`docker` ではそのポートを
  ホストのループバックにだけ publish し、`native` はループバックに bind し、AWS のターゲットは
  セキュリティグループで絞る（[07 §7.2](07-security.ja.md)）。Workspace の中のプロセスも
  ループバックで呼ぶ: af MCP サーバとフックは同じ `AGENT_TOKEN` を使う。
- 全リクエストが per-container の Bearer トークンを運ぶ（CP が起動時に注入）。Agent は `/healthz`
  以外すべてで**定数時間比較**で検証し、合わなければ `401 unauthorized` を返す
  （[07 §7.5](07-security.ja.md)）。
- **パス規約: CP は `/api` を剥がして残りをそのまま転送する**
  （`/api/sessions/x/halt` → `<agent>/sessions/x/halt`）。**CP のルート表は明示的な許可リスト**で、
  CP の中継表（`control-plane/relays_*.go`。包んで登録するものは `routes.go`）に行が無い Agent の
  ルートには Console から届かない。`console/src` に
  書かれた `api/...` のパスを受けられる CP のルートが無ければ `TestConsoleAPIPathsHaveCPRoutes`
  （`control-plane/console_routes_test.go`）が落ちる。`${…}` の段はルートのパラメータに、
  パラメータが無い位置ではどのリテラルの段にも一致する。中継は `.`・`..`・途中の空セグメントを
  含むパスを 400 で断り、Agent のリダイレクトは追わない。付ける `X-AF-Relay: cp` は Agent の
  ログ用のヒントで、Agent はこれで何も判断しない。
- Agent 固有の面は `/ws/pty`・`/ws/browser`・`/ws/browser-attachments`・`/browser/*`・
  `/proxy/{port}/{rest...}`。

Session API は**意味論**操作と**端末**操作を分ける。turn・respond・settings は driver に依らず、
Agent が managed driver の構造化 API か TUI へのキー入力に振り分ける。`/input` はどちらの driver でも
プロンプトを取るが、生の `keys`・`seq` は TUI だけで、`seq` の
テキスト手順（`t`）に改行があれば `400 bad_seq` で断る（TUI が Enter として読みうるため）。`/output` は転写を持つ種別が要り、PTY ソケットは
pane を持つセッションにしか無い。`/driver` は 1 つの会話を停止→再開で別の実行方式へ移す。移し先の
方式が無い種別は `400 driver_unsupported`、ターンの途中は `409 busy_switch` で断る。codex を managed から
Terminal へ移せるのは停止後だけで（`409 codex_stop_first`）、共有 app-server がまだ読み込んでいる codex の
スレッドを Terminal で起動する要求は、`/driver` でも `/start` でも `409 codex_releasing` で断る。

**CP が自分で呼ぶもの。** これらに通じる Console のルートは無い:

- `GET /sessions` — CP が自分の DB に写す一覧。
- `GET /workspace/{stats,machine}`。
- `GET /notifications` と `POST /notifications/ack` — CP が吸い上げる通知の送信箱。
- `POST /work-items/fetch` — CP が持つ保存クエリの、タイマー駆動の取得。
- `GET /sessions/catalog`・`GET /share-operations/{key}`・`GET /sessions/{name}/handoff-context`・
  `POST /sessions/{name}/handoff-push` — 共有と引き継ぎ。`GET /sessions/catalog?since=<cursor>` は
  カーソル以降に変わった行と削除された名前だけを返し（`delta: true`）、新しい `cursor`
  （`<epoch>.<revision>`。epoch は Agent プロセスごとにランダムで、再起動後は古いカーソルに一致しない）を添える。
  空・未知のカーソル、およびこの機能より前の Agent には全件を返す。`since` が無ければ本文は従来どおり。
  CP は少なくとも 10 分ごと、また列の元になる作業コピー一覧が変わったときに全件を読み直す。
- `POST /engine/usage` と `POST /engine/catalog-changed` — エンジンゲートウェイが数えたトークンと、
  モデルカタログの変更通知。
- `POST /assistant-turns` — スケジュール実行のアシスタントのターン。

Workspace 内の af MCP サーバには、CP がルートを持たない専用の入口がある（`POST /imagegen/generate`・
`GET /sessions-idempotency/{key}`・`POST /chat/report` など）。

**Workspace から CP への呼び出し。** どれもセッションゲートの外にあり、自分で認証する。
membership ごとのトークンは 1 つの membership 向けに署名されており、CP は呼び出しのたびにその
membership を解決し直す。

| パス | 資格情報 | 用途 |
|---|---|---|
| `/internal/memos*`・`/internal/memo-categories*` | `AF_MEMO_TOKEN` | オペレーターのメモツール |
| `/internal/schedules*` | `AF_SCHEDULE_TOKEN` | オペレーターのスケジュールツール（作成を含む）|
| `GET /internal/mcp-servers` | `AF_MCP_TOKEN` | テナント配布の MCP サーバのポーリング |
| `GET /internal/docs` | `AF_DOCS_TOKEN` | ユーザーガイドを tar.gz で（[04 §4.9](04-agent.ja.md)）|
| `GET /internal/aws-profiles` | `AF_AWS_PROFILES_TOKEN` | メンバーのプロファイルを `~/.aws/config` に書く |
| `GET /internal/branch-rules` | `AF_BRANCH_RULES_TOKEN` | テナントのブランチ命名ルール。5 分ごとに取りに来て、CP に届かないときは最後の写しを使う（[ADR 0103](../decisions/0103-branch-naming-rules.ja.md) 決定 10） |
| `GET /internal/session-limit` | `AF_SESSION_LIMIT_TOKEN` | そのメンバーの同時セッション上限（0 はなし）。1 分ごとに取りに来て、CP に届かないときは最後の値を使う。セッションが行う起動を Agent がこの値で判定する（[ADR 0073](../decisions/0073-session-spawned-sessions.ja.md)） |
| `GET /internal/assistant-facts` | `AF_ASSISTANT_TOKEN` | CP の側でメンバーを待っているもの（`GET /api/assistant/facts` と同じ答え）。画面が開いていないときに朝のまとめを書く Agent が取りに来る（[ADR 0159](../decisions/0159-assistant-renewal.ja.md) 決定 5） |
| `POST /internal/assistant-switches` | `AF_ASSISTANT_TOKEN` | Agent のメンバーの一時停止、起動の許可、時刻、版番号、予約のタイムゾーン。Agent は使っているタイムゾーンを報告する（変えられるのはそれだけ）（[ADR 0159](../decisions/0159-assistant-renewal.ja.md) 決定 5 と 12） |
| `POST /internal/watch-reads` | `AF_WATCH_TOKEN` | Agent の GitHub watch ソースが、見張り中のプルリクエストの変化した状態（状態・checks・マージ可否・head・読んでからの経過）を送る。CP はそのメンバーのキャッシュ行へ、詳細の取り直しと同じ規則で書き、行は足さない（#5503、[ADR 0061](../decisions/0061-work-item-inbox.ja.md) 決定 24） |
| `PUT /internal/watch-subjects`・`/internal/watch-hooks*` | `AF_WATCH_TOKEN` | Agent が「早めに確認してほしい対象」の集合を丸ごと置き換える（最大 200 件、更新がなければ 1 時間で失効）。テナントの Webhook フックの作成・一覧・削除もここで行い、作成時だけフックの URL と導出したシークレットを返す（[ADR 0133](../decisions/0133-external-watch-engine.ja.md) §4） |
| `POST /webhooks/github`・`POST /webhooks/hooks/{id}` | プロバイダの HMAC-SHA-256 署名（`X-Hub-Signature-256`、Bitbucket は `X-Hub-Signature`）。セッション認証は免除 | ウォッチエンジン向けの**公開** Webhook 受け口。署名は生のボディに対して定数時間で、何かを解釈する前に検証し、ボディは 1 MiB まで。配信はプルリクエストの対象（完了した `workflow_run` では実行のキー `github:o/r/actions/runs/<id>`・`github:o/r/actions/workflows/<file>[/branch/<b>]` も）だけに落とし、中身は転送しない。その対象を登録した実行中の Workspace に `POST /watch/poke` で `(source, subject)` だけを送り、Agent がメンバー自身のトークンでポーリングする。`/webhooks/github` はデプロイの App のシークレット（`AF_GITHUB_WEBHOOK_SECRET`）を使い、プライベートリポジトリは無視する。フックのシークレットは署名ルートとフック ID から導出し（保存しない）、ポークはそのフックのテナントにしか届かない。停止中の Workspace は起こさない |
| `PUT /internal/watch-teams`・`PUT`/`DELETE /internal/watch-teams/{id}/subscription` | `AF_WATCH_TOKEN` | メンバーが見張る Teams のチャネル（[ADR 0155](../decisions/0155-teams-mention-sessions.ja.md) 決定 2）。Agent が集合を丸ごと置き換える（最大 20 件、更新がなければ 15 分で失効）。有効な購読のないチャネルでは、メンバーの 1 人が購読を作る役になり、アドレスとシークレットを受け取る。Microsoft に頼む前に受け持ちの期限を延ばし（最長 70 分先）、購読を記録する。Microsoft に自分の購読が残っていないと分かれば、役を降りられる。公開の https のアドレスか Teams のアプリがなければ `409` |
| `POST /webhooks/teams/{id}` | 各項目の `clientState` のシークレット。署名ルート、id、作る役の世代から導出する。セッション認証は免除 | Microsoft Graph 向けの**公開**の受け口。知っている id に限り、`validationToken` をプレーンテキストで返す。通知を受けると、チャネルごとに保存した番号を進めてから答え、そのチャネルを見張る実行中の Workspace に、メッセージの id と番号だけを `POST /teams/channel-news` で送る。本文は送らない。停止中の Workspace は起こさない |
| `POST /internal/git-oauth/{bitbucket,jira}/refresh` | `AF_GIT_OAUTH_TOKEN` | refresh grant を CP が代行し、テナントの client secret を CP に残す（[ADR 0052](../decisions/0052-tenant-git-oauth.ja.md)）|
| `POST /internal/engine/token`・`GET /internal/engine/catalog` | `AF_ENGINE_ISSUE_TOKEN` | セッション単位のエンジントークンと、起動メニューが読むエンジンのカタログ |
| `/engine/{key}/v1/{path...}`・`GET /engine/{key}/props` | セッション単位のエンジントークン（セッションの `AF_ENGINE_TOKEN`）| **エンジンゲートウェイ**。Workspace が自前エンジンに届く唯一の道で、エンジンのある配備でだけ登録される。ストリーミングの要求には即 200 を返し、エンジンが起きるまで 10 秒ごとにコメント行を送る。非ストリーミングの要求は ingress の idle timeout 未満だけ保持し、その後 `Retry-After` 付きの `503 engine_waking` を返す（[ADR 0071](../decisions/0071-self-hosted-inference-engines.ja.md)）|
| `/mcp` | PAT | MCP エンドポイント（§5.1）|
| `/git/{slug}/{repo...}` | git トークン（Basic 認証）| 内部 git プロバイダ（[91](91-internal-git.ja.md)）|

`POST /internal/egress` へ送り `GET /internal/egress/policy` を読むのは Workspace ではなく egress
プロキシで、配備全体で 1 つの `AF_EGRESS_TOKEN` を使う（[07 §7.8](07-security.ja.md)）。イベントには
`id`・`at`（unix ミリ秒）・`source`・`dest` を付けられる。`id` のあるイベントは何度再送されても 1 回だけ
保存し、`id` があっても正しい `source` か `at` が無いものは読み飛ばす。`GET /api/admin/egress/events?minutes=&limit=`
（`super_admin`）は、その生のイベントを `attribution` と一致したアドレスの行つきで返す（[03](03-control-plane.ja.md)）。

## 5.3 中継の 5 経路

| 経路 | 入口 → 出口 | 特性 |
|---|---|---|
| **REST** | `/api/*` → Agent の同じパス | 活動に数えるのは変更系だけで、GET のポーリングは Workspace を温めない。変更系は 2xx で監査に記録する（§5.5）。中継自身は状態を見ないので、稼働していない Workspace は `502`（"workspace agent unreachable"）になる。停止処理中の書き込みは `409 workspace_stopping`。スケジュールがまだ使っているセッションやリポジトリの削除は `409 schedule_in_use` |
| **SSE** | チャットのストリームと保持ルート → Agent | チャンクごとに flush |
| **WS** | `/ws/terminal` → Agent の `/ws/pty` | 先に状態を見る（**自動起動しない**）: `409 workspace_starting` か `409 workspace_stopped`。その後は双方向に中継する（binary＝PTY 出力、text＝入力・貼り付け・resize。フレームは下記）。どちら側の close フレームも素通しする。アイドル停止の在席に数えるのはキー入力と貼り付けのフレームだけで、ping・resize・ソケットが開いていることは数えない |
| **browser** | ページとアタッチの API とそのソケット → Agent の同名 | membership と稼働を検査した後は Bearer を足すだけ。**本文と text フレームは解釈せず**、binary の JPEG フレームは最新だけを中継する。Workspace を温めるのは*表示中の*ビューアだけ |
| **preview** | `/preview/{port}/…` または `{slug}-{port}.<AF_PREVIEW_DOMAIN>` → Agent の `/proxy/{port}/…` → コンテナ内の `127.0.0.1:{port}` | 2 つの URL の形に 1 つのリバースプロキシを使うので、WebSocket とストリーミング応答も通る。`X-Forwarded-{Host,Proto}` を付け、パスのルートでは `X-Forwarded-Prefix` も付ける（アプリがこのプレフィクスを尊重する必要がある）。Agent は `Authorization` を外し、CP 自身のログイン cookie はアプリに届かない。パスのルートでは新しいタブがヘッダを運べないので、テナントは `?tenant=`、次にポートごとの cookie から決まる。ホストのルートは Console のセッションゲートの外にあり、専用のハンドシェイクと cookie（`/preview-auth`）を持つ。これを通した Vite の HMR はまだ確かめていない（#968・[ADR 0062](../decisions/0062-preview-subdomain.ja.md)）|

**ターミナルの control mode アタッチ。** Console は `/ws/terminal` に `tty=control` を付ける。すると Agent は PTY で
`tmux attach` を動かす代わりに、tmux の control mode（`workspace/agent/internal/tmuxx/control.go`）でつなぐ。通常の
アタッチは画面を描き直す方式で、描き直しの間に流れた行はブラウザに届かないため、ブラウザは自前のスクロールバックを
持てない。このパラメータを知らない Agent は無視して `control` フレームを送らず、Console は通常のアタッチのまま動く。

| 向き | text フレーム | 意味 |
|---|---|---|
| Agent → Console | `{"type":"control"}` | 最初のフレーム。プログラムの端末問い合わせには tmux が答えるので、xterm.js は答えてはならない |
| Agent → Console | `{"type":"size","cols","rows"}` | ペインの実際のサイズ。そのサイズで描かれた出力より先に届く。Console はこのフレームでだけ画面のサイズを変える。サイズは別のクライアントが決めることもある |
| Agent → Console | `{"type":"pane","n"}` | 別のペインの最初の画面に続けて届く。Console はこの番号を `input` と `paste` フレームの `pane` に入れ、Agent は前のペインに向けたものを捨てる |
| Console → Agent | `{"type":"resize","cols","rows"}` | 収まるサイズ。最初の 1 つで出力が始まる。届かなければ Agent は 2 秒後に始める |
| Console → Agent | `{"type":"input","b64"}` | 文字列でない入力（旧形式のマウス報告） |
| Console → Agent | `{"type":"paste","data"}` | 貼り付ける文字列。プログラムが求めていれば、tmux が bracketed paste の目印を付ける |
| Console → Agent | `{"type":"ack","n"}` | Console が解釈し終えたバイト数。未確認が 1 MiB になると Agent は最大 3 秒だけ出力を止めて待ち、その後は Console が追いつくまで捨てる。スリープしたブラウザがプログラムを止めることはない |
| Console → Agent | `{"type":"colors","fg","bg"}` | テーマの色。プログラムの OSC 10 / 11 の問い合わせに使う |

最初の画面は必ず CAN と RIS（`\x18\x1bc`）で始まり、履歴・画面・カーソル・モードが続く。遅れたクライアントへの出力を
捨てたときと、別のクライアントがセッションのアクティブなペインを変えたときも、Agent は最初の画面を送り直す。
セッションが終わると tmux は送り残しを捨てるので、Agent は記録済みのターミナル履歴から続きを補う。
この末尾（最大 512 KiB）は、受信確認を待たずに送る。

## 5.4 横断規約

- **テナント選択**: `X-AF-Tenant` ヘッダ。WebSocket・preview・新しいタブは `?tenant=` に落ちる。
  所属 1 件なら自動で決まり、複数で未指定は `409 tenant_selection_required`、所属していない
  テナントは `403 forbidden_tenant`。テナントのネットワーク規則が呼び出し元のアドレスを拒むと
  `403 ip_not_allowed`。
- **書き込みのユーザー名指し**: Console は GET・HEAD・OPTIONS 以外の全リクエストに `X-AF-User` を付ける。
  値はそのページが `/api/whoami` から受け取ったメールアドレスで、パーセントエンコードする。その時点の
  ログインが別のユーザーのもの（Cookie はタブ間で共有なので、別のタブでサインインし直した場合）なら、
  Control Plane は `403 signed_in_as_other` を返し、何も保存しない。このヘッダは絞り込むだけで、ここから
  identity を決めることはない。**ヘッダの無い書き込みは、これまでどおりサインイン中のユーザーとして受け付ける**：
  スクリプト、アップグレード前に読み込んだ Console、ユーザーがまだ分からないページ（whoami の応答前、
  `AUTH=dev`）は付けない。ヘッダを運べないリクエスト（WebSocket）は確かめない。
- **招待**（`POST /api/admin/memberships`）：招待は既存の identity のメールを書き換えません
  （メールは本人のログインから入ります）。新規 identity だけがアドレスを受け取ります。
  別テナントに所属する既存 identity（メール空）にメール付きで招待すると
  `409 identity_in_other_tenant` です。外したメンバーシップの再有効化は `member` に戻り、
  `tenant_admin` を戻せるのは `role: tenant_admin` を指定した super_admin だけです。
- **エラー形**: CP も Agent も `{"error": {"code": <文字列>, "message": <文字列>}}`。
  **契約はコードの方**で、Console は `err.<code>`（`console/src/lib/i18n/locales/*/errors.ts`）で
  訳すので、1 つ改名すれば両側にまたがるワイヤの変更になる。多くは各モジュールの `errcodes.go` に
  宣言されている。主なステータス: 401 `unauthenticated`／403（membership・ネットワーク・ロール）／
  409（テナント選択・Workspace の状態・実行中のセッション）／429（`quota_sessions` ほかの上限。
  既定は無制限。いくつかの流量制限）／中継が Agent に届かないときの 502／エンジンゲートウェイの
  503 `engine_waking`・`engine_off`。
- **認可**: 自分の Workspace・リポジトリ・セッションのみ。admin API はロールで制限する。
  super_admin は配備全体を、tenant_admin は自テナントだけを見る（テナント別のルートではハンドラの中で
  検査する）。エンジンの一覧と取り込みのルートは、オペレーターが取り込みを許したテナントの
  tenant_admin も通す。
- **キャッシュ**: 通常の `200` の JSON `GET` には弱い `ETag` を付け、本文が変わらなければ `304` を返す
  （`etagJSON`）。`no-store` の応答、4 MiB を超える本文、途中で flush するハンドラ、SSE、
  ファイルのダウンロードは素通し。Console のハッシュ無しの入口（`index.html`
  など）は `no-store` で配るので、デプロイは次の読み込みで効く。`/assets/` 以下のハッシュ付き
  ファイルは immutable として 1 年キャッシュさせる。

## 5.5 監査の書き込み点

REST 中継は**変更系**の操作を 2xx のときに記録する（中継表 `control-plane/relays_*.go` の行の `audit` を
`auditActionTarget` が読む）。対象は URL のパスか
クエリから取る。例外は `PUT /api/fs/file` で、CP が検証済みの JSON 本文の `path` を使う。
ファイルの内容は監査に残さない:

- ファイルシステムへの書き込み（`fs.*`）
- リポジトリの clone・svn checkout・削除と、取り込みジョブの取り消し（`repo.*`）
- git の commit・discard・checkout・fetch・ff・parent-ff（`git.*`）
- memory の snapshot・import・restore（`memory.*`）
- AWS ログインの start と cancel（`aws.login.*`）
- セッションの生成・fork・削除（`session.*`。`POST …/stop` は実態どおり削除として記録）

特別な場合が 2 つある:

- `GET /api/agents/memory/export` — 個人の memory を環境の外へ持ち出す唯一の経路なので、
  監査する唯一の読み取り
- `write_state_unknown` で失敗した `PUT /api/fs/file`

これに加えて、admin API・MCP の書き込みツール・reaper などのシステム動作が各ハンドラの中で記録する。
スキーマは [06](06-data.ja.md)、運用の視点は [07 §7.7](07-security.ja.md)。
