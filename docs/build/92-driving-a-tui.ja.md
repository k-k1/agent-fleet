---
audience: "CLI の対話画面を機械から駆動する人"
source_of_truth: "コード（本書はそれを実機で検証する方法）"
---

# 92. CLI の対話画面を機械から駆動する — 検証プレイブック

[English](92-driving-a-tui.md) | 日本語

Terminal (CLI) のセッションでは、Console はエージェントのモーダル画面——質問・プラン承認・
許可プロンプト——に**セッションの tmux ペインへキーを送って代理回答する**。この結合は
**CLI 側の UI 変更で黙って壊れる**。エラーにならず、「**違う選択肢が回答される**」という形で
現れる。だから、挙動が怪しいとき・駆動経路を直すとき・CLI を更新したときは、**実機の TUI に
対して再検証する**。

マネージドのセッションには本書は当てはまらない。キーを送るペインが無く、Console は保留中の
対話に Agent の構造化された経路で答える（たとえば質問なら `POST /sessions/{name}/respond`）。
どの kind に Terminal の経路があるかは [エージェント機能表](../../guide/ref/agents.ja.md) に
ある——たとえば lcpp と muse には経路そのものが無い（`BuildLaunch` が `ErrNoTerminalRoute`
を返す）。その経路で kind がどのモーダルを出すかは、その kind のキー列ビルダーと、生きた状態を検出する
コードから読むのが確実（[92.4](#924-駆動コードの所在) を参照）。

**このプレイブックを生んだ日付つきの実測と事件記録は凍結アーカイブにある**——特定の CLI 版に
紐づいた記録で、現役の棚には置けない（寿命が違う）。ここに置くのは、**古びない方法**だけ。

## 92.1 プレイブック

使い捨てのセッションを立て、**Agent が送るのと同じキーとタイミングを再現**し、pane を観察する。
例は claude の質問モーダル（`AskUserQuestion`）を駆動する。方法は他の kind にもそのまま使えるが、
キー列は使い回せない（[92.4](#924-駆動コードの所在) を参照）。

> フリートの生きたセッションには触らないこと。**質問 1 回＝実際に 1 ターン分のコストがかかる。**
> 下のコマンドにはどれも理由がある——省くと何が起きるかは
> [92.1.1](#9211-プローブの隔離--3-つの罠) にある。

```bash
# 0) スクラッチのディレクトリ・自分専用の tmux ソケット・会話 ID。$AF_WORK_DIR は
#    マネージドのセッションでは未設定なので、決められた代替先に落とす。シェルがコマンド
#    ごとに保たれないなら、3 つの値を控えて使い回すこと。
w="${AF_WORK_DIR:-$HOME/.af-work/$(basename "$PWD")}/probe" && mkdir -p "$w"
sock="probe-${AF_SESSION_NAME:-$$}"
sid=$(cat /proc/sys/kernel/random/uuid)

# 1) 呼び出し元セッションの env を落とし、スクラッチのディレクトリで使い捨てセッションを
#    起動。claude がそのディレクトリをまだ信頼済みにしていなければ、初回はフォルダ信頼
#    プロンプトで止まる。Enter を押す前に pane を読むこと。
env -u AF_SESSION_NAME -u CLAUDECODE -u CLAUDE_CODE_SESSION_ID -u CLAUDE_CODE_ENTRYPOINT \
    -u CLAUDE_CODE_CHILD_SESSION -u CLAUDE_CODE_EXECPATH -u CLAUDE_PID -u AI_AGENT \
  tmux -L "$sock" new-session -d -s auqtest -x 140 -y 50 -c "$w" \
  "claude --session-id $sid --model sonnet --dangerously-skip-permissions '<質問を1つだけさせるプロンプト>'"

# 2) モーダル表示を待って観察
tmux -L "$sock" capture-pane -p -t auqtest | tail -30

# 3) Agent と同じ入力を再現。ここでは単一選択の 2 番目の選択肢を、Console の {keys} と
#    同じ形で選ぶ。Agent は 1 回の {keys} / {seq} 要求の手順の間に 90ms 空ける
#    （Enter の前も同じ）。
tmux -L "$sock" send-keys -t auqtest Down
sleep 0.09
tmux -L "$sock" send-keys -t auqtest Enter
#    自由入力なら: 選択肢の数だけ Down で Type 行へ移り、本文をリテラルで
#    （{seq} のテキスト手順＝send-keys -l）打ってから Enter:
#    tmux -L "$sock" send-keys -t auqtest -l 'テキスト'

# 4) 何が回答されたかを読み戻す（claude は「User answered …」行を出す。
#    pane で折り返されていたら -J がつなぐ）
tmux -L "$sock" capture-pane -p -J -t auqtest -S -60 | grep -A3 "answered"

# 5) 後片付け——自分のソケットにだけ打つ
tmux -L "$sock" kill-server
```

打鍵したプロンプト（`{prompt}`）はキー手順と間合いが違う。Agent は本文を打ち込み、
`inputSubmitDelay`——claude は 20ms、それ以外の kind は 200ms、`AGENT_INPUT_SUBMIT_DELAY_MS`
で上書き可——待ってから Enter を送る。codex・opencode・copilot・cursor・kiro には本文を
`send-keys -l` ではなく bracketed paste（`load-buffer` ＋ `paste-buffer -p`）で渡す
（`typePromptText`）。
claude も、本文に改行がある（literal の LF は Enter なので行ごとに submit される）か 2 KiB
以上のときは同じ経路を使い、Enter までの待ちは 20ms ではなく 200ms になる（tmux は paste 内の
LF を CR に変えるため CRLF は LF にして渡す）。短い単一行は従来どおり `send-keys -l`。200ms・
2 KiB の閾値・「これで peer メッセージの切り詰め（#2195）が直る」ことは、実機の claude TUI では
未確認。

Agent 自身の画面読み取り（`internal/tmuxx/tmuxx.go` の `tmuxx.CapturePane`・`ReadPane`・
状態プローブ）は `-J` を**付けずに**取る。pane の幅を超える行は、それらが見るのと同じ形で
分かれている。状態検出に何が見えているかを確かめるときは同じ取り方で読み、折り返された 1 行を
丸ごと欲しいときだけ `-J` を足す。

### 92.1.1 プローブの隔離 — 3 つの罠

セッションの中から実行するとき、これらの備えが無いプローブはフリートに干渉する。

1. **自分専用の tmux ソケット**（`tmux -L "$sock"`）。`-L` が無いと、ペインの中から起動した
   プローブは Agent が所有する tmux サーバー——ワークスペースで動いている Terminal (CLI)
   セッションが全部載っているサーバー——に乗る。そこで `kill-server` を打てばそれらが全部死ぬ
   （マネージドのセッションはペインを持たず、そこには載っていない）。Agent のサーバーがなぜ共有で、
   Agent のコードがどう他のサーバーに触れないようにしているかは
   [04 §4.11](04-agent.ja.md#411-tmux-サーバーのスコープと第-2-インスタンスの隔離)。ソケット名は
   固定の `probe` ではなくセッションごとに付ける。さもないとこの手順を同時に回す 2 つの
   セッションが 1 つのサーバーを共有し、セッション名がぶつかる。
2. **セッション名の env と CLI 自身の env を落としてから起動する**。Agent が起動するペインは
   どれも `AF_SESSION_NAME` を持ち、claude の状態フックはユーザーの `settings.json` に
   入っているので、セッションの中から起動したプローブもそのフックを鳴らす——そして
   `NormalizeHookSID`（`internal/agents/claude/sid.go`）がそれを**呼び出し元のセッションに
   付け替える**。実測での症状: プローブの質問状態が**計測者自身のセッションに書かれ**
   （ありもしない質問カードが Console に出て、コンポーザが「質問保留」で塞がれる）、会話 ID の
   台帳がプローブの会話を指した（**次の再開で別の会話が復元されうる**）。今回はホスト側が
   自分のフックを撃つたびに自己修復されて実害に至らなかったが、**アイドルなセッションから
   測っていたら残っていた**。CLI 自身の env の継承はもっと悪く（実測）、子セッション扱いに
   なって**フックがそもそも鳴らない**。`AF_SESSION_NAME` が無ければフックは claude が報告する
   会話 ID で状態を記録するので、それを明示すると状態ファイルと保留ファイルの所在が確定する。
   そのまま観測でき、後片付けもその id だけで済む。
3. **スクラッチのディレクトリで起動する**（`-c`）。無いとプローブは今の作業ディレクトリを
   引き継ぐ——Agent がすでに信頼済みにしたかもしれないリポジトリ（`ensureFolderTrusted`）——
   ので、新規の起動と同じ条件にならず、プローブが書くものは自分のチェックアウトに落ちる。
   使い捨てのファイルは `/tmp` にも置かない。全セッションで共有されている。

### 92.1.2 各パターンを出させるプロンプト

まず質問を 1 つ出させ、同じセッションで追い質問すると、1 起動で複数の形を回せる——
単一選択・複数選択・1 回の呼び出しに 2 問・選択肢に preview が付いた単一選択。

**ラベルには必ず「非 ASCII の文字＋数字混じり」を入れる**（記録に残るプローブは日本語を
使った）。テキスト無視と数字キー即確定の両方のリスクを一度に検出できる。

### 92.1.3 判定の要点

- ラベル全文を打鍵して**モーダルが無反応**であること。反応したらフィルタが復活＝挙動が変わった合図。
- `Down×i, Enter` で**意図した行**が回答されること。
- 複数選択で Enter が**送信でなくトグル**であること。
- Type 行でテキストが登録されること。複数選択では打鍵でその行にチェックが入り、Enter を
  押すとまた外れる。
- 質問の選択肢のどれかに preview が付いていると、その質問には **Type 行が無い**。自由入力は
  ハイライト中の選択肢の notes に入る（`n`・本文・Enter）。この配置は質問ごとに決まり、
  フォーム全体では決まらない。Type 行がある前提のキー列は代わりに「Chat about this」に着地し、
  打鍵は捨てられ、claude は続く Enter を質問の辞退として受け取る。

## 92.2 CLI 更新時の回帰チェック

最低この 5 つ: ①単一選択をキーで、②ラベル全文を打鍵して**何も起きない**ことの確認、
③複数選択のトグル→送信、④Type 行の自由入力、⑤preview 付き単一選択の自由入力
（notes。Type 行は無い）。

**5 つのどれかが変わっていたら、キー列の生成側と本書を同じ変更で更新する。**

cursor の Terminal の 2 つのメニュー——コマンドの承認（「Run this command?」）と plan 起動の
ビルド承認（「Ready to build?」）——は pane から読んでいるので、これも撮り直して
`internal/agents/cursor/testdata` と見比べる。文言が変わったメニューは「メニュー無し」と読まれ、
そこへ打った自由入力はコマンドを承認し、プランをビルドしてしまう。

## 92.3 ここから得た不変条件

修正の形そのもので、書き直しても保つべきもの:

- **選択肢の回答は必ずキー列で送る。ラベルをテキストとして送らない。**
  ラベル打鍵こそが「黙って違う選択肢を答える」原因だった。
- **保留中の対話がある間、素のテキスト入力は拒否する**——送信元が Console のコンポーザでも、
  予約実行でも、セッションを駆動する外部クライアントでも。エラーコードは状態を名指す:
  `question_pending`・`plan_pending`・`permission_pending`・`auth_expired`（claude の
  ログインが切れている）、それ以外は `interaction_pending`。ゲート（`promptBlocker`）は
  whitelist 方式（idle / working 以外を全部塞ぐ）。Enter がハイライト行を無音で確定する事故は、
  プランでも許可プロンプトでも同型だから。ゲートに見えるのは kind ごとに読むものだけ——claude
  はフックがモーダルを書き込む状態ストア、Terminal の経路を持つそれ以外の kind は、その kind
  自身の生きた状態を読むのと同じ出どころ（その kind の `agents.ModalProbe`。
  `internal/agents/<kind>/capabilities.go` の `PromptModal`）。Terminal の経路を持つのにどちらも
  無い kind はテストで落ちる。誰も書かない状態ストアに落ちて素通しになるからで、codex・opencode・
  cursor がまさにそうだった（貼り付けた 1 行が先頭の選択肢を答え、コマンドを実行し、プランを
  ビルドした。#1227 で実測）。モーダルでない画面も打鍵を取るものは同じく塞ぐ: codex の更新メニュー
  （先頭行「Update now」はプロセスを終了する）・会話ロック画面（f でフォーク、q で終了）・利用上限
  間際のモデル切替ナッジ、opencode の許可プロンプト（`--auto` の無い pane）。どれも pane にしか無く、
  状態は `update` / `locked` / `model_switch` / `permission`（#1263）。
- **モーダルが保留なのは、それを映せる画面がまだある間だけ**。モーダルより長生きした保留状態は、
  もう答えるものが無いのに送信を全部断る。pane の今の CLI プロセスが起動するより前に出た質問は
  保留ではなく、ターンが終わった質問も同じ。SIGKILL された codex・opencode は質問を rollout や
  ストアに開いたまま残し、再開しても後のターンが来ても閉じられない。
- **却下は「いいえ」の行へのキー移動ではない**。プラン承認メニューの行数は claude の版で
  変わり、固定の `Down×3` が「Yes」の行へ回り込んで、却下するはずのプランを承認した。承認は
  既定行での Enter、却下は割り込み（Escape）（`planDecision.ts`）。
- **クリックは選択、送信は別ボタン**。クリック即送信は取り消せず、比較していた選択肢の
  preview も消えてしまう。
- **検証はキー列で終わらない。配送層まで通して初めて終わる**。プローブでは正しい
  キー列が、Agent に届いていないことがある。たとえば Agent は `{k}` の手順をすべて名前付き
  キーの whitelist（`allowedKey`）で検査し、知らないものが 1 つでもあれば要求ごと断るので、
  `{k: "n"}` で送った notes のキーは pane に届かなかった（今はテキスト手順で送る）。失敗した
  回答は画面でそう言わなければならない。沈黙は成功に見える。

## 92.4 駆動コードの所在

このプレイブックで変化が見つかったときに読み直すもの:

- **キー列** — `console/src/features/mirror/questionKeys.ts`: claude のタブ付きモーダルは
  `buildClaudeSeq` / `buildClaudeSubmit`、1 問 1 ページのメニュー（codex・opencode・agy。
  agy の書き込み行は Enter で入ってから本文を受ける）は `buildMenuSeq`、マネージドのセッションは
  `buildRespondAnswers`。プランと許可のボタンは `MirrorView.tsx` で配線している。
- **何を保留とみなすか** — `DriveState`（`internal/sessionx/agent.go`）がセッションの生きた
  状態を導く。材料は状態ストア（`internal/status`。claude のフックが質問・プラン・許可の
  モーダルを書き込む）と、そうしたフックの無い kind の一部に向けた転写・イベントログ・pane の
  kind 別の読み取り（たとえば `opencode.LiveState` や `kiro.LiveState`。各 kind の `agents.LiveStater` 経由）。ゲートの
  `promptBlocker` は同じ kind 別の出どころを各 kind の `agents.ModalProbe` 経由で読む。
  codex・opencode・cursor ではそれぞれの `TerminalModal`（92.3 を参照）。`internal/agents/modal.go`
  の `PendingModal` は別の継ぎ目で、セッションが止まるときに保留のまま残ったモーダルを持ち越す
  （意図した停止の前か、セッション一覧が pane の消滅に初めて気づいたときに問う）——生きた
  モーダルの形をここから読まないこと。
- **配送** — `workspace/agent/internal/sessionx/session_input.go`（段階）と `session_io.go`（打鍵）の
  `POST /sessions/{name}/input`: `{keys}`（`sendNamedKeys`）、`{seq}`（キー手順とテキスト
  手順）、`{prompt}`（`submitPromptTUI` → `typeLineAndSubmit`）、`allowedKey` の whitelist、
  `promptBlocker` のゲート。
- **何が固定しているか** — `questionKeys.test.ts` は各ビルダーの出力を固定し、Go のソースから
  `allowedKey` を読んで、ビルダーが出す `{k}` がすべて Agent に受け付けられることを確かめる。
  これらは単体テストで、実物の CLI には触れない。手動起動の `claude-tui-contract.yml` は claude を
  実機で動かし、状態検出（`TestClaudeTUIContractLive`。`internal/tmuxx/testdata/footers` の
  キャプチャ集に対する単体テストの実機版）とプラン承認の既定行（`TestClaudePlanApprovalContractLive`）を
  確かめる。本物の質問モーダルに Console のキー列で答える自動テストは無い——そのために
  このプレイブックがある。
