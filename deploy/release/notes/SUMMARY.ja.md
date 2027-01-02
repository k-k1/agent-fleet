# 新機能・修正の索引

公開済みの全リリースを新しい順に並べ、新機能と修正を 1 項目 1 行で載せた索引です。
版ごとのノートが答えるのは「この版に自分に関係するものがあるか」で、この索引が答えるのは
「あの機能はいつ入ったか」「あれを直したのはどの版か」です。版ごとのノートを 1 本ずつ
開かずに済みます。

各行の頭には、それがどの面の話かを **[プレビュー]**・**[ecs-ec2]**・**[ミラー]** のように
付けています。1 行に畳むと「どの機能に対する修正なのか」が見えなくなるためです。

0.24.0 からは、GitHub の Issue から来た項目の末尾にその番号を付け、
<https://github.com/k-k1/agent-fleet/issues>（不具合と要望の管理先）へリンクしています。

---
## [0.65.0](0.65.0.ja.md) — 2027-01-03

**New / Improved**

- **[プロジェクト]** プロジェクトの仕事をリポジトリのセッションに割り振るまとめ役 ([#7059](https://github.com/k-k1/agent-fleet/issues/7059), [#7625](https://github.com/k-k1/agent-fleet/issues/7625), [#7626](https://github.com/k-k1/agent-fleet/issues/7626))
- **[プロジェクト]** リポジトリ担当のマージ許可、一時停止、引き継ぎメモ付きの会話リセット ([#7629](https://github.com/k-k1/agent-fleet/issues/7629), [#7059](https://github.com/k-k1/agent-fleet/issues/7059), [#7632](https://github.com/k-k1/agent-fleet/issues/7632))
- **[プロジェクト]** 左ペインのプロジェクトのペインと、プロジェクトごとのまとまり ([#7630](https://github.com/k-k1/agent-fleet/issues/7630), [#7685](https://github.com/k-k1/agent-fleet/issues/7685))
- **[アシスタント]** オンにした MCP サーバーを読み、内容を一覧にして作業を提案 ([#7679](https://github.com/k-k1/agent-fleet/issues/7679), [#7643](https://github.com/k-k1/agent-fleet/issues/7643))
- **[アシスタント]** 毎日のまとめの時刻と、そのための停止中ワークスペースの起動 ([#7621](https://github.com/k-k1/agent-fleet/issues/7621))
- **[アシスタント]** 項目を隠す、見る対象をオフにする ([#7088](https://github.com/k-k1/agent-fleet/issues/7088))
- **[設定]** 検索とリンクのある全画面の設定画面 ([#7487](https://github.com/k-k1/agent-fleet/issues/7487), [#7486](https://github.com/k-k1/agent-fleet/issues/7486), [#7488](https://github.com/k-k1/agent-fleet/issues/7488), [#7569](https://github.com/k-k1/agent-fleet/issues/7569))
- **[設定]** 自動コピー、比較、復元 ([#7645](https://github.com/k-k1/agent-fleet/issues/7645), [#7646](https://github.com/k-k1/agent-fleet/issues/7646))
- **[ウォッチ]** GitHub の Issue の新しいコメントをウォッチ ([#7464](https://github.com/k-k1/agent-fleet/issues/7464))
- **[設定]** ほかで保存した変更を上書きしない ([#7498](https://github.com/k-k1/agent-fleet/issues/7498), [#7620](https://github.com/k-k1/agent-fleet/issues/7620))
- **[アシスタント]** 「やること」は待っているものだけを数え、未着手の項目と作業コピーを折りたたむ ([#7679](https://github.com/k-k1/agent-fleet/issues/7679))
- **[通知]** まとまりごとの未読数とスイッチ ([#7683](https://github.com/k-k1/agent-fleet/issues/7683))
- **[セッション]** 親が終わった子をアーカイブ。最後の書き込みから起動できるのは 30 まで ([#7101](https://github.com/k-k1/agent-fleet/issues/7101))
- **[セッション]** セッションやアシスタントが起動する分もセッション数の上限の対象 ([#7628](https://github.com/k-k1/agent-fleet/issues/7628))
- **[スケジュール]** 行のセッションメニューと、終わった実行のまとめてアーカイブ ([#7634](https://github.com/k-k1/agent-fleet/issues/7634))
- **[タブレット]** スワイプでビューとセッションを切り替え ([#7617](https://github.com/k-k1/agent-fleet/issues/7617))
- **[ミラー]** `/clear` のあとも会話が読める ([#7632](https://github.com/k-k1/agent-fleet/issues/7632))
- **[アシスタント]** Claude、OpenCode、Codex のチャットのツールを限定
- **[アシスタント]** チャットで Cursor は当面選べない ([#7707](https://github.com/k-k1/agent-fleet/pull/7707))
- **[af-db]** PostgreSQL がコミットを毎回ディスクに書き込む ([#7501](https://github.com/k-k1/agent-fleet/issues/7501))
- **[Console]** スペースの見出しのフォルダメニュー ([#7522](https://github.com/k-k1/agent-fleet/issues/7522))

**Fixed**

- **[ecs-ec2]** 早すぎるホームの切り離し、起動の失敗や停滞、動き続けるスロット ([#7499](https://github.com/k-k1/agent-fleet/issues/7499), [#7504](https://github.com/k-k1/agent-fleet/issues/7504), [#7523](https://github.com/k-k1/agent-fleet/issues/7523), [#7524](https://github.com/k-k1/agent-fleet/issues/7524), [#7560](https://github.com/k-k1/agent-fleet/issues/7560), [#7565](https://github.com/k-k1/agent-fleet/issues/7565), [#7597](https://github.com/k-k1/agent-fleet/issues/7597), [#7598](https://github.com/k-k1/agent-fleet/issues/7598))
- **[Console]** 別のタブでサインアウトすると下書きが残る ([#7666](https://github.com/k-k1/agent-fleet/issues/7666))
- **[MCP]** 2026-07-28 版のサーバーがツール呼び出しをすべて拒否 ([#7680](https://github.com/k-k1/agent-fleet/issues/7680))
- **[プロジェクト]** 共有リポジトリの警告の繰り返しと、画像付きの最初の依頼が折りたたまれない ([#7606](https://github.com/k-k1/agent-fleet/issues/7606), [#7455](https://github.com/k-k1/agent-fleet/issues/7455))
- **[ミラー]** Claude Code のバックグラウンドのエージェント選択中にメッセージが拒否される ([#7456](https://github.com/k-k1/agent-fleet/issues/7456))
- **[自動実行]** 許可を拒否したあとに回答待ちと表示される
- **[Console]** アカウントやワークスペースを切り替えたあとの残り ([#7441](https://github.com/k-k1/agent-fleet/issues/7441), [#7472](https://github.com/k-k1/agent-fleet/issues/7472))
- **[Console]** 時間のかかるクローンや起動がダイアログを奪う、SSM のサインインの取りこぼし ([#7463](https://github.com/k-k1/agent-fleet/issues/7463), [#7474](https://github.com/k-k1/agent-fleet/issues/7474), [#7548](https://github.com/k-k1/agent-fleet/issues/7548))
- **[Console]** ダイアログでのブラウザの戻ると進む ([#7564](https://github.com/k-k1/agent-fleet/issues/7564))
- **[ワークスペース]** 削除したセッションの保存プロンプト、クリーンアップの拒否、llama.cpp の既定のモデル ([#7449](https://github.com/k-k1/agent-fleet/issues/7449), [#7469](https://github.com/k-k1/agent-fleet/issues/7469), [#7471](https://github.com/k-k1/agent-fleet/issues/7471), [#7533](https://github.com/k-k1/agent-fleet/issues/7533), [#7579](https://github.com/k-k1/agent-fleet/issues/7579))

**CLI ピン** — Antigravity 1.6.7

## [0.64.0](0.64.0.ja.md) — 2026-12-30

**New / Improved**

- **[プロジェクト]** 共通の指示とリポジトリの一覧をセッションに渡し、一覧にあるリポジトリのメモリも利用 ([#7059](https://github.com/k-k1/agent-fleet/issues/7059))
- **[アシスタント]** 8:00 の毎日のまとめと日中のメッセージをモデルで作成 ([#7088](https://github.com/k-k1/agent-fleet/issues/7088))
- **[アシスタント]** プルリクエストへの対応の開始と、マネージドのセッションの質問への回答をボタンで実行 ([#7088](https://github.com/k-k1/agent-fleet/issues/7088))
- **[MCP]** `/mcp` からアーカイブ済みのセッションを検索して復元。復元したセッションと一覧のセッションには Console へのリンクも返す ([#7387](https://github.com/k-k1/agent-fleet/pull/7387), [#7388](https://github.com/k-k1/agent-fleet/pull/7388), [#7396](https://github.com/k-k1/agent-fleet/pull/7396), [#7414](https://github.com/k-k1/agent-fleet/issues/7414))
- **[ワークスペース]** ホームのクリーンアップ後も AWS SSO、Google Cloud、Antigravity、Grok、Kiro、OpenCode Console のサインインを保持 ([#7332](https://github.com/k-k1/agent-fleet/issues/7332))
- **[モバイル]** ターミナルの長押しで貼り付け ([#7339](https://github.com/k-k1/agent-fleet/issues/7339))
- **[Console]** 「スペース」の見出しの ＋ ボタンから、新しいスペースで開始 ([#7461](https://github.com/k-k1/agent-fleet/issues/7461))
- **[エージェント]** セッションが多いときや会話が長いときの繰り返し処理を削減 ([#7430](https://github.com/k-k1/agent-fleet/issues/7430))
- **[Claude Code]** 自分の AWS プロファイルを使う Amazon Bedrock で、応答を待つ時間を延長 ([#7015](https://github.com/k-k1/agent-fleet/issues/7015))
- **[Console]** リポジトリを指す「プロジェクト」を「リポジトリ」に変更 ([#7059](https://github.com/k-k1/agent-fleet/issues/7059))

**Fixed**

- **[Codex]** ターンの終了後も残る質問が失われたり、自動のメッセージが回答と扱われたりする問題を修正 ([#7390](https://github.com/k-k1/agent-fleet/issues/7390))
- **[Claude Code]** チャットからのメッセージが、ターミナルの利用上限のメニューやエージェントの画面に入力される問題を修正
- **[ミラー]** 取り消したメッセージの再送時に文章を入力欄へ戻し、下書きがあるときの送信結果を正しく表示 ([#7195](https://github.com/k-k1/agent-fleet/issues/7195), [#7330](https://github.com/k-k1/agent-fleet/issues/7330), [#7196](https://github.com/k-k1/agent-fleet/issues/7196))
- **[Console]** 一部のリバースプロキシ経由で、セッションの再開がエラー 415 になる問題を修正 ([#7306](https://github.com/k-k1/agent-fleet/pull/7306))
- **[Console]** 別のタブでほかのユーザーがサインインしたあとの保存を拒否し、テナントが確定する前の起動も拒否 ([#7289](https://github.com/k-k1/agent-fleet/issues/7289), [#7136](https://github.com/k-k1/agent-fleet/issues/7136))
- **[サインイン]** 古いサインインの設定による、アクセストークンと MCP の接続の取り消しを防止 ([#7350](https://github.com/k-k1/agent-fleet/issues/7350), [#7371](https://github.com/k-k1/agent-fleet/issues/7371))
- **[サインイン]** サインイン方法を 1 秒以内に 2 回編集したときも、2 回目の内容を反映 ([#7393](https://github.com/k-k1/agent-fleet/issues/7393))
- **[管理]** ほかの変更と重なった招待が失敗したり、メールアドレスが失われたりする問題を修正 ([#7301](https://github.com/k-k1/agent-fleet/issues/7301), [#7319](https://github.com/k-k1/agent-fleet/issues/7319), [#7347](https://github.com/k-k1/agent-fleet/issues/7347))
- **[メモ]** 短時間で終わった自動実行を `Done:` の回答で判定し、マネージドの OpenCode の最初のターンも正しく判定 ([#7243](https://github.com/k-k1/agent-fleet/issues/7243), [#7391](https://github.com/k-k1/agent-fleet/issues/7391))
- **[ウォッチ]** プルリクエストのチェック結果の重複と、Discussions の取りこぼしに関する不正確な警告を修正 ([#7311](https://github.com/k-k1/agent-fleet/issues/7311), [#7222](https://github.com/k-k1/agent-fleet/issues/7222))
- **[チャットブリッジ]** 送信待ちに入れられなかった Discord と Slack への通知を再送 ([#7411](https://github.com/k-k1/agent-fleet/issues/7411))
- **[Console]** 狭い画面でトップバーと起動ダイアログのはみ出しを防ぎ、左ペインの残りのメニューもスクロール時に閉じる ([#7367](https://github.com/k-k1/agent-fleet/issues/7367), [#7377](https://github.com/k-k1/agent-fleet/issues/7377), [#7366](https://github.com/k-k1/agent-fleet/issues/7366), [#7239](https://github.com/k-k1/agent-fleet/issues/7239), [#7275](https://github.com/k-k1/agent-fleet/issues/7275))
- **[ターミナル]** 履歴を短くしている途中の異常終了やディスク不足で、履歴が失われる問題を修正 ([#7204](https://github.com/k-k1/agent-fleet/issues/7204))
- **[OpenCode]** メッセージのないセッションはフォークできないことを表示し、起動中に経路のサーバーが終了したら別のポートでやり直し ([#7238](https://github.com/k-k1/agent-fleet/issues/7238), [#7389](https://github.com/k-k1/agent-fleet/issues/7389))

**CLI ピン** — OpenCode 2.7.0 / Antigravity 1.6.5 / Grok Build 2.0.31

## [0.63.0](0.63.0.ja.md) — 2026-12-28

**New / Improved**

- **[アシスタント]** その日初めて開いたときに対応待ちをまとめるメインの会話と、一覧で確認できる「やること」 ([#7088](https://github.com/k-k1/agent-fleet/issues/7088))
- **[ウォッチ]** リポジトリ全体の GitHub Discussions、またはディスカッション 1 件のコメントと回答をウォッチ ([#7191](https://github.com/k-k1/agent-fleet/issues/7191))
- **[Console]** セッションやアシスタントの作業中に、スピナーの代わりにドット絵の猫を表示。設定でオフにできる ([#7263](https://github.com/k-k1/agent-fleet/issues/7263))
- **[サインイン]** サインイン方法のクライアントシークレットの有効期限をテナント管理者に通知 ([#7002](https://github.com/k-k1/agent-fleet/issues/7002))
- **[ecs-ec2]** メンバーのマシンやテナントのデフォルトを 1 つの一覧から選択 ([#7137](https://github.com/k-k1/agent-fleet/issues/7137))
- **[ミラー]** 自動通知を表示言語の短いカードで表示 ([#6953](https://github.com/k-k1/agent-fleet/issues/6953))
- **[Console]** 「稼働中」ビューのスペース見出しから起動 ([#7157](https://github.com/k-k1/agent-fleet/issues/7157))
- **[モバイル]** アクティビティバーで指を滑らせて複数のビューを続けて切り替え ([#7188](https://github.com/k-k1/agent-fleet/issues/7188))
- **[ミラー]** 折りたたんだツールのまとまりと、開始元と推定されるターンに AWS と Google Cloud の実行を表示 ([#7162](https://github.com/k-k1/agent-fleet/issues/7162), [#7205](https://github.com/k-k1/agent-fleet/issues/7205))
- **[接続]** GitLab のトークン発行リンクを、`api` スコープ付きと権限を絞ったものから選択 ([#7235](https://github.com/k-k1/agent-fleet/issues/7235))

**Fixed**

- **[Antigravity]** カードからのサインインで、Google による操作データの収集のチェックを外した状態に維持 ([#7255](https://github.com/k-k1/agent-fleet/issues/7255))
- **[Antigravity]** 初回設定の画面を検出し、バックグラウンド処理を待った自動実行を最後の回答で判定 ([#7237](https://github.com/k-k1/agent-fleet/issues/7237), [#7247](https://github.com/k-k1/agent-fleet/issues/7247))
- **[エディタ]** Firefox と Android の Chrome で、日本語などの入力中に文字とカーソル位置を保持 ([#7218](https://github.com/k-k1/agent-fleet/issues/7218))
- **[ターミナル]** キー入力の反映がときどき数秒遅れる問題を修正 ([#7069](https://github.com/k-k1/agent-fleet/issues/7069))
- **[Console]** チャット、下書き、レイアウト、未保存の変更、メモの送信、AWS のログアウトを、元のユーザーとテナントに限定 ([#7216](https://github.com/k-k1/agent-fleet/issues/7216), [#7223](https://github.com/k-k1/agent-fleet/issues/7223), [#7224](https://github.com/k-k1/agent-fleet/issues/7224), [#7241](https://github.com/k-k1/agent-fleet/issues/7241), [#7245](https://github.com/k-k1/agent-fleet/issues/7245), [#7248](https://github.com/k-k1/agent-fleet/issues/7248), [#7261](https://github.com/k-k1/agent-fleet/issues/7261), [#7265](https://github.com/k-k1/agent-fleet/issues/7265), [#7269](https://github.com/k-k1/agent-fleet/issues/7269))
- **[エージェント]** 保存が途中で止まっても、削除ロックのファイルとアシスタントの会話を書きかけにしない ([#7199](https://github.com/k-k1/agent-fleet/issues/7199))
- **[Cursor]** 入力欄が空のときに、ほかのセッションからのメッセージやスケジュールを受け付け ([#7149](https://github.com/k-k1/agent-fleet/issues/7149), [#7164](https://github.com/k-k1/agent-fleet/issues/7164))
- **[Copilot]** サブエージェントのメッセージとターンの終了を親の会話から分離 ([#7233](https://github.com/k-k1/agent-fleet/issues/7233))
- **[ミラー]** 送信待ちのメッセージに添付を表示し、再送による二重実行を防止。Pi の処理中も「今すぐ送る」に対応 ([#7006](https://github.com/k-k1/agent-fleet/issues/7006))
- **[OpenCode]** 使用量がターンの途中で早く記録される問題と、起動中のアカウント確認で最初のターンが中断される問題を修正 ([#7083](https://github.com/k-k1/agent-fleet/issues/7083), [#7127](https://github.com/k-k1/agent-fleet/issues/7127), [#7099](https://github.com/k-k1/agent-fleet/issues/7099))
- **[メモ]** 自動実行の回答とその後の回答を区別し、再開した実行をアクティビティバーの件数に追加 ([#6997](https://github.com/k-k1/agent-fleet/issues/6997), [#7159](https://github.com/k-k1/agent-fleet/issues/7159))
- **[クリーンアップ]** マージ済みのローカルブランチを再び候補に表示し、ワークツリーを元のリポジトリ内だけで再作成 ([#7229](https://github.com/k-k1/agent-fleet/issues/7229), [#7108](https://github.com/k-k1/agent-fleet/issues/7108))
- **[レビュー]** 同じリポジトリのレビューを同時に起動 ([#7178](https://github.com/k-k1/agent-fleet/issues/7178))
- **[プルリクエスト]** GitLab、Gitea、Bitbucket で閉じられたリクエストの通知が、まれに重複または欠落する問題を修正 ([#7010](https://github.com/k-k1/agent-fleet/issues/7010), [#7174](https://github.com/k-k1/agent-fleet/issues/7174))
- **[設定]** エラーの影響をその項目だけに限定 ([#7192](https://github.com/k-k1/agent-fleet/issues/7192))
- **[Console]** 左ペインのメニューを対象の行が動いたときに閉じ、狭い「稼働中」ビューにもリポジトリ名を表示 ([#7214](https://github.com/k-k1/agent-fleet/issues/7214), [#7182](https://github.com/k-k1/agent-fleet/issues/7182))
- **[Claude Code]** 停止後、ターミナルに次のプロンプトの候補が表示されていると送信できない問題を修正 ([#7307](https://github.com/k-k1/agent-fleet/issues/7307))
- **[ミラー]** 入力欄に代わってターミナルの画面が表示されている間、質問とプランのカードを無効化 ([#7262](https://github.com/k-k1/agent-fleet/issues/7262))
- **[管理]** 完了を確認できないメンバー操作を完了と表示する問題を修正 ([#7095](https://github.com/k-k1/agent-fleet/issues/7095))
- **[サインイン]** 同じアカウントを登録するリクエストが同時に届いたときのエラーを修正 ([#7290](https://github.com/k-k1/agent-fleet/issues/7290))
- **[ミラー]** チャットでマークや検索結果へ移動したあと、元の位置へ戻される問題を修正 ([#7112](https://github.com/k-k1/agent-fleet/issues/7112))
- **[Teams]** サーバーの更新中に通知を開いても、シークレットの有効期限欄と編集中の日付を保持 ([#7007](https://github.com/k-k1/agent-fleet/issues/7007))

## [0.62.0](0.62.0.ja.md) — 2026-12-26

**CLI ピン** — Claude Code 2.1.358 / Antigravity 1.6.4 / Cursor 2026.12.23-045d656 / Kiro 3.14.0 / Pi 1.12.0

**New / Improved**

- **[ターミナル]** 最大 5,000 行のスクロール、Enter コピー、シェルと SSM の複数行・長文貼り付け確認 ([#7055](https://github.com/k-k1/agent-fleet/issues/7055))
- **[Pi]** 3 つすべてのルートでファイルと画像を添付 ([#6962](https://github.com/k-k1/agent-fleet/issues/6962))
- **[セッション]** 親のスペース内に新しいフォルダを作って子セッションを起動 ([#5619](https://github.com/k-k1/agent-fleet/issues/5619))
- **[Teams]** ウォッチを 1 回承認すると、通知を処理するターンでスレッドごとに 1 回返信 ([#6900](https://github.com/k-k1/agent-fleet/issues/6900))
- **[Teams]** クライアントシークレットの有効期限をテナント管理者に通知 ([#6966](https://github.com/k-k1/agent-fleet/issues/6966))
- **[プルリクエスト]** GitLab Free とドラフトのレビュー通知、強制プッシュ後の重複通知を抑制 ([#6944](https://github.com/k-k1/agent-fleet/issues/6944), [#6945](https://github.com/k-k1/agent-fleet/issues/6945))
- **[Antigravity]** 検出した使用量上限による拒否を失敗と記録し、予約済みの再開を維持 ([#5383](https://github.com/k-k1/agent-fleet/issues/5383))

**Fixed**

- **[Cursor]** ターミナル（CLI）で 2 ターン目以降の入力と完了を検出 ([#6921](https://github.com/k-k1/agent-fleet/issues/6921))
- **[プルリクエスト]** 同じコミットの詳細に待機中の GitHub チェックがあるときの誤った成功表示を修正 ([#6464](https://github.com/k-k1/agent-fleet/issues/6464))
- **[Antigravity]** 新しい Google サインインに対応し、プランが 1 つなら自動選択、コード拒否時は理由を表示 ([#7064](https://github.com/k-k1/agent-fleet/issues/7064), [#7019](https://github.com/k-k1/agent-fleet/issues/7019))
- **[Antigravity]** 現在のサインインに対応するアカウント表示と認証情報を保持 ([#7024](https://github.com/k-k1/agent-fleet/issues/7024), [#7074](https://github.com/k-k1/agent-fleet/issues/7074))
- **[OpenCode]** Zen のみ許可された環境での既存フォルダでの起動、ターンの継続、サブエージェント完了後の使用量記録 ([#7049](https://github.com/k-k1/agent-fleet/issues/7049), [#7068](https://github.com/k-k1/agent-fleet/issues/7068), [#7100](https://github.com/k-k1/agent-fleet/issues/7100), [#6426](https://github.com/k-k1/agent-fleet/issues/6426), [#7026](https://github.com/k-k1/agent-fleet/issues/7026), [#7106](https://github.com/k-k1/agent-fleet/issues/7106))
- **[エージェント]** Pi のプロンプトと承認画面、Copilot のサインインとモデル読み込みの復旧案内 ([#6961](https://github.com/k-k1/agent-fleet/issues/6961), [#6963](https://github.com/k-k1/agent-fleet/issues/6963), [#6621](https://github.com/k-k1/agent-fleet/issues/6621), [#6996](https://github.com/k-k1/agent-fleet/issues/6996))
- **[スケジュール]** 一時停止や編集を保持し、使用量上限後の再開の重複を防止 ([#6936](https://github.com/k-k1/agent-fleet/issues/6936), [#6993](https://github.com/k-k1/agent-fleet/issues/6993), [#7030](https://github.com/k-k1/agent-fleet/issues/7030), [#6941](https://github.com/k-k1/agent-fleet/issues/6941))
- **[ミラー]** 共有ビューの履歴をセッションごとに分離し、拒否された計画を未承認のまま表示 ([#6935](https://github.com/k-k1/agent-fleet/issues/6935), [#6978](https://github.com/k-k1/agent-fleet/issues/6978), [#7039](https://github.com/k-k1/agent-fleet/issues/7039))
- **[Console]** テナントが一致しないときの起動・メモ保存を防ぎ、別アカウントと判定できた通知の詳細を非表示 ([#6929](https://github.com/k-k1/agent-fleet/issues/6929), [#6983](https://github.com/k-k1/agent-fleet/issues/6983), [#7082](https://github.com/k-k1/agent-fleet/issues/7082), [#5023](https://github.com/k-k1/agent-fleet/issues/5023), [#6910](https://github.com/k-k1/agent-fleet/issues/6910))
- **[クリーンアップ]** 関連セッションと復元できなかったブランチを表示し、削除が途中で止まったセッションの誤起動を防止 ([#7042](https://github.com/k-k1/agent-fleet/issues/7042), [#6388](https://github.com/k-k1/agent-fleet/issues/6388), [#7053](https://github.com/k-k1/agent-fleet/issues/7053), [#7087](https://github.com/k-k1/agent-fleet/issues/7087))
- **[デプロイ]** 交換先 EC2 の確認待ち、シンボリックリンク経由の Compose 保守、読み取れない復元先の検出 ([#7061](https://github.com/k-k1/agent-fleet/issues/7061), [#7029](https://github.com/k-k1/agent-fleet/issues/7029), [#7054](https://github.com/k-k1/agent-fleet/issues/7054))

## [0.61.0](0.61.0.ja.md) — 2026-12-24

**CLI ピン** — Claude Code 2.1.357 / OpenCode 2.6.7 / Codex 0.180.0 / Antigravity 1.6.3 / Muse Code 1.5.5-R11585.1 / Pi 1.11.0

**New / Improved**

- **[pi]** 新しいエージェント Pi。マネージドで、Gemini API キー、OpenAI API キー、ChatGPT サブスクリプションに対応 ([#4141](https://github.com/k-k1/agent-fleet/issues/4141), [#6763](https://github.com/k-k1/agent-fleet/issues/6763))
- **[Teams]** Microsoft Teams が正式対応に。メンションの検索、添付、チャット、書式付きの投稿 ([#6766](https://github.com/k-k1/agent-fleet/issues/6766))
- **[Teams]** 許可した 1 つの宛先に、スケジュールが確認なしで投稿 ([#6766](https://github.com/k-k1/agent-fleet/issues/6766))
- **[Teams]** チャネルをウォッチし、メンションされたら返信を用意 ([#6900](https://github.com/k-k1/agent-fleet/issues/6900))
- **[プルリクエスト]** GitLab と Gitea / Forgejo で、セッションへのフィードバック、通知、ボード、メモの待ち合わせに対応 ([#6820](https://github.com/k-k1/agent-fleet/issues/6820), [#6495](https://github.com/k-k1/agent-fleet/issues/6495))
- **[ターミナル]** シェルのプロンプトとログイン時の案内にテナントとデプロイメントを表示 ([#6860](https://github.com/k-k1/agent-fleet/issues/6860))
- **[SSH]** SSH が起動したままにする時間の確認・延長・終了と、変わったホスト鍵の承認 ([#6579](https://github.com/k-k1/agent-fleet/issues/6579))
- **[SSH]** `af-ssh-helper` 0.2.1 は URL とコマンドを 1 行ずつ表示 ([#6852](https://github.com/k-k1/agent-fleet/issues/6852))
- **[grok]** Grok Build を設定画面から更新 ([#6712](https://github.com/k-k1/agent-fleet/issues/6712))

**Fixed**

- **[エンジン]** セルフホストのエンジンの `/v1/` の API から外れる細工したパスを拒否 ([#6914](https://github.com/k-k1/agent-fleet/issues/6914))
- **[agy]** 上限での停止をチャット表示と停止中の行に表示し、新しいほうの上限に合わせて再開 ([#5383](https://github.com/k-k1/agent-fleet/issues/5383))
- **[ミラー]** 大きな編集やツールの出力を含むページを欠けずに読み込み ([#6638](https://github.com/k-k1/agent-fleet/issues/6638))
- **[計画]** 出し直された計画のカードが残り、決定済みの計画は決定済みと表示 ([#6638](https://github.com/k-k1/agent-fleet/issues/6638), [#6871](https://github.com/k-k1/agent-fleet/issues/6871))
- **[ターミナル]** Antigravity と Cursor の最初のプロンプトを配信済みと表示 ([#6639](https://github.com/k-k1/agent-fleet/issues/6639))
- **[キュー]** 待機中の項目が停止中のワークスペースで止まらず、正しい回答を使用 ([#5088](https://github.com/k-k1/agent-fleet/issues/5088), [#5036](https://github.com/k-k1/agent-fleet/issues/5036))
- **[セッション]** 作業コピーの共有の確認で、起動中のものとリンク経由のものも検出 ([#5484](https://github.com/k-k1/agent-fleet/issues/5484))
- **[SSH]** 応答しない接続が期限後もワークスペースを保持せず、停止の処理中は接続を拒否 ([#6558](https://github.com/k-k1/agent-fleet/issues/6558), [#6555](https://github.com/k-k1/agent-fleet/issues/6555))
- **[codex]** サブエージェントの使用量に親の履歴の一部を数えない ([#6746](https://github.com/k-k1/agent-fleet/issues/6746))
- **[起動]** テナントの切り替えに失敗しても下書きを元のテナントに保持 ([#6382](https://github.com/k-k1/agent-fleet/issues/6382))
- **[通知]** 複数のタブでプッシュ通知の登録がずれない ([#5101](https://github.com/k-k1/agent-fleet/issues/5101))
- **[jira]** 中継に失敗してもエラー出力を保持 ([#6844](https://github.com/k-k1/agent-fleet/issues/6844), [#6875](https://github.com/k-k1/agent-fleet/issues/6875))

## [0.60.0](0.60.0.ja.md) — 2026-12-22

**CLI ピン** — Claude Code 2.1.354 / OpenCode 2.6.6 / Grok Build 2.0.25

**New / Improved**

- **[grok]** 新しいエージェント Grok Build。マネージドとターミナル（CLI）に対応し、Cursor アカウントでサインイン ([#6110](https://github.com/k-k1/agent-fleet/issues/6110), [#6707](https://github.com/k-k1/agent-fleet/issues/6707))
- **[Teams]** Microsoft Teams（プレビュー）：セッションがチャネルとスレッドを読み、投稿ごとの承認を得て投稿 ([#6766](https://github.com/k-k1/agent-fleet/issues/6766))
- **[SSM]** `af-ssm` で、登録済みの SSM ホストの一覧と接続をどのターミナルからでも実行 ([#6775](https://github.com/k-k1/agent-fleet/issues/6775))
- **[ライセンス]** サードパーティのライセンス表示を Console とイメージに収録 ([#6681](https://github.com/k-k1/agent-fleet/issues/6681), [#6680](https://github.com/k-k1/agent-fleet/issues/6680), [#6679](https://github.com/k-k1/agent-fleet/issues/6679))
- **[SSH]** 1 台のパソコンで複数のテナントと複数の Agent Fleet のアドレスに対応 ([#6605](https://github.com/k-k1/agent-fleet/issues/6605), [#6604](https://github.com/k-k1/agent-fleet/issues/6604))
- **[SSH]** サインインのコマンド専用のコピー欄、WSL の案内、端末が失効したときの説明 ([#6637](https://github.com/k-k1/agent-fleet/issues/6637), [#6635](https://github.com/k-k1/agent-fleet/issues/6635), [#6771](https://github.com/k-k1/agent-fleet/issues/6771))
- **[AWS]** Workspace SSH のターミナルでは、`af-aws-exec` がその場でサインイン ([#6774](https://github.com/k-k1/agent-fleet/issues/6774))
- **[codex]** マネージドのセッションで、シェルコマンドやスクリプトが変えたファイルも変更ファイルに表示 ([#5333](https://github.com/k-k1/agent-fleet/issues/5333))
- **[ターミナル]** 折り返した URL も含め、リンクのコピーと開く操作に対応 ([#6752](https://github.com/k-k1/agent-fleet/issues/6752))
- **[スペース]** スペースの行からのセッション開始と、スペースのメニュー ([#6725](https://github.com/k-k1/agent-fleet/issues/6725))
- **[claude]** claude.ai のコネクタのサインイン待ちをチャット表示で案内 ([#6733](https://github.com/k-k1/agent-fleet/issues/6733))
- **[egress]** ポリシーが導入を止めたとき、ネットワークの失敗ではなくポリシーが理由だと表示 ([#3435](https://github.com/k-k1/agent-fleet/issues/3435))
- **[課題管理]** セッションの行、ボード、ウォッチで、承認待ちのワークフローを実行中や失敗と扱わない ([#6464](https://github.com/k-k1/agent-fleet/issues/6464), [#6660](https://github.com/k-k1/agent-fleet/issues/6660))

**Fixed**

- **[ターミナル]** 送信中に開いたダイアログに、送信の Enter が回答しない ([#6522](https://github.com/k-k1/agent-fleet/issues/6522), [#6649](https://github.com/k-k1/agent-fleet/issues/6649), [#6695](https://github.com/k-k1/agent-fleet/issues/6695))
- **[計画]** Console とチャットを通じて計画の決定は一度だけになり、本文なしで記録された計画も本文を表示 ([#6519](https://github.com/k-k1/agent-fleet/issues/6519), [#6528](https://github.com/k-k1/agent-fleet/issues/6528), [#6530](https://github.com/k-k1/agent-fleet/issues/6530), [#6520](https://github.com/k-k1/agent-fleet/issues/6520))
- **[プレビュー]** 認証ゲートウェイのサインイン Cookie をプレビュー中のアプリに渡さない ([#6776](https://github.com/k-k1/agent-fleet/issues/6776))
- **[ターミナル]** 起動時のプロンプトを配信済みと表示し、Copilot・Antigravity・Codex への送信の状態を正しく表示 ([#6620](https://github.com/k-k1/agent-fleet/issues/6620), [#6490](https://github.com/k-k1/agent-fleet/issues/6490), [#6770](https://github.com/k-k1/agent-fleet/issues/6770), [#6451](https://github.com/k-k1/agent-fleet/issues/6451), [#6452](https://github.com/k-k1/agent-fleet/issues/6452))
- **[使用量]** Codex のサブエージェントを数え、OpenCode のサブエージェントのターンを一度だけ数える ([#6472](https://github.com/k-k1/agent-fleet/issues/6472), [#6439](https://github.com/k-k1/agent-fleet/issues/6439), [#6476](https://github.com/k-k1/agent-fleet/issues/6476))
- **[メモ]** 状態の書き込みに失敗したあとも、キューへの差し戻しが無視されない ([#6665](https://github.com/k-k1/agent-fleet/issues/6665), [#6685](https://github.com/k-k1/agent-fleet/issues/6685), [#6714](https://github.com/k-k1/agent-fleet/issues/6714), [#6737](https://github.com/k-k1/agent-fleet/issues/6737))
- **[Console]** 開いているダイアログの背後にキー操作が届かない ([#6497](https://github.com/k-k1/agent-fleet/issues/6497), [#6657](https://github.com/k-k1/agent-fleet/issues/6657), [#6688](https://github.com/k-k1/agent-fleet/issues/6688))
- **[クリーンアップ]** シンボリックリンクが変わっても、作業コピーとスペースの削除が別の場所に及ばない ([#5327](https://github.com/k-k1/agent-fleet/issues/5327), [#5303](https://github.com/k-k1/agent-fleet/issues/5303), [#6729](https://github.com/k-k1/agent-fleet/issues/6729))
- **[左ペイン]** 自動実行の開閉を保ち、リンク経由のワークツリーを表示でき、削除した LFS の行がすぐ消える ([#6505](https://github.com/k-k1/agent-fleet/issues/6505), [#6654](https://github.com/k-k1/agent-fleet/issues/6654), [#6498](https://github.com/k-k1/agent-fleet/issues/6498), [#6619](https://github.com/k-k1/agent-fleet/issues/6619))
- **[Console]** 下書きの画像、復元後の再開時刻、保存済みクエリ、キューの接続の案内、`bkt` のエラー出力 ([#6516](https://github.com/k-k1/agent-fleet/issues/6516), [#6487](https://github.com/k-k1/agent-fleet/issues/6487), [#6380](https://github.com/k-k1/agent-fleet/issues/6380), [#6529](https://github.com/k-k1/agent-fleet/issues/6529), [#6540](https://github.com/k-k1/agent-fleet/issues/6540))

## [0.59.0](0.59.0.ja.md) — 2026-12-20

**CLI ピン** — Claude Code 2.1.353 / OpenCode 2.6.5 / Codex 0.179.0 / Copilot 1.0.129 / Antigravity 1.6.1 / Kiro 3.13.0 / Muse 1.5.1-R11278.1

**New / Improved**

- **[SSH]** Workspace SSH（プレビュー）：`af-ssh-helper` を使い、HTTPS 経由で `ssh`・`sftp`・デスクトップのエージェントアプリからワークスペースに接続。デプロイメントとテナントのスイッチで有効化 ([#6183](https://github.com/k-k1/agent-fleet/issues/6183), [#6543](https://github.com/k-k1/agent-fleet/issues/6543), [#6544](https://github.com/k-k1/agent-fleet/issues/6544), [#6545](https://github.com/k-k1/agent-fleet/issues/6545), [#6551](https://github.com/k-k1/agent-fleet/issues/6551), [#6564](https://github.com/k-k1/agent-fleet/issues/6564))
- **[SSH]** ヘルパーのインストールコマンドとサインイン済み端末を表示する設定タブと、ヘルパー独自のリリース ([#6546](https://github.com/k-k1/agent-fleet/issues/6546), [#6624](https://github.com/k-k1/agent-fleet/issues/6624), [#6561](https://github.com/k-k1/agent-fleet/issues/6561), [#6562](https://github.com/k-k1/agent-fleet/issues/6562), [#6593](https://github.com/k-k1/agent-fleet/issues/6593))
- **[ウォッチ]** GitHub・Bitbucket Cloud・Jira Cloud のサーバーエラーに、回復を待つ `status` ウォッチを案内 ([#5209](https://github.com/k-k1/agent-fleet/issues/5209), [#6532](https://github.com/k-k1/agent-fleet/issues/6532))
- **[モデルアクセス]** 提供の経路の予算を使い切ってエージェントが使えなくなった理由を、選べるすべての場所で表示 ([#6333](https://github.com/k-k1/agent-fleet/issues/6333), [#6428](https://github.com/k-k1/agent-fleet/issues/6428), [#6436](https://github.com/k-k1/agent-fleet/issues/6436))
- **[一覧]** 判断のあとにプルリクエストが更新されると、マージ待ちのカードをレーンから外す ([#6078](https://github.com/k-k1/agent-fleet/issues/6078))
- **[ワークツリー]** LFS のオブジェクトを一部ダウンロードできなくても、ポインターのままワークツリーを作成 ([#6041](https://github.com/k-k1/agent-fleet/issues/6041))

**Fixed**

- **[チャット連携]** 計画のボタンは自分の計画だけを決め、却下で承認せず、却下直後の返信も届く ([#6454](https://github.com/k-k1/agent-fleet/issues/6454), [#6462](https://github.com/k-k1/agent-fleet/issues/6462), [#6483](https://github.com/k-k1/agent-fleet/issues/6483))
- **[claude]** ログインの更新中にセッションを停止してもワークスペースがサインアウトしない ([#6442](https://github.com/k-k1/agent-fleet/issues/6442), [#6447](https://github.com/k-k1/agent-fleet/issues/6447))
- **[ターミナル]** 失われることがあった OpenCode・Copilot・Kiro への送信を、届けるか理由を添えて拒否 ([#6398](https://github.com/k-k1/agent-fleet/issues/6398), [#6432](https://github.com/k-k1/agent-fleet/issues/6432), [#6412](https://github.com/k-k1/agent-fleet/issues/6412), [#6455](https://github.com/k-k1/agent-fleet/issues/6455), [#6456](https://github.com/k-k1/agent-fleet/issues/6456), [#6408](https://github.com/k-k1/agent-fleet/issues/6408), [#6400](https://github.com/k-k1/agent-fleet/issues/6400), [#6431](https://github.com/k-k1/agent-fleet/issues/6431), [#6409](https://github.com/k-k1/agent-fleet/issues/6409))
- **[opencode]** 遅れて現れたサブエージェントのターンを一度だけ数える ([#6413](https://github.com/k-k1/agent-fleet/issues/6413), [#6438](https://github.com/k-k1/agent-fleet/issues/6438))
- **[モデルアクセス]** 経路を制限しているときのエージェントの選択は実行できるものだけを出し、壊れた保存済みのデフォルトを指摘 ([#6436](https://github.com/k-k1/agent-fleet/issues/6436), [#6449](https://github.com/k-k1/agent-fleet/issues/6449), [#6510](https://github.com/k-k1/agent-fleet/issues/6510))
- **[課題管理]** 承認待ちのワークフローを失敗と扱わず、実行中のチェックを数え、GitLab／Gitea のレビューで未取得のブランチも表示 ([#6460](https://github.com/k-k1/agent-fleet/issues/6460), [#6401](https://github.com/k-k1/agent-fleet/issues/6401), [#6402](https://github.com/k-k1/agent-fleet/issues/6402), [#6394](https://github.com/k-k1/agent-fleet/issues/6394))
- **[スケジュール]** 古い画面からの保存を拒否し、遅い再読み込みで行の操作が元に戻って見えない ([#5492](https://github.com/k-k1/agent-fleet/issues/5492), [#4920](https://github.com/k-k1/agent-fleet/issues/4920))
- **[メモ]** 入力欄の画像がほかの場所での片付けで消えず、テナントごとに保持 ([#5013](https://github.com/k-k1/agent-fleet/issues/5013), [#6468](https://github.com/k-k1/agent-fleet/issues/6468), [#6470](https://github.com/k-k1/agent-fleet/issues/6470), [#6503](https://github.com/k-k1/agent-fleet/issues/6503))
- **[クリーンアップ]** Git や SVN の状態を読めなかった作業コピーを安全と扱わず、フォルダ名に `@` があっても SVN が動く ([#4874](https://github.com/k-k1/agent-fleet/issues/4874), [#6469](https://github.com/k-k1/agent-fleet/issues/6469), [#6481](https://github.com/k-k1/agent-fleet/issues/6481))
- **[セッション]** 予約済みの再開の前にアーカイブせず、絞り込みで無関係の実行にチェックを入れず、移動した自動実行を表示し続ける ([#5483](https://github.com/k-k1/agent-fleet/issues/5483), [#5729](https://github.com/k-k1/agent-fleet/issues/5729), [#5433](https://github.com/k-k1/agent-fleet/issues/5433))
- **[Console]** Bitbucket のクローズを取りこぼさず、処理中のダイアログにフォーカスを留め、返信の候補チップから Tab で進める ([#5977](https://github.com/k-k1/agent-fleet/issues/5977), [#5582](https://github.com/k-k1/agent-fleet/issues/5582), [#6323](https://github.com/k-k1/agent-fleet/issues/6323))

## [0.58.0](0.58.0.ja.md) — 2026-12-16

**CLI ピン** — Claude Code 2.1.348 / Codex 0.178.0 / Copilot 1.0.127 / Antigravity 1.5.32 / Cursor 2026.12.15-99da7c2 / Kiro 3.11.0 / rtk 1.4.0

**New / Improved**

- **[課題管理]** GitLab と Gitea／Forgejo の項目を一覧に表示し、検索、コメント、マージ、セッション開始、レビュー、自動実行に対応 ([#6297](https://github.com/k-k1/agent-fleet/issues/6297), [#6351](https://github.com/k-k1/agent-fleet/issues/6351))
- **[git]** GitLab と Gitea／Forgejo のマージリクエストの状態をセッション行に表示し、ウォッチとセッションへの紐づけに対応 ([#6293](https://github.com/k-k1/agent-fleet/issues/6293), [#6295](https://github.com/k-k1/agent-fleet/issues/6295), [#6296](https://github.com/k-k1/agent-fleet/issues/6296))
- **[ワークスペース]** 認証済みの GitLab／Gitea・Forgejo 用 CLI（`glab` と `tea`）を同梱 ([#6294](https://github.com/k-k1/agent-fleet/issues/6294))
- **[codex]** 待機中の子セッションの報告を実行中のターンに渡し、Codex が断った報告をキューに戻せる ([#6200](https://github.com/k-k1/agent-fleet/issues/6200), [#6226](https://github.com/k-k1/agent-fleet/issues/6226))
- **[codex]** デフォルトでの起動に使われるモデル名を表示し、一覧にないモデルや提供終了予定のモデルを警告 ([#5640](https://github.com/k-k1/agent-fleet/issues/5640), [#5645](https://github.com/k-k1/agent-fleet/issues/5645), [#6273](https://github.com/k-k1/agent-fleet/issues/6273))
- **[モデルアクセス]** デプロイ提供の Bedrock ルートでモデルの選択、残り予算の表示、AWS の価格表に基づく単価、長い応答待ちに対応 ([#6256](https://github.com/k-k1/agent-fleet/issues/6256), [#6262](https://github.com/k-k1/agent-fleet/issues/6262), [#6332](https://github.com/k-k1/agent-fleet/issues/6332))
- **[セッション]** セッションのメニューから作業ディレクトリと作業フォルダを開く ([#6370](https://github.com/k-k1/agent-fleet/issues/6370))
- **[MCP]** おすすめ一覧の署名の確認と取得状況の表示 ([#6122](https://github.com/k-k1/agent-fleet/issues/6122), [#6172](https://github.com/k-k1/agent-fleet/issues/6172))
- **[メモリ]** スペースのメモリをバンドルから復元し、ネイティブメモリを取り込む ([#5225](https://github.com/k-k1/agent-fleet/issues/5225))
- **[ミラー]** 質問カードの選択肢の説明を全文表示 ([#6263](https://github.com/k-k1/agent-fleet/issues/6263))

**Fixed**

- **[opencode]** 起動中のターミナル（CLI）に送ったプロンプトは失われず、準備を待つか、送信せずに知らせる ([#6368](https://github.com/k-k1/agent-fleet/issues/6368))
- **[opencode]** Bedrock ルートや OpenCode 未接続のターミナル（CLI）でも、チャット表示に回答を表示 ([#6404](https://github.com/k-k1/agent-fleet/issues/6404))
- **[copilot]** ターミナル（CLI）が GitHub 接続でサインインできる ([#6407](https://github.com/k-k1/agent-fleet/issues/6407))
- **[自動実行]** エージェントが実行できないモデルを指定したメッセージだけを理由付きで保留 ([#6335](https://github.com/k-k1/agent-fleet/issues/6335), [#4864](https://github.com/k-k1/agent-fleet/issues/4864), [#6211](https://github.com/k-k1/agent-fleet/issues/6211))
- **[セッション]** 利用上限後の再開を二重に予約せず、作業の再開まで予約を保持 ([#5217](https://github.com/k-k1/agent-fleet/issues/5217), [#6219](https://github.com/k-k1/agent-fleet/issues/6219), [#5807](https://github.com/k-k1/agent-fleet/issues/5807))
- **[Console]** 起動ダイアログで使えない「デフォルト」を選択肢から外し、モデルがないルートではその旨を表示 ([#6270](https://github.com/k-k1/agent-fleet/issues/6270), [#6054](https://github.com/k-k1/agent-fleet/issues/6054))
- **[MCP]** 完了処理中のサインインを失敗と表示せず、名前の衝突をより広く検出し、特殊な書き方の Codex の設定ファイルを変更しない ([#6016](https://github.com/k-k1/agent-fleet/issues/6016), [#6015](https://github.com/k-k1/agent-fleet/issues/6015), [#6155](https://github.com/k-k1/agent-fleet/issues/6155), [#6208](https://github.com/k-k1/agent-fleet/issues/6208))
- **[ワークツリー]** 以前の版で作成したセッションにも作業コピーの削除を表示 ([#6230](https://github.com/k-k1/agent-fleet/issues/6230))
- **[ミラー]** チャットの入力中に Tab を押しても入力欄に留まる ([#6321](https://github.com/k-k1/agent-fleet/issues/6321))

## [0.57.0](0.57.0.ja.md) — 2026-12-13

**CLI ピン** — Claude Code 2.1.346 / OpenCode 2.5.1 / Codex 0.177.3 / Copilot 1.0.125 / Antigravity 1.5.30 / Cursor 2026.12.10-bbb5732 / Kiro 3.10.2

**New / Improved**

- **[MCP]** カタログからの検索・追加・確認、版を固定したテナント配布、管理者が選ぶおすすめ一覧 ([#6081](https://github.com/k-k1/agent-fleet/issues/6081))
- **[git]** GitLab.com、自社運用の GitLab、Gitea、Forgejo でリポジトリの一覧表示と HTTPS での Git 操作 ([#5793](https://github.com/k-k1/agent-fleet/issues/5793))
- **[運用・監視]** アシスタントとセッションで読み取り専用の Zabbix 5.0 と 5.2 の接続 ([#6132](https://github.com/k-k1/agent-fleet/issues/6132))
- **[ec2-single]** Graviton に対応し、既定の VPC の事前確認とホストゾーンのルート指定が可能に ([#6173](https://github.com/k-k1/agent-fleet/issues/6173), [#6170](https://github.com/k-k1/agent-fleet/issues/6170), [#6168](https://github.com/k-k1/agent-fleet/issues/6168))
- **[Console]** コマンドパレットや一覧で複数の語に一致する項目を探し、指定した語に一致する項目を除外 ([#6138](https://github.com/k-k1/agent-fleet/issues/6138))
- **[セッション]** セッションのメニューから作業コピーの削除を開く ([#6181](https://github.com/k-k1/agent-fleet/issues/6181))
- **[ミラー]** 折りたたまれた長いプロンプトをその場で展開 ([#6152](https://github.com/k-k1/agent-fleet/issues/6152))
- **[ワークスペース]** Compose は Go と Rust を同梱し、ECS は個別インストールに対応 ([#6116](https://github.com/k-k1/agent-fleet/issues/6116), [#6186](https://github.com/k-k1/agent-fleet/issues/6186))
- **[compose]** 同梱 Caddy をプロファイルで起動し、インストーラーで外部 TLS を選択できる ([#6193](https://github.com/k-k1/agent-fleet/issues/6193))

**Fixed**

- **[ミラー]** Codex の分岐元の履歴を表示し、送信を確認できなかったプロンプトを手動で再送できる ([#6195](https://github.com/k-k1/agent-fleet/issues/6195), [#5589](https://github.com/k-k1/agent-fleet/issues/5589), [#6150](https://github.com/k-k1/agent-fleet/issues/6150))
- **[claude]** 拒否の後も後続の許可カードを操作でき、ターミナル（CLI）の確認はターミナルで回答する ([#6111](https://github.com/k-k1/agent-fleet/issues/6111), [#6114](https://github.com/k-k1/agent-fleet/issues/6114))
- **[ウォッチ]** 一時的な起動拒否を再試行し、起動の断念を通知し、未消化の起動予約の上限を守る ([#6079](https://github.com/k-k1/agent-fleet/issues/6079), [#6164](https://github.com/k-k1/agent-fleet/issues/6164), [#6177](https://github.com/k-k1/agent-fleet/issues/6177))
- **[運用・監視]** 起動設定に指定した接続が削除されるとエラーを返す ([#6139](https://github.com/k-k1/agent-fleet/issues/6139))
- **[MCP]** Codex と OpenCode で既存の MCP サーバー名との衝突をより広く検出 ([#6073](https://github.com/k-k1/agent-fleet/issues/6073))
- **[セキュリティ]** 開発用認証での公開リクエストを拒否し、Go のネットワークライブラリを更新 ([#6188](https://github.com/k-k1/agent-fleet/issues/6188), [#6159](https://github.com/k-k1/agent-fleet/issues/6159))

## [0.56.0](0.56.0.ja.md) — 2026-12-09

**CLI ピン** — OpenCode 2.5.0 / Codex 0.175.0 / Copilot 1.0.123 / Antigravity 1.5.27 / Kiro 3.10.0 / Muse 1.4.28-R10562.1

**New / Improved**

- **[稼働中]** 作業項目をレーン別に表示し、プロジェクトで絞り込み、レーンの折りたたみ、セッションの手動紐づけ ([#5054](https://github.com/k-k1/agent-fleet/issues/5054), [#6070](https://github.com/k-k1/agent-fleet/issues/6070), [#6060](https://github.com/k-k1/agent-fleet/issues/6060))
- **[運用・監視]** Grafana・CloudWatch・AWS の接続をラベル付きで複数登録し、アシスタントごとに選択 ([#5778](https://github.com/k-k1/agent-fleet/issues/5778))
- **[ec2-single]** CloudShell から単体 EC2 の一時停止・再開・削除 ([#5993](https://github.com/k-k1/agent-fleet/issues/5993))
- **[MCP]** OAuth で接続済みのサーバーに再サインインし、呼び出しの拒否は要対応と表示 ([#6006](https://github.com/k-k1/agent-fleet/issues/6006))
- **[MCP]** 出どころのバッジとテナントのポリシーを返す MCP カタログ検索 API を任意で有効化 ([#6081](https://github.com/k-k1/agent-fleet/issues/6081))
- **[セッション]** 同じ種類のエージェントの新しいセッションにメモ付きで移動。従来の引き継ぎメニュー項目は終了 ([#6037](https://github.com/k-k1/agent-fleet/issues/6037), [#6038](https://github.com/k-k1/agent-fleet/issues/6038))
- **[リポジトリ]** 取り込み進捗を上部に固定し、クローン失敗の理由を明確に。Git LFS ファイルを取得できなくてもクローンを保持 ([#6034](https://github.com/k-k1/agent-fleet/issues/6034), [#6035](https://github.com/k-k1/agent-fleet/issues/6035), [#6036](https://github.com/k-k1/agent-fleet/issues/6036))
- **[ワークスペース]** 既定の Node.js が 24 LTS に。Go・クラウド・Bitbucket・運用 MCP のツールも更新 ([#6097](https://github.com/k-k1/agent-fleet/issues/6097))

**Fixed**

- **[opencode]** 起動できるか正しく表示し、遅れて届く Bedrock のモデル一覧と自前の接続状態を反映 ([#4977](https://github.com/k-k1/agent-fleet/issues/4977), [#5265](https://github.com/k-k1/agent-fleet/issues/5265), [#6010](https://github.com/k-k1/agent-fleet/issues/6010), [#6023](https://github.com/k-k1/agent-fleet/issues/6023))
- **[ワークツリー]** 作業コピーの削除がリンク経由の Git ディレクトリに対応し、マネージドのセッションを止めて復元に備える ([#5639](https://github.com/k-k1/agent-fleet/issues/5639), [#6002](https://github.com/k-k1/agent-fleet/issues/6002), [#5601](https://github.com/k-k1/agent-fleet/issues/5601), [#6017](https://github.com/k-k1/agent-fleet/issues/6017))
- **[ウォッチ]** ステータスのウォッチで復旧を取りこぼさず、古い PR の読み取りで新しい更新が隠れない ([#5216](https://github.com/k-k1/agent-fleet/issues/5216), [#5317](https://github.com/k-k1/agent-fleet/issues/5317))
- **[予約]** 実行開始と重なった予約を保持し、編集で実行済みの枠を再利用しない ([#5777](https://github.com/k-k1/agent-fleet/issues/5777), [#5998](https://github.com/k-k1/agent-fleet/issues/5998))
- **[Console]** ファイルリンクをファイルビューで開き、一覧の再読み込みでもメモの下書きが残り、ギャラリーの位置が戻る ([#6019](https://github.com/k-k1/agent-fleet/issues/6019), [#4990](https://github.com/k-k1/agent-fleet/issues/4990), [#5003](https://github.com/k-k1/agent-fleet/issues/5003), [#6031](https://github.com/k-k1/agent-fleet/issues/6031))
- **[配備]** 配備全体でリリース通知をオフにすると閉じ、サインアウトを挟んでも既読の版を保持 ([#5808](https://github.com/k-k1/agent-fleet/issues/5808))
- **[compose]** インストーラのダウンロードだけの再実行で既存の `.env` を保持し、不正な設定値を拒否 ([#5797](https://github.com/k-k1/agent-fleet/issues/5797))

## [0.55.0](0.55.0.ja.md) — 2026-12-06

**CLI ピン** — Claude Code 2.1.337 / OpenCode 2.4.5 / Codex 0.174.0 / Copilot 1.0.121 / Antigravity 1.5.25 / Cursor 2026.12.04-3564be9 / Kiro 3.8.2

**New / Improved**

- **[ウォッチ]** GitHub の Issue（`issue.closed`・`issue.reopened`・`issue.labeled`）と Jira のチケット（`jira.status.changed`・`jira.resolved`・`PROJ-12:done`）をウォッチ ([#5801](https://github.com/k-k1/agent-fleet/issues/5801), [#5840](https://github.com/k-k1/agent-fleet/issues/5840))
- **[ECS]** AWS CloudShell から `install-ecs.sh pause`・`resume`・`teardown`。`--yes` なしの `pause`・`teardown` は計画だけ、ターミナルでは削除の前にドメイン名を入力 ([#5931](https://github.com/k-k1/agent-fleet/issues/5931))
- **[ECS]** 削除で NAT の Elastic IP を残す（`--release-nat-eip` か質問に「いいえ」で解放）。`install-ecs.sh` で作り直すと、空いていればその IP を使い直す ([#5878](https://github.com/k-k1/agent-fleet/issues/5878), [#5982](https://github.com/k-k1/agent-fleet/issues/5982))
- **[Console]** Docker Compose でもアカウントメニューに動いているリリース。リリースのビルドはコミットも示す ([#5812](https://github.com/k-k1/agent-fleet/issues/5812))
- **[配備]** `standup.sh`・`release-ecr.sh`・エンジンのイメージの手順・CloudShell のインストーラは ECR のログインを `~/.docker/config.json` に残さない ([#5879](https://github.com/k-k1/agent-fleet/issues/5879), [#5940](https://github.com/k-k1/agent-fleet/issues/5940))
- **[Console]** 日本語のラベルを 1 つの用語集にそろえ、利用ガイドを一貫した書き方に改めた ([#5839](https://github.com/k-k1/agent-fleet/issues/5839), [#5842](https://github.com/k-k1/agent-fleet/issues/5842))
- **[ワークスペース]** AWS CLI 2.43.3

**Fixed**

- **[codex]** Codex 0.173 のセッションが Agent Fleet のツールなしで始まっていた。Agent Fleet の MCP サーバーの起動に失敗したら、動いているマネージドのセッションと親に知らせる ([#5803](https://github.com/k-k1/agent-fleet/issues/5803), [#5835](https://github.com/k-k1/agent-fleet/issues/5835))
- **[ウォッチ]** 状態の一時的な読み取り失敗でウォッチとタイマーが消えない。新しいタグのウォッチがタグを隠さない。知らせていないウォッチのせいで組み込みの PR の通知（チェックの失敗、準備完了）が落ちない ([#5819](https://github.com/k-k1/agent-fleet/issues/5819), [#5924](https://github.com/k-k1/agent-fleet/issues/5924), [#5958](https://github.com/k-k1/agent-fleet/issues/5958), [#5980](https://github.com/k-k1/agent-fleet/issues/5980), [#5983](https://github.com/k-k1/agent-fleet/issues/5983))
- **[起動導線]** 保存した既定のモデル経路が反映される前に起動を送らない ([#5953](https://github.com/k-k1/agent-fleet/issues/5953))
- **[MCP]** 一時的な読み取り失敗でその日の MCP 呼び出し数が空にならない ([#5788](https://github.com/k-k1/agent-fleet/issues/5788))
- **[compose]** `backup.sh`・`restore.sh` は `.env` をデータとして読む。`update.sh` は運用者が設定した `COMPOSE_FILE` を記録済みのファイルの一覧より優先。`restore.sh` が大きなアーカイブで 141 で止まらない ([#5815](https://github.com/k-k1/agent-fleet/issues/5815), [#5817](https://github.com/k-k1/agent-fleet/issues/5817), [#5923](https://github.com/k-k1/agent-fleet/issues/5923), [#5935](https://github.com/k-k1/agent-fleet/issues/5935), [#5828](https://github.com/k-k1/agent-fleet/issues/5828))
- **[ECS]** 削除は Control Plane のタスクが止まるのを待つ（確かめられなければ再実行を促す）。retain では `--purge-retained` が以前の削除で残ったファイルシステムも消す。`install-ecs.sh` のアップグレードで「No such file」を出さない ([#5875](https://github.com/k-k1/agent-fleet/issues/5875), [#5877](https://github.com/k-k1/agent-fleet/issues/5877), [#5874](https://github.com/k-k1/agent-fleet/issues/5874))
- **[ecs-ec2]** スロットに送るホームのコマンドに制限時間。遅れて届いたら何もしない ([#5648](https://github.com/k-k1/agent-fleet/issues/5648))

## [0.54.0](0.54.0.ja.md) — 2026-12-04

**CLI ピン** — Claude Code 2.1.336 / OpenCode 2.4.4 / Codex 0.173.0 / Copilot 1.0.120 / Antigravity 1.5.23

**New / Improved**

- **[配備]** `install-ecs.sh` が AWS CloudShell から ECS と ec2-single を作成・アップグレード。`standup.sh --params-dir` で ECS の初回構築を例のファイルから始められる ([#5782](https://github.com/k-k1/agent-fleet/issues/5782), [#5787](https://github.com/k-k1/agent-fleet/issues/5787), [#5743](https://github.com/k-k1/agent-fleet/issues/5743))
- **[compose]** Linux では `install-compose.sh` が `.env` を書く。`./update.sh` で 1 コマンドのアップグレード（バックアップ、`--dry-run`） ([#5786](https://github.com/k-k1/agent-fleet/issues/5786), [#5785](https://github.com/k-k1/agent-fleet/issues/5785))
- **[配備]** 新しいリリースが出ると配備管理者に Console で通知（管理 → 配備全体 → 新リリースの通知） ([#5784](https://github.com/k-k1/agent-fleet/issues/5784))
- **[mcp]** 設定 → ワークスペースに日ごと・サーバーごとの MCP 呼び出し数、テナント設定 → 運用に全メンバー分。OAuth のサーバーにメンバーごとの 1 日の呼び出し上限 ([#5629](https://github.com/k-k1/agent-fleet/issues/5629), [#5630](https://github.com/k-k1/agent-fleet/issues/5630), [#5631](https://github.com/k-k1/agent-fleet/issues/5631))
- **[ターミナル]** カードにコマンド・フォルダまたは SSM のプロファイルと最終使用。シェルと SSM ログインを複製 ([#5773](https://github.com/k-k1/agent-fleet/issues/5773), [#5772](https://github.com/k-k1/agent-fleet/issues/5772))
- **[claude]** コンテキストのゲージが約 40 万トークンの自動圧縮に追従。設定をオフにすると圧縮点は約 100 万トークンに戻る ([#5770](https://github.com/k-k1/agent-fleet/issues/5770))
- **[セッション]** 上限で締めくくった Claude のターンも再開を予約。届かなかった再開はすぐには予約し直さない ([#5691](https://github.com/k-k1/agent-fleet/issues/5691), [#5693](https://github.com/k-k1/agent-fleet/issues/5693), [#5806](https://github.com/k-k1/agent-fleet/issues/5806))
- **[PR フィードバック]** 新しいリンクを最初に読む前に閉じた PR、再オープン後にまた閉じた PR を通知 ([#5658](https://github.com/k-k1/agent-fleet/issues/5658), [#5713](https://github.com/k-k1/agent-fleet/issues/5713))
- **[oauth]** Bitbucket・Jira のトークン交換の失敗を、プロバイダーのエラーとともにログに記録 ([#4976](https://github.com/k-k1/agent-fleet/issues/4976), [#5704](https://github.com/k-k1/agent-fleet/issues/5704))
- **[ワークスペース]** 共有のホームで、セッション一覧と記憶のスナップショットが読むファイルを削減 ([#5751](https://github.com/k-k1/agent-fleet/issues/5751), [#5752](https://github.com/k-k1/agent-fleet/issues/5752))
- **[イメージ]** AWS CLI 2.43.2、GitHub CLI 2.106.1、mcp-grafana 2.5.0、Chromium 156.0.8078.129。gitleaks と npm の tar を修正。DOMPurify 3.5.1 ([#5680](https://github.com/k-k1/agent-fleet/issues/5680), [#5681](https://github.com/k-k1/agent-fleet/issues/5681))

**Fixed**

- **[メモの自動実行]** 止まった実行が「不明」のまま枠を占めない。実行履歴で「終了」 ([#5816](https://github.com/k-k1/agent-fleet/issues/5816))
- **[セッション]** アーカイブしたセッションは開始できない。アーカイブ・移動・開始と重なった復元はその旨を伝える。ごみ箱の削除が復元と競合しない ([#5590](https://github.com/k-k1/agent-fleet/issues/5590), [#5718](https://github.com/k-k1/agent-fleet/issues/5718), [#5414](https://github.com/k-k1/agent-fleet/issues/5414))
- **[稼働中]** 一括アーカイブのダイアログで、別のタブで復元したセッションを表示し続ける ([#5607](https://github.com/k-k1/agent-fleet/issues/5607), [#5702](https://github.com/k-k1/agent-fleet/issues/5702))
- **[muse]** カードにそのターンの本当の回答。**[agy]** 再開はチャットに出ているモデルを使う ([#5535](https://github.com/k-k1/agent-fleet/issues/5535), [#5722](https://github.com/k-k1/agent-fleet/issues/5722), [#5538](https://github.com/k-k1/agent-fleet/issues/5538))
- **[メモ]** 答えが失われた送信の再送は、その間に消したメモを除く。実行の回答の読み取りがワークスペースのアップグレードで壊れない ([#5024](https://github.com/k-k1/agent-fleet/issues/5024), [#5415](https://github.com/k-k1/agent-fleet/issues/5415), [#5728](https://github.com/k-k1/agent-fleet/issues/5728))
- **[セッション]** シンボリックリンク経由のセッションは作業コピーの下に。親の分からない worktree のファイルもリポジトリを選んでキューへ。遅れた起動が新しい下書きを消さない。スクリーンリーダーにツリーの階層 ([#5267](https://github.com/k-k1/agent-fleet/issues/5267), [#5612](https://github.com/k-k1/agent-fleet/issues/5612), [#5604](https://github.com/k-k1/agent-fleet/issues/5604), [#5622](https://github.com/k-k1/agent-fleet/issues/5622), [#5679](https://github.com/k-k1/agent-fleet/issues/5679))
- **[compose]** 自前のプロキシの配備で `backup.sh` が動いているデータベースをアーカイブしない ([#5767](https://github.com/k-k1/agent-fleet/issues/5767))
- **[worktree]** 読み取り中に git のメタデータが変わった作業コピーを誤って置かない。断った共有は確認できなかったと伝える ([#5615](https://github.com/k-k1/agent-fleet/issues/5615), [#5616](https://github.com/k-k1/agent-fleet/issues/5616), [#5489](https://github.com/k-k1/agent-fleet/issues/5489))

## [0.53.0](0.53.0.ja.md) — 2026-12-02

**CLI ピン** — Claude Code 2.1.334 / OpenCode 2.4.3 / Copilot 1.0.118 / Antigravity 1.5.21 / Cursor 2026.12.01-2cce722 / Kiro 3.8.1 / rtk 1.3.0

**New / Improved**

- **[claude]** テレメトリのゲート変数を付けずに起動し、MCP のスキルと Remote Control が使える。利用状況のテレメトリは `AF_WS_CLAUDE_KEEP_TELEMETRY_GATES=1` で止める（アップグレード手順） ([#5632](https://github.com/k-k1/agent-fleet/issues/5632))
- **[使用量]** 設定 > サブスク使用量が、アカウントごとの上限の枠を時間に沿って描く（リセットの印、呼び名、予測） ([#5626](https://github.com/k-k1/agent-fleet/issues/5626), [#5662](https://github.com/k-k1/agent-fleet/issues/5662))
- **[セッション]** リポジトリの見出しとセッションのメニューから、ワークツリーの停止中セッションをアーカイブ ([#5354](https://github.com/k-k1/agent-fleet/issues/5354))
- **[スペース]** 開始画面の「場所」からスペースを削除。子のスペースは親の下に入れ子表示 ([#5120](https://github.com/k-k1/agent-fleet/issues/5120), [#5620](https://github.com/k-k1/agent-fleet/issues/5620))
- **[aws]** ワークスペースバーのポップオーバーで SSO プロファイルごとに「コンソールを開く」 ([#5569](https://github.com/k-k1/agent-fleet/issues/5569))
- **[セッション]** Muse と Antigravity のカードに最後の回答、モデル、経過時間 ([#5355](https://github.com/k-k1/agent-fleet/issues/5355))
- **[mcp]** 運用 MCP の `create_session` に `space` を追加 ([#5220](https://github.com/k-k1/agent-fleet/issues/5220))
- **[agy]** Error ID 行付き・閉じられる通知の下の上限バナーを認識。固定モデルを Gemini 3.8 Flash から移し、廃止された固定モデルから切り替え ([#5379](https://github.com/k-k1/agent-fleet/issues/5379), [#5528](https://github.com/k-k1/agent-fleet/issues/5528), [#5572](https://github.com/k-k1/agent-fleet/issues/5572), [#5655](https://github.com/k-k1/agent-fleet/issues/5655), [#5663](https://github.com/k-k1/agent-fleet/issues/5663))
- **[codex]** 「既定」の起動に、Codex の設定から引き継ぐモデルと推論の強さを表示 ([#4590](https://github.com/k-k1/agent-fleet/issues/4590))
- **[ミラー]** ループバックのリンクの通常クリックで軽量プレビュー、画像のパスはライトボックス（ない画面ではファイルのペイン） ([#5524](https://github.com/k-k1/agent-fleet/issues/5524), [#5525](https://github.com/k-k1/agent-fleet/issues/5525))
- **[mcp]** Google Workspace プリセットの定義で確認カードをオン。カードは引数の説明をやめ、太字とコードを描く。配布した定義の egress 警告をメンバーに出さない ([#5552](https://github.com/k-k1/agent-fleet/issues/5552), [#5554](https://github.com/k-k1/agent-fleet/issues/5554), [#5555](https://github.com/k-k1/agent-fleet/issues/5555))
- **[作業項目]** 保持した PR リンクを、PR フィードバックのオン・オフに関係なく順番に読む ([#5053](https://github.com/k-k1/agent-fleet/issues/5053))
- **[監査]** 検索がログ全体に及ぶ ([#5256](https://github.com/k-k1/agent-fleet/issues/5256))
- **[ワークスペース]** AWS CLI 2.43.1、Confluence CLI 2.31.4。全モジュールとイメージを Go 1.27.4 に ([#5136](https://github.com/k-k1/agent-fleet/issues/5136))

**Fixed**

- **[ecs-ec2]** スロットのその場の再起動でマウントされなかったホームを再マウント ([#5255](https://github.com/k-k1/agent-fleet/issues/5255))
- **[ワークツリー]** 削除で停止中のセッションを先にアーカイブしない。「終わった実行を片付ける」は独自の作業がない worktree を候補に出し、未確認のものは残す。作業コピーのないリポジトリの worktree の削除は拒否 ([#5606](https://github.com/k-k1/agent-fleet/issues/5606), [#5596](https://github.com/k-k1/agent-fleet/issues/5596), [#5566](https://github.com/k-k1/agent-fleet/issues/5566))
- **[ワークツリー]** リポジトリの一覧とセッションカードで worktree の親を同じ規則に（`@` のクローン、外にあるメインのコピー、bare リポジトリ） ([#5200](https://github.com/k-k1/agent-fleet/issues/5200), [#5229](https://github.com/k-k1/agent-fleet/issues/5229), [#5239](https://github.com/k-k1/agent-fleet/issues/5239), [#5562](https://github.com/k-k1/agent-fleet/issues/5562), [#5565](https://github.com/k-k1/agent-fleet/issues/5565), [#5568](https://github.com/k-k1/agent-fleet/issues/5568))
- **[スペース]** 作成中の同時開始を防止、開始フォルダをスペース内に限定、名前の変更で一覧の位置が変わらない、リンクした `~/spaces` を二重計上しない ([#5577](https://github.com/k-k1/agent-fleet/issues/5577), [#5108](https://github.com/k-k1/agent-fleet/issues/5108), [#5104](https://github.com/k-k1/agent-fleet/issues/5104), [#5242](https://github.com/k-k1/agent-fleet/issues/5242))
- **[セッション]** 通知が書きかけの入力を尊重。確認を失った Muse のターンは未確認として報告 ([#5488](https://github.com/k-k1/agent-fleet/issues/5488), [#5025](https://github.com/k-k1/agent-fleet/issues/5025))
- **[開始画面]** 遅れた起動が新しい下書きを消さない、引き継ぎはスコープ切替で停止、開始ボタンの折り返し、タッチの余白 ([#5243](https://github.com/k-k1/agent-fleet/issues/5243), [#5579](https://github.com/k-k1/agent-fleet/issues/5579), [#5254](https://github.com/k-k1/agent-fleet/issues/5254), [#5187](https://github.com/k-k1/agent-fleet/issues/5187), [#5196](https://github.com/k-k1/agent-fleet/issues/5196), [#5409](https://github.com/k-k1/agent-fleet/issues/5409))
- **[console]** 設定の読み込みが保存と重なっても新しい設定を上書きしない。既存ブランチで続けるボタンを開始ボタンと同じ条件にした ([#5157](https://github.com/k-k1/agent-fleet/issues/5157))
- **[console]** 古い一覧での折りたたみを無効に。Chrome の自動入力ポップアップを抑止 ([#5161](https://github.com/k-k1/agent-fleet/issues/5161), [#5123](https://github.com/k-k1/agent-fleet/issues/5123))
- **[opencode]** カスタムエンドポイントのみの serve が遅れた「オフ」に従う ([#4980](https://github.com/k-k1/agent-fleet/issues/4980))
- **[セキュリティ]** 改行で `=` と離れたシークレット名を隠す。キューのファイルのパスを引用 ([#4989](https://github.com/k-k1/agent-fleet/issues/4989), [#5014](https://github.com/k-k1/agent-fleet/issues/5014))

## [0.52.0](0.52.0.ja.md) — 2026-11-29

**CLI ピン** — Copilot 1.0.117 / Antigravity 1.5.20

**New / Improved**

- **[MCP]** 配布する OAuth サーバーの確認カードを Console に表示。引数の表とサーバーの文面の翻訳つき。Claude Code・OpenCode が対象 ([#5174](https://github.com/k-k1/agent-fleet/issues/5174), [#5449](https://github.com/k-k1/agent-fleet/issues/5449), [#5451](https://github.com/k-k1/agent-fleet/issues/5451))
- **[MCP]** Google Workspace プリセット: 1 つのクライアントで配布し、メンバーは 1 回のサインインで使う。管理者向けに Google の規約のガイド ([#5175](https://github.com/k-k1/agent-fleet/issues/5175), [#5177](https://github.com/k-k1/agent-fleet/issues/5177), [#5426](https://github.com/k-k1/agent-fleet/issues/5426))
- **[MCP]** 共有サインインごとに 1 枚のカード。グループに名前を付けられ、付与済みのスコープは 1 行に 1 つ ([#5448](https://github.com/k-k1/agent-fleet/issues/5448), [#5474](https://github.com/k-k1/agent-fleet/issues/5474), [#5473](https://github.com/k-k1/agent-fleet/issues/5473))
- **[メモ]** 管理者が決めるメンバーごとの自動実行の上限を「自動実行」ビューに表示 ([#5361](https://github.com/k-k1/agent-fleet/issues/5361))
- **[セッション]** 稼働中のビューで自動実行のカテゴリごとの見出しと、リポジトリの見出しの「起動」分割ボタン ([#5286](https://github.com/k-k1/agent-fleet/issues/5286), [#5356](https://github.com/k-k1/agent-fleet/issues/5356))
- **[スケジュール]** 行のメニューから送信先を開き、送信先の状態をバッジ表示、引き継ぎ先への付け替え ([#5462](https://github.com/k-k1/agent-fleet/issues/5462), [#5463](https://github.com/k-k1/agent-fleet/issues/5463), [#5298](https://github.com/k-k1/agent-fleet/issues/5298))
- **[ミラー]** PR のウォッチにタイトルと CI・マージの状態、ウォッチとバックグラウンドコマンドのパネルを畳める ([#5454](https://github.com/k-k1/agent-fleet/issues/5454), [#5455](https://github.com/k-k1/agent-fleet/issues/5455))
- **[セッション]** 別の子の作業コピーで子を起動 ([#5453](https://github.com/k-k1/agent-fleet/issues/5453))
- **[作業項目]** PR を取り直すと行・セッション一覧・ウォッチも更新、CI 実行中は詳細が自動で取り直す ([#5501](https://github.com/k-k1/agent-fleet/issues/5501), [#5502](https://github.com/k-k1/agent-fleet/issues/5502), [#5503](https://github.com/k-k1/agent-fleet/issues/5503), [#5504](https://github.com/k-k1/agent-fleet/issues/5504), [#5505](https://github.com/k-k1/agent-fleet/issues/5505), [#5514](https://github.com/k-k1/agent-fleet/issues/5514))
- **[課題管理]** Jira の作業タイプのアイコン、GitHub の「進行中」「レビュー中」 ([#5363](https://github.com/k-k1/agent-fleet/issues/5363), [#5359](https://github.com/k-k1/agent-fleet/issues/5359))
- **[agy]** ミラーでコマンド・ファイルの読み取り・MCP の呼び出しを名前付きで表示、フィードバックのアンケートを既定でオフ ([#5335](https://github.com/k-k1/agent-fleet/issues/5335), [#5496](https://github.com/k-k1/agent-fleet/issues/5496), [#5340](https://github.com/k-k1/agent-fleet/issues/5340))
- **[起動導線]** 起動後に添付のアップロードが失敗しても最初のメッセージを保留し、送り直せる ([#5279](https://github.com/k-k1/agent-fleet/issues/5279), [#5368](https://github.com/k-k1/agent-fleet/issues/5368), [#5375](https://github.com/k-k1/agent-fleet/issues/5375))
- **[ミラー]** Codex の Code Mode からの AWS 実行をそのターンに表示 ([#5337](https://github.com/k-k1/agent-fleet/issues/5337))
- **[セッション]** 1 つだけのアーカイブも確認、ごみ箱のシェルが端末の履歴を保持 ([#5357](https://github.com/k-k1/agent-fleet/issues/5357), [#5122](https://github.com/k-k1/agent-fleet/issues/5122), [#5374](https://github.com/k-k1/agent-fleet/issues/5374))
- **[ワークスペース]** AWS CLI 2.42.5、Chromium 156.0.8078.114 に更新。ビルド時に Debian のセキュリティ更新を適用し、脆弱性のある Go モジュールを更新 ([#4959](https://github.com/k-k1/agent-fleet/issues/4959), [#5376](https://github.com/k-k1/agent-fleet/issues/5376))
- **[ガイド]** 停止・再開、引き継ぎ、起動画面の「詳細」の説明を日英で改善 ([#5328](https://github.com/k-k1/agent-fleet/issues/5328), [#5422](https://github.com/k-k1/agent-fleet/issues/5422))

**Fixed**

- **[メモ]** 立ち直った前提でメモが動き、「完了を確認」、失敗した自動実行のターンを記録して通知 ([#5343](https://github.com/k-k1/agent-fleet/issues/5343), [#5339](https://github.com/k-k1/agent-fleet/issues/5339))
- **[agy]** 失敗したターンをエラー付きで報告、ターミナル（CLI）で利用上限に達したら制限解除を待つ ([#5382](https://github.com/k-k1/agent-fleet/issues/5382), [#5379](https://github.com/k-k1/agent-fleet/issues/5379))
- **[使用量]** アーカイブで利用上限後の自動再開の予約を取り消す ([#5461](https://github.com/k-k1/agent-fleet/issues/5461))
- **[メモ]** 起動直後の Claude Code のターミナル（CLI）のセッションへのメモ送信を確認 ([#5285](https://github.com/k-k1/agent-fleet/issues/5285))
- **[Codex]** 起動時の推論の強さに「設定に従う」、リポジトリごとの選択を再び記憶 ([#5338](https://github.com/k-k1/agent-fleet/issues/5338))
- **[MCP]** 無効な Google API や足りないスコープの理由を表示、追加の権限はそのサーバーの行だけ ([#5445](https://github.com/k-k1/agent-fleet/issues/5445), [#5498](https://github.com/k-k1/agent-fleet/issues/5498), [#5508](https://github.com/k-k1/agent-fleet/issues/5508), [#5447](https://github.com/k-k1/agent-fleet/issues/5447))
- **[MCP]** 中継の呼び出しが止まらない、agy の確認が必要な呼び出しはすぐ終わる、issuer の末尾スラッシュの違いでも OAuth クライアントを再利用 ([#5446](https://github.com/k-k1/agent-fleet/issues/5446), [#5486](https://github.com/k-k1/agent-fleet/issues/5486), [#5274](https://github.com/k-k1/agent-fleet/issues/5274))
- **[スペース]** 削除の途中失敗を元に戻し、復元のやり直しを安全に、作り直しの失敗時は復元を案内 ([#5122](https://github.com/k-k1/agent-fleet/issues/5122), [#5346](https://github.com/k-k1/agent-fleet/issues/5346))
- **[ターミナル]** 終了間際のセッションに接続しても素のシェルを起動しない、同じ 1 秒に終わったターンの通知を分ける ([#5304](https://github.com/k-k1/agent-fleet/issues/5304), [#5384](https://github.com/k-k1/agent-fleet/issues/5384))
- **[Console]** タイマーのウォッチは設定のタイムゾーン、自分からの共有だけでも共有セッションのビューが空白にならない ([#5324](https://github.com/k-k1/agent-fleet/issues/5324), [#5424](https://github.com/k-k1/agent-fleet/issues/5424))
- **[Console]** 質問の選択肢のコントラスト、セッションのカードのボタン、メニューのフォーカス ([#4835](https://github.com/k-k1/agent-fleet/issues/4835), [#5160](https://github.com/k-k1/agent-fleet/issues/5160), [#5103](https://github.com/k-k1/agent-fleet/issues/5103))

## [0.51.0](0.51.0.ja.md) — 2026-11-27

**CLI ピン** — OpenCode 2.4.2 / Copilot 1.0.116 / Antigravity 1.5.18

**New / Improved**

- **[スペース]** 受信箱・画像スタジオ・メモの自動実行・引き継ぎ・プランレビュー・子セッションでスペースに対応 ([#5220](https://github.com/k-k1/agent-fleet/issues/5220), [#5222](https://github.com/k-k1/agent-fleet/issues/5222), [#5223](https://github.com/k-k1/agent-fleet/issues/5223), [#5232](https://github.com/k-k1/agent-fleet/issues/5232))
- **[メモリ]** 自分のスペースでエージェントメモリのプロジェクトを共有 ([#5221](https://github.com/k-k1/agent-fleet/issues/5221))
- **[MCP]** 配布する HTTPS サーバーのスコープ指定とサインイン共有、Google Workspace の OAuth 互換性 ([#5173](https://github.com/k-k1/agent-fleet/issues/5173), [#5175](https://github.com/k-k1/agent-fleet/issues/5175))
- **[Bedrock]** 従来のデプロイ設定なしで AWS プロファイルを Claude Code・OpenCode の Bedrock 経路に利用可能 ([#3282](https://github.com/k-k1/agent-fleet/issues/3282))
- **[セッション]** 24 時間以内に停止したセッションをカードに表示し、古い停止や時刻不明の停止は件数で表示 ([#5155](https://github.com/k-k1/agent-fleet/issues/5155))
- **[スケジュール]** スケジュールの詳細から再利用セッションを開く ([#5298](https://github.com/k-k1/agent-fleet/issues/5298))
- **[ウォッチ]** GitHub と Atlassian のクラウドサービスの復旧をウォッチ ([#5204](https://github.com/k-k1/agent-fleet/issues/5204))
- **[ミラー]** セッションのウォッチに表示名とブランチ、タイマーの予定時刻をブラウザのタイムゾーンで表示 ([#5305](https://github.com/k-k1/agent-fleet/issues/5305), [#5324](https://github.com/k-k1/agent-fleet/issues/5324))
- **[ガイド]** 日英ガイドの検索キーワードと Console の説明を更新 ([#5064](https://github.com/k-k1/agent-fleet/issues/5064), [#5321](https://github.com/k-k1/agent-fleet/issues/5321))
- **[ワークスペース]** 同梱ツールを更新。AWS CLI 2.42.4、GitHub CLI 2.106.0、bkt 0.41.1 ([#5211](https://github.com/k-k1/agent-fleet/issues/5211))

**Fixed**

- **[メモ]** 利用上限後の自動再開が動き、停止中でもエージェントを移せる。移動後も実行枠を維持 ([#5212](https://github.com/k-k1/agent-fleet/issues/5212), [#5292](https://github.com/k-k1/agent-fleet/issues/5292), [#5293](https://github.com/k-k1/agent-fleet/issues/5293))
- **[メモ]** セッション間メッセージの配送を待ち、起動後に送信が失敗してもメモを保持 ([#5270](https://github.com/k-k1/agent-fleet/issues/5270), [#5077](https://github.com/k-k1/agent-fleet/issues/5077))
- **[スペース]** 使用中のスペースで起動を確認し、スペースと作業コピーの削除を保護 ([#5230](https://github.com/k-k1/agent-fleet/issues/5230), [#5122](https://github.com/k-k1/agent-fleet/issues/5122))
- **[スペース]** スペースのフォルダと目印を保護し、セッションを正しい見出しに表示 ([#5231](https://github.com/k-k1/agent-fleet/issues/5231), [#5219](https://github.com/k-k1/agent-fleet/issues/5219), [#5278](https://github.com/k-k1/agent-fleet/issues/5278))
- **[引き継ぎ]** 受け取ったスペースの引き継ぎは新しいスペースで開始し、日本語の引き継ぎでは要約の境界を指定 ([#5233](https://github.com/k-k1/agent-fleet/issues/5233), [#5291](https://github.com/k-k1/agent-fleet/issues/5291))
- **[プルリクエスト]** Bitbucket でマージを妨げる理由を表示し、詳細が取れない場合の確認先を案内 ([#5306](https://github.com/k-k1/agent-fleet/issues/5306))
- **[ミラー]** ウォッチ通知をメンバーのメッセージと分け、Codex の AWS プロファイルのバッジを正しい呼び出しに表示 ([#5299](https://github.com/k-k1/agent-fleet/issues/5299), [#5295](https://github.com/k-k1/agent-fleet/issues/5295))
- **[Docker]** Docker ワークスペースの起動操作で古い Agent のアドレスを修復 ([#5257](https://github.com/k-k1/agent-fleet/issues/5257))

## [0.50.0](0.50.0.ja.md) — 2026-11-25

**CLI ピン** — Claude Code 2.1.332 / OpenCode 2.4.1 / Codex 0.172.0 / Copilot 1.0.115 / Antigravity 1.5.17

**New / Improved**

- **[スペース]** スペース: `~/spaces` の下の新しい・既存のフォルダで始める、セッションのビューの欄、名前の変更、セッションごとごみ箱へ削除、添付を写す ([#4963](https://github.com/k-k1/agent-fleet/issues/4963), [#4965](https://github.com/k-k1/agent-fleet/issues/4965))
- **[セッション]** 「はじめる」画面を 3 つの欄（スペース・リポジトリ・その他）に、下書きは共通。「作業を始める」は何を→場所→詳細の順 ([#4963](https://github.com/k-k1/agent-fleet/issues/4963))
- **[ターミナル]** ターミナルのビュー: シェルは場所ごと、SSM はホストごと、「ターミナルを開始」 ([#4966](https://github.com/k-k1/agent-fleet/issues/4966), [#5169](https://github.com/k-k1/agent-fleet/issues/5169))
- **[セッション]** 稼働中のビュー: 動いている・待っているセッションをリポジトリとスペースごとにカードで、子のセッションは親の下に折りたたみ、自動実行とスケジュールのグループは折りたたんで始まる ([#5154](https://github.com/k-k1/agent-fleet/issues/5154), [#5165](https://github.com/k-k1/agent-fleet/issues/5165))
- **[console]** アクティビティバーのメニューでビューごとにアイコンを出す・隠す（同期）、隠したビューが待つと琥珀色の点 ([#4964](https://github.com/k-k1/agent-fleet/issues/4964))
- **[セッション]** 実行する設定の帯: 最初のプロンプトの下でエージェント・経路・モデル、最近のモデル、起動ボタンに何を始めるか ([#5146](https://github.com/k-k1/agent-fleet/issues/5146))
- **[メモ]** 待っているメモに「次に実行」の印、`add_memo` でも付けられる ([#5021](https://github.com/k-k1/agent-fleet/issues/5021))
- **[スケジュール]** 「セッション一覧にも表示」: スケジュールのワークツリーのセッションをあなたのものとして並べる ([#5070](https://github.com/k-k1/agent-fleet/issues/5070))
- **[通知]** Web Push を発生元（自動実行・スケジュール・それらが起動したセッション）ごとに止める、タイトルに発生元 ([#5081](https://github.com/k-k1/agent-fleet/issues/5081))
- **[メモリ]** プロジェクトの文書へ昇格: 候補、変更の提案、マージ後にメモリを退かせる、lint が文書の行き先を確かめる ([#3498](https://github.com/k-k1/agent-fleet/issues/3498))
- **[ブースト]** 月ごとのブーストの予算が効く、ブーストのカードとメンバーの詳細にメンバーごとの時間 ([#4417](https://github.com/k-k1/agent-fleet/issues/4417))
- **[メモ]** 自動実行のビューに絞り込み欄 ([#5115](https://github.com/k-k1/agent-fleet/issues/5115))
- **[console]** 起動のフォーム・ダイアログ・テナントの設定で、欄の説明を ⓘ へ ([#5147](https://github.com/k-k1/agent-fleet/issues/5147), [#5148](https://github.com/k-k1/agent-fleet/issues/5148))
- **[ツールチェーン]** 製品名と配布元へのリンク、gitleaks と Session Manager プラグインの行 ([#5072](https://github.com/k-k1/agent-fleet/issues/5072), [#5068](https://github.com/k-k1/agent-fleet/issues/5068))
- **[メモ]** 最後の回答をより遡って読み、止まっているメンバーで滞らない ([#4891](https://github.com/k-k1/agent-fleet/issues/4891))
- **[ワークスペース]** OpenCode 2.4 に対応、ツールを更新: Chromium 156.0.8078.108 / Go 1.26.11 / AWS CLI 2.42.3 / gcloud 594.0.1 / bkt 0.41.0 / Confluence CLI 2.31.3 / mcp-grafana 2.4.0 / CloudWatch MCP 0.3.2 / AWS MCP Proxy 2.0.0 ([#4982](https://github.com/k-k1/agent-fleet/issues/4982), [#5180](https://github.com/k-k1/agent-fleet/issues/5180), [#5181](https://github.com/k-k1/agent-fleet/issues/5181))

**Fixed**

- **[カスタム API]** カスタムのエンドポイントだけのとき、マネージドのセッションが始まらない ([#4789](https://github.com/k-k1/agent-fleet/issues/4789))
- **[メモ]** 保存を断られると下書きが失われる、送信のやり直しで再送、削除直前に貼った画像が消える、指しているメモがずれる ([#4939](https://github.com/k-k1/agent-fleet/issues/4939), [#4830](https://github.com/k-k1/agent-fleet/issues/4830), [#4827](https://github.com/k-k1/agent-fleet/issues/4827), [#4943](https://github.com/k-k1/agent-fleet/issues/4943))
- **[スケジュール]** 断られた後の「確認して承認」が古い内容を開く、「終了」の折りたたみが開き直る ([#4856](https://github.com/k-k1/agent-fleet/issues/4856), [#4762](https://github.com/k-k1/agent-fleet/issues/4762))
- **[通知]** Web Push のタップが別のテナントで開く、サインアウト・登録し直し後のスイッチの状態、セッションを離れてもプッシュが止まったまま ([#4870](https://github.com/k-k1/agent-fleet/issues/4870), [#4841](https://github.com/k-k1/agent-fleet/issues/4841), [#4866](https://github.com/k-k1/agent-fleet/issues/4866))
- **[通知]** 大きすぎる・壊れた通知 1 件が後の通知を止める ([#4862](https://github.com/k-k1/agent-fleet/issues/4862), [#4863](https://github.com/k-k1/agent-fleet/issues/4863))
- **[セキュリティ]** 伏せたトークンの直後の文字が伏せられない、短い `ghs_` トークンの一部を見逃す ([#4945](https://github.com/k-k1/agent-fleet/issues/4945), [#4948](https://github.com/k-k1/agent-fleet/issues/4948))
- **[console]** メモリの「今すぐ実行」が別のテナントへ書く、外したメンバーが戻って見える、自由入力欄のブラウザの自動入力 ([#4925](https://github.com/k-k1/agent-fleet/issues/4925), [#4903](https://github.com/k-k1/agent-fleet/issues/4903), [#5123](https://github.com/k-k1/agent-fleet/issues/5123))
- **[ecs]** `--purge-secrets` なしの撤去が `/af-ws/` の下の SsmPrefix の CP の秘密情報を消す ([#4894](https://github.com/k-k1/agent-fleet/issues/4894))

## [0.49.0](0.49.0.ja.md) — 2026-11-23

**CLI ピン** — Antigravity 1.5.15 / gitleaks 8.30.1（新規）

**New / Improved**

- **[通知]** Console を閉じた端末へ Web Push。端末ごとの選択、画面で見ているセッションは送らない、質問の文面はテナントの設定 ([#4750](https://github.com/k-k1/agent-fleet/issues/4750))
- **[スケジュール]** セッションが作った・実行先を変えたスケジュールは、スケジュールのビューの「確認して承認」まで待つ ([#4631](https://github.com/k-k1/agent-fleet/issues/4631))
- **[メモ]** メモごとのエージェント・モデル・エフォート（「実行する設定」、`add_memo` / `update_memo`） ([#4845](https://github.com/k-k1/agent-fleet/issues/4845))
- **[メモ]** キューのメモに「この日時より前は実行しない」、承認しても残る ([#4777](https://github.com/k-k1/agent-fleet/issues/4777))
- **[メモ]** リポジトリの設定ファイル `.agent-fleet/autorun.yaml`: 違いの表示、項目ごとの承認、書き出し ([#4881](https://github.com/k-k1/agent-fleet/issues/4881))
- **[ワークスペース]** ホームの空きが少ないと Go のビルドキャッシュを古い順に整理、設定 →「マシン」で切り替え ([#4560](https://github.com/k-k1/agent-fleet/issues/4560))
- **[ワークスペース]** イメージに gitleaks ([#4904](https://github.com/k-k1/agent-fleet/issues/4904))
- **[メモ]** カテゴリ見出しのメニューと「完了したメモを削除…」、まとめて削除、1 件をすぐ実行、「先に終わるべきメモ」は検索で後ろのメモも、入力欄の大きさ、送信後もメモを残す、連鎖を止める・キューに戻すはメモのメニューへ、チェックしたメモだけ承認、実行履歴に作業項目、入力欄の閉じるボタン ([#4816](https://github.com/k-k1/agent-fleet/issues/4816), [#4817](https://github.com/k-k1/agent-fleet/issues/4817), [#4919](https://github.com/k-k1/agent-fleet/issues/4919), [#4927](https://github.com/k-k1/agent-fleet/issues/4927), [#4818](https://github.com/k-k1/agent-fleet/issues/4818), [#4823](https://github.com/k-k1/agent-fleet/issues/4823), [#4878](https://github.com/k-k1/agent-fleet/issues/4878), [#4877](https://github.com/k-k1/agent-fleet/issues/4877), [#4899](https://github.com/k-k1/agent-fleet/issues/4899))
- **[メモ]** PR のない実行は最後の回答が `Done:` のときだけ後続を動かす、履歴に回答の 1 行目 ([#4876](https://github.com/k-k1/agent-fleet/issues/4876))
- **[メモ]** 自動実行のビュー: PR の状態のバッジ、終了した実行の片付けで PR のないきれいなワークツリーも、削除ダイアログはすぐ開き横並びで同時に削除 ([#4897](https://github.com/k-k1/agent-fleet/issues/4897), [#4872](https://github.com/k-k1/agent-fleet/issues/4872), [#4832](https://github.com/k-k1/agent-fleet/issues/4832), [#4735](https://github.com/k-k1/agent-fleet/issues/4735), [#4736](https://github.com/k-k1/agent-fleet/issues/4736), [#4833](https://github.com/k-k1/agent-fleet/issues/4833))
- **[bitbucket]** PR の行に CI とコンフリクトの状態 ([#4840](https://github.com/k-k1/agent-fleet/issues/4840))
- **[接続]** Jira はクラシックの API トークンが必要と表示、Bitbucket のカードと `af-watch-hook` は webhook のスコープを示す ([#4714](https://github.com/k-k1/agent-fleet/issues/4714))
- **[アシスタント]** チャットのタブの右クリックで左のペインの行と同じメニュー ([#4953](https://github.com/k-k1/agent-fleet/issues/4953))
- **[セッション]** 自動実行・子のセッションのタイトルは封筒でなく作業の中身から ([#4804](https://github.com/k-k1/agent-fleet/issues/4804))

**Fixed**

- **[メモ]** 自動実行のビュー: 終わった実行の順番が入れ替わる、スケジュール一覧が遅れると「終了」の折りたたみが閉じる ([#4795](https://github.com/k-k1/agent-fleet/issues/4795), [#4706](https://github.com/k-k1/agent-fleet/issues/4706))
- **[メモリ]** ペインの切り替えで保存前の文字が失われる、作り直した忘れたメモリが空と表示・保存で競合 ([#4619](https://github.com/k-k1/agent-fleet/issues/4619), [#4754](https://github.com/k-k1/agent-fleet/issues/4754), [#4666](https://github.com/k-k1/agent-fleet/issues/4666))
- **[ウォッチ]** 断られた Bitbucket の PR が webhook のあとも open と読まれた ([#4712](https://github.com/k-k1/agent-fleet/issues/4712))
- **[claude]** やり直したフォークのセッションや一部の起動オプションで auto モードで始まった ([#4718](https://github.com/k-k1/agent-fleet/issues/4718), [#4742](https://github.com/k-k1/agent-fleet/issues/4742))
- **[ワークスペース]** 中断した Cursor / npm の CLI 更新が手で入れたものを巻き戻す・バックアップが残る ([#4723](https://github.com/k-k1/agent-fleet/issues/4723), [#4632](https://github.com/k-k1/agent-fleet/issues/4632), [#4770](https://github.com/k-k1/agent-fleet/issues/4770), [#4716](https://github.com/k-k1/agent-fleet/issues/4716))
- **[セキュリティ]** GitHub の JWT 形の `ghs_` トークンを見分けて丸ごと伏せる（メモリ、Slack/Discord 中継、監査ログ、設定ファイル） ([#4929](https://github.com/k-k1/agent-fleet/issues/4929))
- **[console]** 回答済みの質問カードのコントラスト、画像スタジオのワークツリーが「セッションなし」 ([#4835](https://github.com/k-k1/agent-fleet/issues/4835), [#4709](https://github.com/k-k1/agent-fleet/issues/4709))

## [0.48.0](0.48.0.ja.md) — 2026-11-21

**CLI ピン** — Claude Code 2.1.330 / Codex 0.171.0 / Copilot 1.0.114 / Antigravity 1.5.14 / Muse Code 1.4.25-R9361.1 / rtk 1.2.1

**New / Improved**

- **[メモリ]** アクティビティバーのメモリのビュー（検索、絞り込み、整理の提案）。メモリは専用のペインで読む・編集・ピン留め・忘れる・履歴、保存前の文字は守られる ([#4567](https://github.com/k-k1/agent-fleet/issues/4567), [#4568](https://github.com/k-k1/agent-fleet/issues/4568), [#4569](https://github.com/k-k1/agent-fleet/issues/4569))
- **[メモ]** 「自動実行」ビュー: カテゴリごとの実行と作業項目・PR・子のセッション、行のメニュー、「終了した実行を片付ける」、印。自動実行のセッションは「セッション」から外れ、スケジュールのセッションはスケジュールの下に ([#4646](https://github.com/k-k1/agent-fleet/issues/4646), [#4670](https://github.com/k-k1/agent-fleet/issues/4670), [#4674](https://github.com/k-k1/agent-fleet/issues/4674), [#4727](https://github.com/k-k1/agent-fleet/issues/4727), [#4728](https://github.com/k-k1/agent-fleet/issues/4728))
- **[Console]** 共有セッションにアクティビティバーの専用のビュー ([#4645](https://github.com/k-k1/agent-fleet/issues/4645))
- **[メモ]** キューのメッセージが同じキューのほかのメッセージの実行とマージを待つ。実行はメッセージをキューに戻せ、人も実行をキューに戻せる ([#4540](https://github.com/k-k1/agent-fleet/issues/4540), [#4541](https://github.com/k-k1/agent-fleet/issues/4541))
- **[メモ]** メモの承認で続きのメモを決まった数まで承認なしで受け付け（カテゴリごと、既定 4）、「連鎖を止める」 ([#4606](https://github.com/k-k1/agent-fleet/issues/4606))
- **[メモ]** 開いている実行を実行履歴の行から終了 ([#4515](https://github.com/k-k1/agent-fleet/issues/4515))
- **[利用]** 稼働時間のグリッドの下に日ごとの利用の履歴。管理者はメンバーごととテナント全体 ([#4414](https://github.com/k-k1/agent-fleet/issues/4414), [#4493](https://github.com/k-k1/agent-fleet/issues/4493))
- **[claude]** 使用量上限後の再開: AF で自動再開（既定）、Claude の自動継続、オフ ([#1422](https://github.com/k-k1/agent-fleet/issues/1422))
- **[codex]** 「Codex 自身のモデルと推論レベルを記憶」をオフにできる ([#4590](https://github.com/k-k1/agent-fleet/issues/4590))
- **[operator]** Fleet Operator がメモの自動実行のカテゴリと実行履歴を読める ([#4626](https://github.com/k-k1/agent-fleet/issues/4626))
- **[メモ]** 実行履歴と「今すぐ実行」をカテゴリの見出しに（理由つき）、開始済みのメモを畳む、見出しの固定、リポジトリの下にカテゴリ、承認待ちの印、「送信済み」→「開始済み」、対応が要る待ちの理由は警告 ([#4534](https://github.com/k-k1/agent-fleet/issues/4534), [#4682](https://github.com/k-k1/agent-fleet/issues/4682), [#4512](https://github.com/k-k1/agent-fleet/issues/4512), [#4654](https://github.com/k-k1/agent-fleet/issues/4654), [#4607](https://github.com/k-k1/agent-fleet/issues/4607), [#4514](https://github.com/k-k1/agent-fleet/issues/4514), [#4647](https://github.com/k-k1/agent-fleet/issues/4647))
- **[メモ]** 監視で開いたままの実行はその監視の名前を出す ([#4542](https://github.com/k-k1/agent-fleet/issues/4542))
- **[モデルの利用]** 保存前のプレビュー、テナントより上の CIDR（メタデータのアドレスは拒否）、テナントに提供元の状態、同時編集で上書きしない ([#4446](https://github.com/k-k1/agent-fleet/issues/4446), [#4268](https://github.com/k-k1/agent-fleet/issues/4268), [#4577](https://github.com/k-k1/agent-fleet/issues/4577), [#4403](https://github.com/k-k1/agent-fleet/issues/4403), [#4367](https://github.com/k-k1/agent-fleet/issues/4367))
- **[エージェント]** Kiro と Muse Code のインストールと更新は「エージェント」ページから ([#4352](https://github.com/k-k1/agent-fleet/issues/4352))
- **[ecs-ec2]** WS バーでメンバーにも負荷とホームのディスク、テナント設定にブーストのサイズ ([#4550](https://github.com/k-k1/agent-fleet/issues/4550), [#4521](https://github.com/k-k1/agent-fleet/issues/4521))
- **[Console]** PR のチップは作業項目を Console で開く、Bitbucket のマージは「ソースブランチを閉じる」を覚える、スマートフォンでアクティビティバーをスワイプ ([#4652](https://github.com/k-k1/agent-fleet/issues/4652), [#4592](https://github.com/k-k1/agent-fleet/issues/4592), [#4557](https://github.com/k-k1/agent-fleet/issues/4557))
- **[antigravity]** 使用量の読み取りが安定、使用量のページへのリンク ([#4694](https://github.com/k-k1/agent-fleet/issues/4694))
- **[ワークスペース]** エージェント CLI の自己更新が失敗したら前の版に戻す ([#4641](https://github.com/k-k1/agent-fleet/issues/4641), [#4664](https://github.com/k-k1/agent-fleet/issues/4664))
- **[ワークスペース]** Go のビルドは既定で -trimpath、worktree どうしでビルドキャッシュを共有 ([#4560](https://github.com/k-k1/agent-fleet/issues/4560))

**Fixed**

- **[メモ]** PR のマージ後やチェックが止まっているのに実行が開いたまま。親が子の答えを待つ間に実行が閉じられた ([#4508](https://github.com/k-k1/agent-fleet/issues/4508), [#4532](https://github.com/k-k1/agent-fleet/issues/4532), [#4643](https://github.com/k-k1/agent-fleet/issues/4643))
- **[claude]** 2.1.330 で再認証が失敗。確認ありのセッションが auto モードで始まった ([#4687](https://github.com/k-k1/agent-fleet/issues/4687), [#4713](https://github.com/k-k1/agent-fleet/issues/4713))
- **[antigravity]** バックグラウンドのコマンドが終わったセッションが待機のまま。途中のターンの終わりを終わりと報告 ([#4581](https://github.com/k-k1/agent-fleet/issues/4581), [#4267](https://github.com/k-k1/agent-fleet/issues/4267))
- **[opencode]** セキュリティのための再起動のあとマネージドのセッションが止まったまま ([#4552](https://github.com/k-k1/agent-fleet/issues/4552), [#4281](https://github.com/k-k1/agent-fleet/issues/4281))
- **[モデルの利用]** 禁止したエージェントが切り替え、チャットのメニュー、AI アシストの固定、オンボーディングに残った ([#4360](https://github.com/k-k1/agent-fleet/issues/4360))
- **[ecs-ec2]** ホームのアタッチが遅いと正常なスロットを隔離。隔離したスロットを終了できなかった ([#4511](https://github.com/k-k1/agent-fleet/issues/4511), [#4510](https://github.com/k-k1/agent-fleet/issues/4510))
- **[Console]** ライトテーマのアクセント上の文字・セグメント・印が読みにくい。空の「でリセット（）」。チェック中なのに失敗と言うマージの注記 ([#4525](https://github.com/k-k1/agent-fleet/issues/4525), [#4595](https://github.com/k-k1/agent-fleet/issues/4595), [#4549](https://github.com/k-k1/agent-fleet/issues/4549), [#4483](https://github.com/k-k1/agent-fleet/issues/4483))
- **[エージェント]** 起動されたセッションのプロンプトが呼び出し元の返事の指定を上書き ([#4642](https://github.com/k-k1/agent-fleet/issues/4642))
- **[セキュリティ]** ワークスペースの GitHub CLI（CVE-2026-78661）と Control Plane の zlib（CVE-2026-85091）を更新 ([#4703](https://github.com/k-k1/agent-fleet/issues/4703), [#3339](https://github.com/k-k1/agent-fleet/issues/3339))

## [0.47.0](0.47.0.ja.md) — 2026-11-18

**CLI ピン** — Claude Code 2.1.327 / OpenCode 2.3.2 / Codex 0.169.1 / Copilot 1.0.113 / Antigravity 1.5.10

**New / Improved**

- **[モデルの利用]** モデルの利用: テナントと配備の管理者が資格情報の種類と送り先で経路を制限。各層は上を狭めるだけ、層ごとに隠したものを表示、提供される経路の出どころ・付与・予算。禁止した経路はメンバーの画面から消える ([#4169](https://github.com/k-k1/agent-fleet/issues/4169), [#4376](https://github.com/k-k1/agent-fleet/issues/4376))
- **[設定]** 設定 ›「モデルの認証情報」を送り先ごとにまとめ「使えるエージェント」を表示。「エージェント」はエージェントごと（オン・オフ、既定の経路、実行場所）。「セッション」「画像生成」のページ ([#4169](https://github.com/k-k1/agent-fleet/issues/4169))
- **[Console]** アクティビティバー: 左ペインは一度に一つのビュー、見ていないビューは印で知らせる
- **[メモ]** 自動実行の整理: 実行前にモデルが待っているメモを統合・分割・移動、選んだメモを手でプレビューして整理。実行履歴に残り元に戻せる ([#4152](https://github.com/k-k1/agent-fleet/issues/4152))
- **[メモ]** 作業項目の「自動実行に追加」。リンクが一つの実行はセッションを項目に結び付けブランチ名を付ける ([#4404](https://github.com/k-k1/agent-fleet/issues/4404))
- **[メモ]** カテゴリごとに、自分で起動したセッションのメモを承認なしで受け付ける（初期値オフ） ([#4151](https://github.com/k-k1/agent-fleet/issues/4151))
- **[メモ]** worktree のセッションのメモは親のリポジトリの下に入る ([#4175](https://github.com/k-k1/agent-fleet/issues/4175))
- **[ecs-ec2]** テナントの管理者が許可すると、次の起動を期限付きで一段上のサイズにブースト（月の予算はまだ強制しない） ([#4335](https://github.com/k-k1/agent-fleet/issues/4335))
- **[ecs-ec2]** 任意の軽い 4 GiB のスロットのクラス（m8g.medium、t4g、t3）をガイドに掲載 ([#4332](https://github.com/k-k1/agent-fleet/issues/4332))
- **[egress]** Docker Compose の囲い: ワークスペースのネットワークに外への経路を持たせずプロキシだけを出口に（任意、実機の Docker では未確認） ([#1181](https://github.com/k-k1/agent-fleet/issues/1181))
- **[egress]** 組み込みの許可リストがエージェント CLI の実行時のホストを通す ([#4392](https://github.com/k-k1/agent-fleet/issues/4392))
- **[egress]** ゲートウェイにクラウド費用の専用の行、最初のポリシーまでは「closed」とログ、splice した TLS は一回と数える ([#4440](https://github.com/k-k1/agent-fleet/issues/4440), [#4394](https://github.com/k-k1/agent-fleet/issues/4394), [#4393](https://github.com/k-k1/agent-fleet/issues/4393))
- **[Console]** Agent があきらめた最初の指示はどれもトーストで知らせる ([#4343](https://github.com/k-k1/agent-fleet/issues/4343))
- **[Console]** 課題トラッカーのビューは 10 行で折りたたまずすべて出す

**Fixed**

- **[ターミナル]** 遅い回線でペインが空のまま（正常な接続が切られ再試行が終わらない） ([#4432](https://github.com/k-k1/agent-fleet/issues/4432))
- **[エージェント]** 止まったセッションへの「準備ができたら」の入力が受け付け後に捨てられた。今は断る ([#4202](https://github.com/k-k1/agent-fleet/issues/4202))
- **[Console]** 設定の保存で起動の既定の一部が消えた。エージェントを選び直すと経路が戻された ([#4427](https://github.com/k-k1/agent-fleet/issues/4427))
- **[メモ]** 遅いワークスペースがほかのメンバーの実行の締めを遅らせた。新しいカテゴリ名のメモにカテゴリができなかった ([#4245](https://github.com/k-k1/agent-fleet/issues/4245), [#4411](https://github.com/k-k1/agent-fleet/issues/4411))
- **[mcp]** `create_session` の説明がテナントのポリシーで禁止した経路を挙げていた ([#4323](https://github.com/k-k1/agent-fleet/issues/4323))
- **[Console]** 「ファイル」の変更一覧がテナント切り替え後も前のまま。セッションのビューでリポジトリの行が折り返した ([#4431](https://github.com/k-k1/agent-fleet/issues/4431), [#4357](https://github.com/k-k1/agent-fleet/issues/4357))
- **[ecs-ec2]** メンバーの上限を保存するたびにホームの縮小を報告していた ([#4406](https://github.com/k-k1/agent-fleet/issues/4406))

## [0.46.0](0.46.0.ja.md) — 2026-11-16

**CLI ピン** — Claude Code 2.1.325 / Copilot 1.0.112 / Antigravity 1.5.9 / Kiro 3.3.0 / Muse 1.4.20-R8619.1

**New / Improved**

- **[メモ]** メモの自動実行: カテゴリの実行待ちのメモを「今すぐ実行」または自動（いつでも・時間帯・件数）でセッションとして実行。セッションが追加したメモは承認制、実行履歴・一時停止と再開・通知。テナントの管理者が許可するまでブロック ([#4148](https://github.com/k-k1/agent-fleet/issues/4148), [#4149](https://github.com/k-k1/agent-fleet/issues/4149))
- **[ecs-ec2]** 隔離されたスロットをプールの画面から戻す ([#4019](https://github.com/k-k1/agent-fleet/issues/4019))
- **[エージェント]** 入力が CLI に届かなかったセッションに「未配信」のチップ ([#4222](https://github.com/k-k1/agent-fleet/issues/4222))
- **[エージェント]** 再認証は新しいサインインが終わるまで今のログインを保つ（Claude・Codex・Antigravity・Cursor・Kiro・Muse） ([#4231](https://github.com/k-k1/agent-fleet/issues/4231))
- **[ウォッチ]** セッションの一覧とホームのカードに「入力待ち · ウォッチ N 件」、`fleet` のウォッチはセッションへリンク、終わった Actions の再実行に 1 分ほどで気づく、止まった Pipelines の実行は間隔を空け PR の実行にブランチ ([#4251](https://github.com/k-k1/agent-fleet/issues/4251), [#4310](https://github.com/k-k1/agent-fleet/issues/4310), [#4147](https://github.com/k-k1/agent-fleet/issues/4147), [#4221](https://github.com/k-k1/agent-fleet/issues/4221))
- **[agy]** Antigravity の実験的な扱いを終了 ([#4238](https://github.com/k-k1/agent-fleet/issues/4238))
- **[copilot]** 失敗したターンはエラーを表示して失敗で終わる。Free プランを見分け、「Model is not available」でプランを案内 ([#4083](https://github.com/k-k1/agent-fleet/issues/4083), [#4082](https://github.com/k-k1/agent-fleet/issues/4082), [#4128](https://github.com/k-k1/agent-fleet/issues/4128))
- **[muse]** 失敗したターンはエラーを表示（コンテキストあふれにはヒント）。メモリの取り込みが `MEMORY.md` の事実も読む ([#4102](https://github.com/k-k1/agent-fleet/issues/4102), [#4301](https://github.com/k-k1/agent-fleet/issues/4301))
- **[Console]** 会話の検索でアーカイブをヒットしたセッションに絞り、スラッグとブランチを表示 ([#4158](https://github.com/k-k1/agent-fleet/issues/4158))
- **[mcp]** 長い OAuth のスコープの一覧を件数の後ろに畳む ([#4259](https://github.com/k-k1/agent-fleet/issues/4259))
- **[confluence]** 日本語や韓国語の隣の Markdown の太字を正しく変換 ([#4206](https://github.com/k-k1/agent-fleet/issues/4206))

**Fixed**

- **[Console]** ダイアログを開いているとき Ctrl/Cmd+P で印刷ダイアログが開いていた ([#4165](https://github.com/k-k1/agent-fleet/issues/4165))
- **[ミラー]** 停止したセッションに残った質問が切り替え後の別セッションに出て、再び動いても「停止中」のまま。ウォッチの PR リンクの横の空白で PR が開いていた ([#4307](https://github.com/k-k1/agent-fleet/issues/4307), [#4313](https://github.com/k-k1/agent-fleet/issues/4313), [#4131](https://github.com/k-k1/agent-fleet/issues/4131))
- **[ターミナル]** 順番待ちの入力が逆順で届くことがあり、権限の確認への答えが見た目の同じ新しいコマンドに当たることがあった ([#4178](https://github.com/k-k1/agent-fleet/issues/4178), [#4190](https://github.com/k-k1/agent-fleet/issues/4190), [#3521](https://github.com/k-k1/agent-fleet/issues/3521))
- **[kiro]** ターンが終わってもチップが「作業中」のままになることがあった ([#4047](https://github.com/k-k1/agent-fleet/issues/4047))
- **[ecs-ec2]** ゴールデンのベイクのスロットが dark・固着と報告され、プールの画面の隔離の表示が食い違い、`pause.sh` がベイクを残したり見落としたりしていた ([#4100](https://github.com/k-k1/agent-fleet/issues/4100), [#4088](https://github.com/k-k1/agent-fleet/issues/4088), [#4108](https://github.com/k-k1/agent-fleet/issues/4108), [#4180](https://github.com/k-k1/agent-fleet/issues/4180))
- **[ecs]** egress ゲートウェイが起動に失敗することがあった（`00-network` の更新が必要） ([#4211](https://github.com/k-k1/agent-fleet/issues/4211))
- **[ecs]** 内部の Git リポジトリが Control Plane のタスクの入れ替えのたびに失われていた。専用のファイルシステムへ（先に `10-data` を更新） ([#4089](https://github.com/k-k1/agent-fleet/issues/4089))

## [0.45.0](0.45.0.ja.md) — 2026-11-13

**CLI ピン** — Claude Code 2.1.323 / Codex 0.169.0 / Copilot 1.0.111 / OpenCode 2.3.0 / Antigravity 1.5.8

**New / Improved**

- **[ウォッチ]** GitHub のリリースとタグをウォッチのソースに（`github.release.published`、`github.tag.created`） ([#3970](https://github.com/k-k1/agent-fleet/issues/3970))
- **[ウォッチ]** `pr.checks.failing`: ほかが動いている間の最初の失敗をヘッドごとに 1 回。`pr.checks.*` にも届く ([#4054](https://github.com/k-k1/agent-fleet/issues/4054))
- **[ウォッチ]** `fleet` ソース: 子やピアのセッションの入力待ち・停止・クォータの回復 ([#3969](https://github.com/k-k1/agent-fleet/issues/3969))
- **[ウォッチ]** 同じ `watch` は既存のものを返し、重なった通知は 1 つに。ワークフロー・パイプラインは約 10 分前からの実行も数える ([#4051](https://github.com/k-k1/agent-fleet/issues/4051), [#4033](https://github.com/k-k1/agent-fleet/issues/4033))
- **[ミラー]** 入力欄の上に有効なウォッチのパネル、入力待ちのチップに件数、PR のウォッチのリンクは作業項目のダイアログで ([#3947](https://github.com/k-k1/agent-fleet/issues/3947), [#3951](https://github.com/k-k1/agent-fleet/issues/3951), [#4010](https://github.com/k-k1/agent-fleet/issues/4010))
- **[スタート]** 「メンバーの既定」でテナントの起動の既定値・チームのリポジトリ・運用の設定、メンバーの上書き。未クローンのチームのリポジトリをクローンのショートカットに ([#3884](https://github.com/k-k1/agent-fleet/issues/3884), [#3976](https://github.com/k-k1/agent-fleet/issues/3976))
- **[エージェント]** フックのない種類が前のターンの終わりを取り違えない。CLI が受け取らなかった入力は「入力が届かなかった」で終わる ([#4007](https://github.com/k-k1/agent-fleet/issues/4007), [#4047](https://github.com/k-k1/agent-fleet/issues/4047))
- **[クラウド]** `af-gcloud-exec` の実行の行とログインのカードに gcloud のコマンド。AWS の確認カードに操作名と頼んだセッションへのリンク ([#4036](https://github.com/k-k1/agent-fleet/issues/4036), [#4034](https://github.com/k-k1/agent-fleet/issues/4034))
- **[opencode]** マネージドのセッションでもデプロイの Bedrock ルート ([#4004](https://github.com/k-k1/agent-fleet/issues/4004))
- **[セキュリティ]** 認証情報を載せた HTTP クライアントは、別のオリジンや平文の HTTP へのリダイレクトを拒否 ([#4070](https://github.com/k-k1/agent-fleet/issues/4070), [#3952](https://github.com/k-k1/agent-fleet/issues/3952))
- **[jira]** `jira issue attachment add | list | download | delete` ([#3945](https://github.com/k-k1/agent-fleet/issues/3945))
- **[ディスク]** 残量の通知に空けられる量の見込みと掃除。ターミナルから `af-clean` ([#3880](https://github.com/k-k1/agent-fleet/issues/3880), [#3882](https://github.com/k-k1/agent-fleet/issues/3882))
- **[ecs-ec2]** 固着したスロットの検知（既定は detect）、プールの画面に dark・固着の時間と救出の段階 ([#3963](https://github.com/k-k1/agent-fleet/issues/3963), [#3962](https://github.com/k-k1/agent-fleet/issues/3962))
- **[ecs-ec2]** オプトインの救出: `AF_ECS_EC2_DARK_SLOT_ACTION=rescue|quarantine`、`AF_ECS_EC2_WEDGED_SLOT_ACTION=release` ([#3964](https://github.com/k-k1/agent-fleet/issues/3964), [#3965](https://github.com/k-k1/agent-fleet/issues/3965), [#3967](https://github.com/k-k1/agent-fleet/issues/3967), [#3991](https://github.com/k-k1/agent-fleet/issues/3991))
- **[ecs-ec2]** 登録済みのスロットにも確認付きの「停止（強制）」。ページを閉じても最後まで進み、登録を解除した場合は次の Start が新しいスロットを起動して home を移す ([#3959](https://github.com/k-k1/agent-fleet/issues/3959), [#3966](https://github.com/k-k1/agent-fleet/issues/3966), [#4087](https://github.com/k-k1/agent-fleet/issues/4087), [#4086](https://github.com/k-k1/agent-fleet/issues/4086), [#4098](https://github.com/k-k1/agent-fleet/issues/4098))
- **[Console]** ガイドへのリンクは agent-fleet.org/docs を新しいタブで。画面の表示をガイドの言葉に ([#3463](https://github.com/k-k1/agent-fleet/issues/3463), [#4039](https://github.com/k-k1/agent-fleet/issues/4039))

**Fixed**

- **[エージェント]** Console からの Claude のサインインが、リンクの読み違いで失敗 ([#4056](https://github.com/k-k1/agent-fleet/issues/4056))
- **[使用量]** 静かだった後の最初の呼び出しで、セッションの使用量がまだタイムアウト ([#3885](https://github.com/k-k1/agent-fleet/issues/3885))
- **[使用量]** 長いコンテキストのターンを基本料金で見積もり、Haiku 5.5 を 200k・effort なしと扱っていた ([#3979](https://github.com/k-k1/agent-fleet/issues/3979), [#3977](https://github.com/k-k1/agent-fleet/issues/3977), [#3978](https://github.com/k-k1/agent-fleet/issues/3978))
- **[ターミナル]** アタッチのあとシェル・SSM のペインに `1;2c0;276;0c` が入力される。コピーしていないのにコピーの確認 ([#3981](https://github.com/k-k1/agent-fleet/issues/3981), [#4077](https://github.com/k-k1/agent-fleet/issues/4077))
- **[プレビュー]** Next.js の `next dev` でリンクの移動が「Rendering…」のまま ([#4078](https://github.com/k-k1/agent-fleet/issues/4078))
- **[ミラー]** 通知のターンがすべて「停滞通知」と表示 ([#4060](https://github.com/k-k1/agent-fleet/issues/4060))
- **[ワークスペース]** 停止で切れた `af-scratch` のリンクを作り直さず、失敗した pip・uv の再インストールを再試行しない ([#3987](https://github.com/k-k1/agent-fleet/issues/3987), [#3986](https://github.com/k-k1/agent-fleet/issues/3986))
- **[ガイド]** ワークスペースの中のガイドにメンバー向けのページがない ([#3940](https://github.com/k-k1/agent-fleet/issues/3940))
- **[Bedrock ルート]** 断った要求でメンバーに AWS の認証情報の更新を促していた ([#3891](https://github.com/k-k1/agent-fleet/issues/3891))

---
## [0.44.0](0.44.0.ja.md) — 2026-11-12

**CLI ピン** — Claude Code 2.1.322 / Codex 0.167.1 / Copilot 1.0.109 / OpenCode 2.2.7 / Muse Code 1.4.15-R8339.1

**New / Improved**

- **[スケジュール]** ゲート付きのスケジュール: 保存した作業項目クエリの結果が変わったときだけ動かす（発火の上限つき） ([#1763](https://github.com/k-k1/agent-fleet/issues/1763), [#3809](https://github.com/k-k1/agent-fleet/issues/3809))
- **[チャットブリッジ]** Discord・Slack から `!start` で新しいセッション、`!attach` でスレッドを別のセッションへ ([#1566](https://github.com/k-k1/agent-fleet/issues/1566))
- **[ウォッチ]** Bitbucket Pipelines の実行と次の実行。2 つの CI で共通の `ci.run.*` ([#3875](https://github.com/k-k1/agent-fleet/issues/3875))
- **[設定/マシン]** 動いていない作業コピーのビルド成果物を消す ([#3800](https://github.com/k-k1/agent-fleet/issues/3800))
- **[設定/マシン]** 自分で作った古い `~/.af-work` のフォルダを、日数で 1 つずつ消す ([#3881](https://github.com/k-k1/agent-fleet/issues/3881))
- **[設定/マシン]** `~/repos` のどのラッパーも使っていない Gradle のバージョンをツールのキャッシュの行に ([#3202](https://github.com/k-k1/agent-fleet/issues/3202))
- **[メモリ]** Muse Code 自身のメモリをスナップショットに残し、エージェントメモリのスイッチで取り込む ([#3860](https://github.com/k-k1/agent-fleet/issues/3860), [#3858](https://github.com/k-k1/agent-fleet/issues/3858))
- **[メモリ]** 自動整理がメモリの退役を提案（課題・PR の状態を確認） ([#3788](https://github.com/k-k1/agent-fleet/issues/3788))
- **[メモリ]** lint の自動マーク: アイドルの間に `af-memory lint --apply`、既定はオフ ([#3767](https://github.com/k-k1/agent-fleet/issues/3767))
- **[メモリ]** エージェントメモリのスイッチの説明を実際の動きに。エージェント自身のメモリの呼び方を 1 つに ([#3856](https://github.com/k-k1/agent-fleet/issues/3856), [#3857](https://github.com/k-k1/agent-fleet/issues/3857))
- **[外観]** このブラウザだけの「**文字のコントラスト**」（標準・強め・最強） ([#3786](https://github.com/k-k1/agent-fleet/issues/3786))
- **[ecs-ec2]** 応答しないスロットを監査記録と `af-dark-since` タグで知らせる（検知のみ） ([#2450](https://github.com/k-k1/agent-fleet/issues/2450))
- **[起動導線]** ホームでの起動も「作業を始める」ダイアログで ([#3785](https://github.com/k-k1/agent-fleet/issues/3785))
- **[使用量]** 再起動のあとでもセッションの使用量が時間内に返る ([#3885](https://github.com/k-k1/agent-fleet/issues/3885))
- **[Console]** アーカイブした日の表示、一部だけの費用の月の表記、サインアウトしても残る左ペインの折りたたみ ([#3874](https://github.com/k-k1/agent-fleet/issues/3874), [#3843](https://github.com/k-k1/agent-fleet/issues/3843), [#3787](https://github.com/k-k1/agent-fleet/issues/3787))
- **[ECS]** `update.sh` は任意のスタック（50-tts・60-engines）が失敗しても続け、0 以外で終わる ([#3555](https://github.com/k-k1/agent-fleet/issues/3555))
- **[ECS]** `30-ingress` がインラインの上限を超えられるように（超えたら S3 経由でデプロイ） ([#3550](https://github.com/k-k1/agent-fleet/issues/3550))

**Fixed**

- **[AWS]** aws-cli 2.36 で Console の AWS サインインが「starting」のまま。リンクが出ないログインは 1 分で失敗 ([#3837](https://github.com/k-k1/agent-fleet/issues/3837), [#3839](https://github.com/k-k1/agent-fleet/issues/3839))
- **[プレビュー]** ロードバランサーの後ろで、1 分無通信のブラウザペインが切れる ([#3842](https://github.com/k-k1/agent-fleet/issues/3842))
- **[bitbucket]** 2 つのプロセスが同時にトークンを更新すると接続が壊れる ([#3736](https://github.com/k-k1/agent-fleet/issues/3736))
- **[ウォッチ]** 消えた PR のウォッチがポーリングを続ける。新しい 20 件の後ろの実行をワークフローのウォッチが見落とす ([#3780](https://github.com/k-k1/agent-fleet/issues/3780))
- **[MCP]** MCP のフォームの「ウォッチのソース」がテナントのスイッチに従わない ([#3844](https://github.com/k-k1/agent-fleet/issues/3844), [#3865](https://github.com/k-k1/agent-fleet/issues/3865))
- **[作業項目]** 覚えた Jira のリポジトリが別のタブの保存で失われ、忘れさせられない ([#3775](https://github.com/k-k1/agent-fleet/issues/3775))
- **[セキュリティ]** `AF_ROUTE_ISSUE_TOKEN` がタスク定義の環境変数に平文で書かれていた ([#3452](https://github.com/k-k1/agent-fleet/issues/3452))

---
## [0.43.0](0.43.0.ja.md) — 2026-11-10

**CLI ピン** — Claude Code 2.1.321 / Copilot 1.0.108 / rtk 1.2.0

**New / Improved**

- **[ウォッチ]** `watch` / `list_watches` / `unwatch` で PR のチェック・コンフリクト・レビュー・マージを待つ（GitHub・Bitbucket）。通知は親へも送れる ([#3627](https://github.com/k-k1/agent-fleet/issues/3627), [#3628](https://github.com/k-k1/agent-fleet/issues/3628))
- **[ウォッチ]** PR に紐づかない GitHub Actions の実行やワークフローの次の実行を `watch` で待つ ([#3779](https://github.com/k-k1/agent-fleet/issues/3779))
- **[ウォッチ]** 最長 30 日の `watch` のタイマー。停止中の Workspace を起動することもできる ([#3632](https://github.com/k-k1/agent-fleet/issues/3632))
- **[ウォッチ]** メンバーの MCP サーバーをウォッチのソースに（テナントの **ウォッチのソース** で許可） ([#3631](https://github.com/k-k1/agent-fleet/issues/3631))
- **[ウォッチ]** webhook での通知: 公開リポジトリは `AF_GITHUB_WEBHOOK_SECRET`、非公開は `af-watch-hook` ([#3630](https://github.com/k-k1/agent-fleet/issues/3630), [#3751](https://github.com/k-k1/agent-fleet/issues/3751))
- **[メモリ]** 任意のメモリの自動整理: モデルが下書きした提案をプレビューして承認・取り消し ([#3497](https://github.com/k-k1/agent-fleet/issues/3497), [#3702](https://github.com/k-k1/agent-fleet/issues/3702), [#3720](https://github.com/k-k1/agent-fleet/issues/3720))
- **[メモリ]** メモリのリントレポートと `af-memory lint-rename` ([#3443](https://github.com/k-k1/agent-fleet/issues/3443), [#3571](https://github.com/k-k1/agent-fleet/issues/3571), [#3496](https://github.com/k-k1/agent-fleet/issues/3496))
- **[メモリ]** `memory_patch` と `memory_feedback`（外部の `/mcp` にも） ([#3441](https://github.com/k-k1/agent-fleet/issues/3441), [#3496](https://github.com/k-k1/agent-fleet/issues/3496), [#3649](https://github.com/k-k1/agent-fleet/issues/3649), [#3636](https://github.com/k-k1/agent-fleet/issues/3636))
- **[メモリ]** アーカイブ・置き換え済みのメモリをエージェントと Claude Code への書き戻しから外す ([#3495](https://github.com/k-k1/agent-fleet/issues/3495))
- **[Workspace]** サインイン時に停止中の Workspace を起動（テナントごと、メンバーは個別にやめられる） ([#2031](https://github.com/k-k1/agent-fleet/issues/2031))
- **[Workspace]** アイドルの Workspace を新しいイメージで再起動（任意） ([#3656](https://github.com/k-k1/agent-fleet/issues/3656))
- **[使用量]** 月ごとの稼働時間とクラウド費用、前月からの増減 ([#3383](https://github.com/k-k1/agent-fleet/issues/3383), [#3609](https://github.com/k-k1/agent-fleet/issues/3609))
- **[テナント]** テナントごとの **PAT の最長有効期間** ([#3465](https://github.com/k-k1/agent-fleet/issues/3465))
- **[作業項目]** 詳細パネルから Bitbucket Cloud の PR をマージ、マージ可否も表示
- **[外観]** **色をランダムに**（開くたび・1 時間ごと・毎日）と 🎲 での選び直し ([#3738](https://github.com/k-k1/agent-fleet/issues/3738))
- **[ecs]** `20-platform` のパラメータ `MasterKeyKmsKeyArn` で `/af-cp/master-key` を自分の KMS 鍵で暗号化 ([#3470](https://github.com/k-k1/agent-fleet/issues/3470))
- **[認証]** 弱い `AF_MASTER_KEY` / `AF_COOKIE_SECRET` では Control Plane が起動しない。Cookie は既定で用途ごとの鍵 ([#3552](https://github.com/k-k1/agent-fleet/issues/3552))
- **[セキュリティ]** Console は自分のスクリプトだけを実行。Markdown の外部画像はクリックで読み込む ([#3454](https://github.com/k-k1/agent-fleet/issues/3454), [#3458](https://github.com/k-k1/agent-fleet/issues/3458))
- **[ファイル]** Markdown の分割表示の連動スクロール、タブの表示モードとスクロール位置を保持 ([#3659](https://github.com/k-k1/agent-fleet/issues/3659), [#3662](https://github.com/k-k1/agent-fleet/issues/3662))
- **[作業項目]** Jira からの起動でリポジトリを選ばせ、プロジェクトごとに覚える ([#3770](https://github.com/k-k1/agent-fleet/issues/3770))
- **[PR フィードバック]** ウォッチ中の内容を繰り返さない、レビュー通知は新しい点を示す、ベースが進んでもコンフリクトを再通知しない ([#3629](https://github.com/k-k1/agent-fleet/issues/3629), [#3732](https://github.com/k-k1/agent-fleet/issues/3732))
- **[ミラー]** スキルの候補が単語の先頭で一致 ([#3614](https://github.com/k-k1/agent-fleet/issues/3614))
- **[agy]** 使用量のポップオーバーに **失敗した呼び出しで判明した上限** ([#3744](https://github.com/k-k1/agent-fleet/issues/3744))
- **[作業項目]** 種別の行にトラッカーの課題タイプ ([#3734](https://github.com/k-k1/agent-fleet/issues/3734))
- **[bitbucket]** `bkt` が拒否時に足りないスコープを示す ([#3570](https://github.com/k-k1/agent-fleet/issues/3570))

**Fixed**

- **[設定]** 権限確認のスイッチが逆になっていた ([#3688](https://github.com/k-k1/agent-fleet/issues/3688))
- **[jira]** 更新したトークンが古いコピーで上書きされ接続が使えなくなる（Bitbucket も） ([#3723](https://github.com/k-k1/agent-fleet/issues/3723))
- **[ミラー]** 縦に長い・rtk が書き換えた Bash のダイアログで許可が失敗、claude が閉じたあともカードが残る ([#3601](https://github.com/k-k1/agent-fleet/issues/3601), [#3725](https://github.com/k-k1/agent-fleet/issues/3725))
- **[ファイル]** タブの切り替えで未保存の編集が失われる ([#3663](https://github.com/k-k1/agent-fleet/issues/3663))
- **[agy]** 会話の翻訳の失敗、日英混在の応答に翻訳ボタンが出ない ([#3745](https://github.com/k-k1/agent-fleet/issues/3745), [#3746](https://github.com/k-k1/agent-fleet/issues/3746), [#3747](https://github.com/k-k1/agent-fleet/issues/3747))
- **[muse]** 再開・フォークで af のツールが消える、応答が終わるまで出ない、失敗した下書きが出る ([#3611](https://github.com/k-k1/agent-fleet/issues/3611), [#3612](https://github.com/k-k1/agent-fleet/issues/3612), [#3676](https://github.com/k-k1/agent-fleet/issues/3676))
- **[セッション]** `get_session_output` が書き途中の応答の続きを読み飛ばす ([#3618](https://github.com/k-k1/agent-fleet/issues/3618))
- **[ecs-ec2]** opencode のターミナル UI が起動しない ([#3682](https://github.com/k-k1/agent-fleet/issues/3682))
- **[kubernetes]** Workspace からテナントの OAuth の MCP トークンとスケジュール実行の結果の一部が失敗 ([#3761](https://github.com/k-k1/agent-fleet/issues/3761))
- **[Console]** 持ち越した質問の Markdown・組み込み MCP の **無効化**・使用量の経過表示・AWS の行のボタン・別タブのテーマ・チャットブリッジの説明 ([#3597](https://github.com/k-k1/agent-fleet/issues/3597), [#3621](https://github.com/k-k1/agent-fleet/issues/3621), [#3703](https://github.com/k-k1/agent-fleet/issues/3703), [#3573](https://github.com/k-k1/agent-fleet/issues/3573), [#3741](https://github.com/k-k1/agent-fleet/issues/3741), [#3667](https://github.com/k-k1/agent-fleet/issues/3667))
- **[メモリ]** メモリのバックグラウンドレビューを廃止し、承認待ちの提案は一度だけ書き出す ([#3440](https://github.com/k-k1/agent-fleet/issues/3440))

## [0.42.0](0.42.0.ja.md) — 2026-11-08

**CLI ピン** — Claude Code 2.1.319 / OpenCode 2.2.6 / Copilot 1.0.107 / Antigravity 1.5.3

**New / Improved**

- **[設定]** 設定 › エージェント のカードを一度に描き、カードごとに **確認中…** のチップを出す ([#3385](https://github.com/k-k1/agent-fleet/issues/3385))
- **[作業項目]** 詳細パネルに状態を色付きのピルで表示 ([#3542](https://github.com/k-k1/agent-fleet/issues/3542))
- **[ターミナル]** セッションが止まったペインは固まらずにそう表示し、**再開** を案内 ([#3472](https://github.com/k-k1/agent-fleet/issues/3472))
- **[ECS]** `30-ingress` のパラメータ `EgressEventRetentionDays` で egress イベントの保持日数を指定 ([#3403](https://github.com/k-k1/agent-fleet/issues/3403))
- **[認証]** native 以外では `AUTH` の指定が必須。`AUTH=dev` は `AF_ALLOW_INSECURE_DEV_AUTH=1` が要り、https の背後では拒否 ([#3485](https://github.com/k-k1/agent-fleet/issues/3485))
- **[認証]** 弱い `AF_MASTER_KEY` / `AF_COOKIE_SECRET` にバナー。用途別の Cookie 鍵（`AF_COOKIE_PURPOSE_KEYS`）を選んでオンにできる ([#3499](https://github.com/k-k1/agent-fleet/issues/3499))
- **[セキュリティ]** ワークスペースのブリッジトークンを ECS のタスク定義から外し、メンバーごとのエポックと `af-cp advance-bridge-epochs` を追加 ([#3452](https://github.com/k-k1/agent-fleet/issues/3452))
- **[ターミナル]** ターミナル内からのクリップボード書き込みは確認してから。**マウスドラッグ直後は確認なしでコピー** を選べる ([#3487](https://github.com/k-k1/agent-fleet/issues/3487), [#3518](https://github.com/k-k1/agent-fleet/issues/3518))
- **[セッション]** ハンドオフの最初のメッセージは入力欄に入るだけで、送信はメンバーが押す ([#3488](https://github.com/k-k1/agent-fleet/issues/3488))
- **[MCP]** MCP の OAuth で信頼するクライアントをコールバックのパスまで固定できる。使われない動的登録は 24 時間で期限切れ ([#3486](https://github.com/k-k1/agent-fleet/issues/3486))
- **[監査]** ロールの変更・テナントの作成・メンバーの上限・ワークスペースの停止を監査に記録。claude の Bash 監査行はプログラムとサブコマンドだけ ([#3500](https://github.com/k-k1/agent-fleet/issues/3500), [#3501](https://github.com/k-k1/agent-fleet/issues/3501))
- **[内部 git]** push で壊れたオブジェクトを検査 ([#3493](https://github.com/k-k1/agent-fleet/issues/3493))

**Fixed**

- **[リーパー]** 入力のないままつながったターミナル・ターミナルの自動応答・再接続・表示中のブラウザペインで、セッションとワークスペースがアイドルで止まらなかった ([#3460](https://github.com/k-k1/agent-fleet/issues/3460), [#3461](https://github.com/k-k1/agent-fleet/issues/3461), [#3473](https://github.com/k-k1/agent-fleet/issues/3473), [#3462](https://github.com/k-k1/agent-fleet/issues/3462))
- **[ミラー]** 折り返し・複数行・「Dangerous rm operation」の Bash コマンドで許可カードの「許可」が失敗した ([#3491](https://github.com/k-k1/agent-fleet/issues/3491), [#3521](https://github.com/k-k1/agent-fleet/issues/3521))
- **[ミラー]** 別のタブにいる間やバックグラウンド作業中に終わった応答が自動翻訳されなかった ([#3437](https://github.com/k-k1/agent-fleet/issues/3437))
- **[opencode]** コンテキスト長はあるが出力上限が無いエンジンで compaction しなかった ([#3559](https://github.com/k-k1/agent-fleet/issues/3559))
- **[セキュリティ]** 別サイトからの Cookie 書き込み、フレーム埋め込み、リダイレクト先と中継パスの検査、テナントの OIDC エンドポイント、Jira / Bitbucket のコールバックの結び付け ([#3448](https://github.com/k-k1/agent-fleet/issues/3448), [#3508](https://github.com/k-k1/agent-fleet/issues/3508), [#3490](https://github.com/k-k1/agent-fleet/issues/3490), [#3506](https://github.com/k-k1/agent-fleet/issues/3506), [#3481](https://github.com/k-k1/agent-fleet/issues/3481))
- **[テナント]** 招待で別テナントの ID のメールが書き換わる、テナント IdP の ID が他テナントに所属できる、PAT と管理画面にテナントの規則がかからない、メンバーを外しても PAT と MCP の許可が残る。PAT は必ず期限付き ([#3451](https://github.com/k-k1/agent-fleet/issues/3451), [#3489](https://github.com/k-k1/agent-fleet/issues/3489), [#3450](https://github.com/k-k1/agent-fleet/issues/3450))
- **[セキュリティ]** ComfyUI のジョブがメンバー間で見える、チャットの返信がシェル / SSM セッションに入る、共有の提案に表示されない項目、通知 ID の衝突 ([#3482](https://github.com/k-k1/agent-fleet/issues/3482), [#3507](https://github.com/k-k1/agent-fleet/issues/3507), [#3483](https://github.com/k-k1/agent-fleet/issues/3483))
- **[プレビュー]** パス形式のプレビューはプレビュードメインへリダイレクト、無ければサンドボックス。描画した Markdown からフォーム・インラインスタイル・Console の API を指すメディアを除去 ([#3447](https://github.com/k-k1/agent-fleet/issues/3447), [#3449](https://github.com/k-k1/agent-fleet/issues/3449))
- **[ファイル]** 名前の変更・アップロード・シンボリックリンクでファイルブラウザの拒否リストを越えられた、サブモジュールの準備で `.gitmodules` の名前を検査していなかった ([#3502](https://github.com/k-k1/agent-fleet/issues/3502), [#3484](https://github.com/k-k1/agent-fleet/issues/3484))
- **[セキュリティ]** ログ・監査行・エラー本文・中継ヘッダの資格情報、取り込みのトークンを別ホストへ送りうる、スロットのロールが CP のパラメータを読める ([#3501](https://github.com/k-k1/agent-fleet/issues/3501), [#3453](https://github.com/k-k1/agent-fleet/issues/3453), [#3446](https://github.com/k-k1/agent-fleet/issues/3446))
- **[ECS]** EFS のファイルシステムポリシーでアクセスポイントと TLS を必須に。`update.sh` の前に `10-data` をデプロイ ([#3445](https://github.com/k-k1/agent-fleet/issues/3445))

## [0.41.0](0.41.0.ja.md) — 2026-11-06

**CLI ピン** — Claude Code 2.1.318 / Codex 0.167.0 / Copilot 1.0.106 / Antigravity 1.5.2 / Kiro 3.1.0

**New / Improved**

- **[claude]** ターミナルの claude セッションを Anthropic API キーで実行（起動ダイアログの **モデルのルート**）、従量課金 ([#3281](https://github.com/k-k1/agent-fleet/issues/3281), [#3344](https://github.com/k-k1/agent-fleet/issues/3344), [#3317](https://github.com/k-k1/agent-fleet/issues/3317))
- **[claude]** サブスクリプションのルートで利用枠に止まったセッションに **API ルートで続ける**。費用の確認つき・一方向 ([#3283](https://github.com/k-k1/agent-fleet/issues/3283))
- **[セッション]** **PR へのフィードバックをセッションに伝える**（既定オフ）。CI の失敗と修正依頼を PR のセッションへ伝え、止まっていれば起動 ([#3129](https://github.com/k-k1/agent-fleet/issues/3129))
- **[egress]** AWS の egress ゲートウェイが **TCP ポート** のエントリで指定した宛先へ HTTP 以外の TCP（SSH git・DB）を通す。`00-network` のデプロイが必要 ([#3369](https://github.com/k-k1/agent-fleet/issues/3369), [#3399](https://github.com/k-k1/agent-fleet/issues/3399))
- **[ツールチェーン]** Temurin と並んで Amazon Corretto の JDK ([#3411](https://github.com/k-k1/agent-fleet/issues/3411))
- **[ecs-ec2]** Control Plane が Amazon の ECS 最適化 AMI に自分で追従。古いスロットは次の起動で置き換え、理由をスロットに表示 ([#3318](https://github.com/k-k1/agent-fleet/issues/3318))
- **[ミラー]** クラウドコマンドの実行行をツール呼び出しの中にたたみ、繰り返しをまとめる。`af-gcloud-exec` の実行も記録 ([#3329](https://github.com/k-k1/agent-fleet/issues/3329))
- **[console]** 稼働時間・クラウド費用・稼働のヒートマップに 今月 / 先月 / 直近30日 のプリセット ([#3383](https://github.com/k-k1/agent-fleet/issues/3383))
- **[ワークアイテム]** Issue と PR の URL をワークアイテムのモーダルで開く ([#3365](https://github.com/k-k1/agent-fleet/issues/3365))
- **[egress]** enforce でもツールチェーンとエージェント CLI のダウンロード元を既定で許可（`storage.googleapis.com` は引き続き任意） ([#3432](https://github.com/k-k1/agent-fleet/issues/3432))
- **[設定]** 設定 › エージェント の表示を高速化、Console を放置している間はリポジトリの取得を停止 ([#3385](https://github.com/k-k1/agent-fleet/issues/3385), [#3333](https://github.com/k-k1/agent-fleet/issues/3333))

**Fixed**

- **[ミラー]** 許可カードが違う選択肢を答えることがあった（常に許可が拒否に、拒否が許可に）。画面のダイアログに照らして答える。チャットブリッジも ([#3354](https://github.com/k-k1/agent-fleet/issues/3354), [#3359](https://github.com/k-k1/agent-fleet/issues/3359), [#3358](https://github.com/k-k1/agent-fleet/issues/3358))
- **[ミラー]** ターミナルの claude を止めるとプロンプトが残る残りのケース（最初のプロンプト・貼り付け・全角タイトル・双方向制御文字） ([#3345](https://github.com/k-k1/agent-fleet/issues/3345), [#3302](https://github.com/k-k1/agent-fleet/issues/3302), [#3372](https://github.com/k-k1/agent-fleet/issues/3372), [#3373](https://github.com/k-k1/agent-fleet/issues/3373), [#3375](https://github.com/k-k1/agent-fleet/issues/3375), [#3408](https://github.com/k-k1/agent-fleet/issues/3408))
- **[セッション]** ターミナルの codex・opencode を止めても、ターンやキューの指示が見えないまま進むことがあった ([#2607](https://github.com/k-k1/agent-fleet/issues/2607))
- **[エージェント]** CLI の自動更新で codex・copilot が動かなくなることがあった。次の起動で入れ直す ([#3416](https://github.com/k-k1/agent-fleet/issues/3416))
- **[ミラー]** 長い貼り付けが反映待ちのまま、入れ子の claude の会話がミラーに出る、長いターンの翻訳が断られる ([#3362](https://github.com/k-k1/agent-fleet/issues/3362), [#3355](https://github.com/k-k1/agent-fleet/issues/3355), [#3332](https://github.com/k-k1/agent-fleet/issues/3332))
- **[ターミナル]** ターミナルのタブを開くとシェルと SSM のセッションに `0;276;0c` が入力された ([#3337](https://github.com/k-k1/agent-fleet/issues/3337))
- **[アシスタント]** agy のアシスタントチャットがナレッジのフォルダ外を読むとターンが終わった ([#3412](https://github.com/k-k1/agent-fleet/issues/3412))
- **[console]** 表示モードで Backspace/Delete が効いた、メンバーごとのバーのずれ、EC2 プールの表のはみ出し、停滞の通知の再表示 ([#3381](https://github.com/k-k1/agent-fleet/issues/3381), [#3382](https://github.com/k-k1/agent-fleet/issues/3382), [#3384](https://github.com/k-k1/agent-fleet/issues/3384), [#3351](https://github.com/k-k1/agent-fleet/issues/3351))

## [0.40.0](0.40.0.ja.md) — 2026-11-03

**CLI ピン** — Claude Code 2.1.317 / Confluence CLI 2.31.0 を追加

**New / Improved**

- **[confluence]** `confluence` CLI を焼き込み、メンバーの Jira 接続でサインイン。テナントごとのオプトイン（Atlassian アプリに 10 個のスコープ、テナントの Jira カードで Confluence にチェック、メンバーは接続し直し） ([#2212](https://github.com/k-k1/agent-fleet/issues/2212), [#3266](https://github.com/k-k1/agent-fleet/issues/3266), [#3267](https://github.com/k-k1/agent-fleet/issues/3267), [#3309](https://github.com/k-k1/agent-fleet/issues/3309))
- **[セッション]** セッションの行の PR チップに修正依頼とマージコンフリクトの印（GitHub・Bitbucket） ([#3129](https://github.com/k-k1/agent-fleet/issues/3129))
- **[ミラー]** Claude のバックグラウンドコマンドを入力欄の上に一覧。動いている時間と「止まっているかもしれません」の警告。**停止** で 1 件ずつ終了 ([#3279](https://github.com/k-k1/agent-fleet/issues/3279))
- **[起動]** **メモに一時保存** で「作業を始める」の下書きと添付を退避、メモの **この内容で始める** で戻す ([#3289](https://github.com/k-k1/agent-fleet/issues/3289))
- **[claude]** 設定 › エージェント › Claude に **アイドル中の自動圧縮** のスイッチ ([#3303](https://github.com/k-k1/agent-fleet/issues/3303))
- **[設定 › マシン]** 使われなくなったファイルに、アーカイブから 7 日以内のセッションの作業フォルダ。確認のあとすぐ削除 ([#3299](https://github.com/k-k1/agent-fleet/issues/3299))
- **[設定]** タイムゾーンと地域の形式が Console に残っていた日時・グラフ、スケジュールの次回実行、Agent が書く文章（「ブラウザに合わせる」なら最後に使ったブラウザのゾーン）にも効く ([#3217](https://github.com/k-k1/agent-fleet/issues/3217))
- **[Console]** 見えたまま放置された Console は、作業中のものがなければ 10 分でライブ更新を一時停止。Control Plane と Agent のセッション一覧の読み取りを軽量化 ([#3235](https://github.com/k-k1/agent-fleet/issues/3235), [#3236](https://github.com/k-k1/agent-fleet/issues/3236), [#3231](https://github.com/k-k1/agent-fleet/issues/3231), [#3239](https://github.com/k-k1/agent-fleet/issues/3239), [#3255](https://github.com/k-k1/agent-fleet/issues/3255))
- **[アーカイブ]** 作業コピーのアーカイブ棚にアーカイブ済みの子セッションも並ぶ ([#3295](https://github.com/k-k1/agent-fleet/issues/3295))
- **[Console]** 作業項目の **たたむ** が見える位置に留まる。残っていたブラウザの確認ボックスを Console のダイアログに ([#3296](https://github.com/k-k1/agent-fleet/issues/3296), [#3307](https://github.com/k-k1/agent-fleet/issues/3307))
- **[エージェント]** Agent のエラーをさらに表示言語で。OpenCode 1.x を断るメッセージも ([#3227](https://github.com/k-k1/agent-fleet/issues/3227), [#3241](https://github.com/k-k1/agent-fleet/issues/3241), [#3246](https://github.com/k-k1/agent-fleet/issues/3246))

**Fixed**

- **[ミラー]** ターミナル（CLI）の Claude セッションを返答前に停止すると、止めたプロンプトが次のメッセージにつながり「反映待ち」のままになった ([#3290](https://github.com/k-k1/agent-fleet/issues/3290))
- **[ミラー]** 画像を貼った Claude のプロンプトを待ち行列に入れるとサムネイルが 2 つ出た ([#3284](https://github.com/k-k1/agent-fleet/issues/3284))
- **[llama.cpp]** llama.cpp をオフにしてもチャットのピルが「届いていません」で残った ([#3291](https://github.com/k-k1/agent-fleet/issues/3291))
- **[セッション]** 停滞したツリーの通知が、引き継ぎの提案から起動したセッションを提案した側の子として数えた ([#3243](https://github.com/k-k1/agent-fleet/issues/3243))
- **[jira]** Jira カードの「対象のサイト」に同じサイトが 2 回出ることがあった ([#3265](https://github.com/k-k1/agent-fleet/issues/3265))

## [0.39.0](0.39.0.ja.md) — 2026-11-02

**New / Improved**

- **[作業項目]** セッションがブランチの PR（GitHub・Bitbucket）、ブランチ名や PR タイトルの Jira キー、PR がクローズする Issue にリンク。`link_work_item` ツール。リンクの引き継ぎ。項目の詳細にリンクしたセッションの一覧（停止中も）と「外す」。マージ済み・クローズの PR は完了表示 ([#3134](https://github.com/k-k1/agent-fleet/issues/3134), [#3147](https://github.com/k-k1/agent-fleet/issues/3147), [#3166](https://github.com/k-k1/agent-fleet/issues/3166))
- **[通知]** セッションの PR のマージ・クローズ、GitHub ではマージ可能になったことを 1 回通知 ([#3131](https://github.com/k-k1/agent-fleet/issues/3131))
- **[セッション]** 自分の PR がすべて終わったセッションに **マージ済み** のチップ（確認のあとアーカイブ）。片付けでは確認対象 ([#3131](https://github.com/k-k1/agent-fleet/issues/3131))
- **[プランレビュー]** ライブのプランカードに「最大 N 回まで自動で再レビュー」 ([#2810](https://github.com/k-k1/agent-fleet/issues/2810))
- **[ホーム]** 「ひと目で」のタイル（マシン・稼働時間・エージェント・モデル使用量・使用量の上限） ([#2362](https://github.com/k-k1/agent-fleet/issues/2362))
- **[設定]** 設定 › 表示に地域の形式とタイムゾーン。Console の日時・数値と Markdown のエクスポートが従う ([#2185](https://github.com/k-k1/agent-fleet/issues/2185))
- **[ワークスペース]** Agent が応答しない実行中のワークスペースに「応答なし」のバッジ。テナント管理者にも表示・通知。`AF_AGENT_SILENT_STOP_AFTER` で自動停止も可 ([#3212](https://github.com/k-k1/agent-fleet/issues/3212), [#2518](https://github.com/k-k1/agent-fleet/issues/2518))
- **[管理]** メンバーのホームボリュームがほぼいっぱい、または起動時のインストール失敗をテナント管理者に通知 ([#2427](https://github.com/k-k1/agent-fleet/issues/2427))
- **[gke]** GKE の Terraform スタックに外向き通信のアーカイブ用 Cloud Storage バケット（任意）。実環境での受け入れ確認は未了 ([#2733](https://github.com/k-k1/agent-fleet/issues/2733))
- **[エージェント]** Antigravity・Cursor・Kiro・Muse Code のカードに再認証。ログイン切れのトーストがエージェント名を出す ([#3025](https://github.com/k-k1/agent-fleet/issues/3025), [#3122](https://github.com/k-k1/agent-fleet/issues/3122))
- **[使用量の上限]** 予約した自動再開を停止中のセッションにも表示。Claude・Codex の上限が早く解けたら前倒し、手で続けたら取り消し ([#3185](https://github.com/k-k1/agent-fleet/issues/3185), [#3186](https://github.com/k-k1/agent-fleet/issues/3186), [#3196](https://github.com/k-k1/agent-fleet/issues/3196))
- **[使用量]** 使用量のチップが Agent の再起動後も最後の読み取りを保持 ([#3127](https://github.com/k-k1/agent-fleet/issues/3127))
- **[ワークスペース]** 設定 › マシンのツールキャッシュに Maven と npx ([#3079](https://github.com/k-k1/agent-fleet/issues/3079))
- **[監査]** 接続と API キー、MCP サーバー、ロック、支出の上限の変更を監査 ([#2883](https://github.com/k-k1/agent-fleet/issues/2883))
- **[opencode]** OpenCode 1.x のサポート終了。1.x の起動は断り、戻すときは以前の 2.x へピン。`~/.local` に残った `opencode-ai` は取り除く ([#3132](https://github.com/k-k1/agent-fleet/issues/3132))

**Fixed**

- **[承認]** タイムアウトちょうどに決めた承認が、何も実行されていないのに承認済みと報告されることがあった ([#3042](https://github.com/k-k1/agent-fleet/issues/3042), [#3157](https://github.com/k-k1/agent-fleet/issues/3157))
- **[ミラー]** Claude の回答待ちの質問が 2 回描かれた ([#3190](https://github.com/k-k1/agent-fleet/issues/3190))
- **[作業項目]** 狭い画面で項目の詳細のセッションの行がダイアログからはみ出した ([#3175](https://github.com/k-k1/agent-fleet/issues/3175))

## [0.38.0](0.38.0.ja.md) — 2026-10-31

**CLI ピン** — Claude Code 2.1.316 / Codex 0.166.0 / Antigravity 1.4.12 / Kiro 2.37.0 / OpenCode 2.2.5

**New / Improved**

- **[AWS プロファイル]** 同じ IAM Identity Center ポータルのプロファイルが 1 つのサインイン（ログイン・ログアウト 1 回）を共有。既存のものは「1 つのサインインを共有」でまとめ、取り込みはまとめ方を提案 ([#3014](https://github.com/k-k1/agent-fleet/issues/3014), [#3077](https://github.com/k-k1/agent-fleet/issues/3077))
- **[AWS プロファイル]** `af-aws-exec` の実行をアカウント・ロール・リージョンつきで呼び出したセッションに表示。SSM のペインは使う ID を表示。プロファイルごとに各セッションで使う前の確認 ([#3050](https://github.com/k-k1/agent-fleet/issues/3050), [#3064](https://github.com/k-k1/agent-fleet/issues/3064))
- **[設定]** `~/.aws/config`・`~/.ssh/config`（SSM ホスト）・gcloud の構成をプレビューつきで取り込み（ブラウザ内で読む）。AWS プロファイルを `~/.aws/config` の断片として書き出し ([#3010](https://github.com/k-k1/agent-fleet/issues/3010), [#3017](https://github.com/k-k1/agent-fleet/issues/3017))
- **[ワークスペース]** 設定 › マシン にホームのボリューム全体の分類別の内訳 ([#3083](https://github.com/k-k1/agent-fleet/issues/3083))
- **[codex]** 再認証ボタン。取り消されたログインはログインの問題として表示し、サインインし直すまでプロンプトを断り、し直すと再開 ([#3021](https://github.com/k-k1/agent-fleet/issues/3021))
- **[ワークスペース]** アーカイブしたセッションの `~/.af-work` フォルダをアーカイブから 7 日後に削除 ([#3105](https://github.com/k-k1/agent-fleet/issues/3105))
- **[エージェントメモリ]** 外部からの `repository` 指定の保存で clone 済みリポジトリのプロジェクトを開始でき、`memory_projects` のリモートの形も受け付ける。大きなワークスペースで作業コピーの検索がタイムアウトしない ([#3032](https://github.com/k-k1/agent-fleet/issues/3032), [#3098](https://github.com/k-k1/agent-fleet/issues/3098), [#3045](https://github.com/k-k1/agent-fleet/issues/3045), [#3061](https://github.com/k-k1/agent-fleet/issues/3061))
- **[クラウドのログイン]** AWS・Google Cloud のログインのトーストがプロファイル・アカウント・ロールを別項目で示し、残り時間を数える ([#3023](https://github.com/k-k1/agent-fleet/issues/3023))
- **[作業項目]** GitHub がマージ可否を計算中の PR は確認中と示し、自動で確認し直す ([#3012](https://github.com/k-k1/agent-fleet/issues/3012))
- **[codex／ecs-ec2]** Codex の SQLite データベースを EFS でなくホームのボリュームに置く ([#3013](https://github.com/k-k1/agent-fleet/issues/3013))
- **[監査]** 監査ログに記録する Console の操作を追加（セッションのアーカイブ・復元・作り直し、ブランチの削除、ステージ、リポジトリの作成） ([#2883](https://github.com/k-k1/agent-fleet/issues/2883), [#3104](https://github.com/k-k1/agent-fleet/issues/3104))

**Fixed**

- **[使用量／予算]** Claude のサブエージェント・Workflow のエージェントのターンと長いセッションの古いターンが数えられず、サブエージェントの多いセッションが予算で止まらなかった。Cursor の Terminal のターンが「計測なし」にも数えられていた ([#3051](https://github.com/k-k1/agent-fleet/issues/3051), [#3054](https://github.com/k-k1/agent-fleet/issues/3054), [#3055](https://github.com/k-k1/agent-fleet/issues/3055), [#2495](https://github.com/k-k1/agent-fleet/issues/2495))
- **[claude]** 文言が変わった 5 時間の利用上限を利用上限として認識しなかった ([#3065](https://github.com/k-k1/agent-fleet/issues/3065))
- **[エディタ]** ダークテーマで選択した文字と一部の構文の色が読めなかった ([#3020](https://github.com/k-k1/agent-fleet/issues/3020), [#3046](https://github.com/k-k1/agent-fleet/issues/3046))
- **[作業項目]** ワークフローが待ち行列にある間やステータスの報告前に PR パネルが CI を成功と表示した ([#2992](https://github.com/k-k1/agent-fleet/issues/2992))
- **[セッション]** マネージドの Cursor セッションを止めるとクラッシュと記録され、自分から終了した Codex・OpenCode のサーバは停止と記録された ([#2996](https://github.com/k-k1/agent-fleet/issues/2996), [#3004](https://github.com/k-k1/agent-fleet/issues/3004))
- **[承認]** タイムアウトの瞬間に押した承認が、何も実行されていないのに承認済みと表示された ([#2964](https://github.com/k-k1/agent-fleet/issues/2964))
- **[MCP]** `create_session` の最初のプロンプトに「MCP 経由」の表示がなかった ([#3027](https://github.com/k-k1/agent-fleet/issues/3027))
- **[ワークツリー]** ワークツリーから作ったワークツリーが入れ子のフォルダ名になった ([#2991](https://github.com/k-k1/agent-fleet/issues/2991))
- **[UI 設定同期／ビューア]** 端末に空で保存された設定が画面を壊すことがあった。PDF の検索バーがフォーカスなしで開くことがあった ([#2970](https://github.com/k-k1/agent-fleet/issues/2970), [#2972](https://github.com/k-k1/agent-fleet/issues/2972))

## [0.37.0](0.37.0.ja.md) — 2026-10-30

**CLI ピン** — Antigravity 1.4.10 / OpenCode 2.2.1

**New / Improved**

- **[macOS]** Apple Silicon の Mac に単独利用で対応。Docker Desktop・OrbStack・colima 向けの `docker-compose.macos.yml`、または Linux VM（Lima・OrbStack）の中の `linux-arm64` native パッケージ ([#2960](https://github.com/k-k1/agent-fleet/issues/2960), [#2961](https://github.com/k-k1/agent-fleet/issues/2961))
- **[インストーラ]** `install.sh` が macOS での方法を案内、`install-compose.sh` が macOS で動き `shasum` で検証、`af update` が Linux 以外のホストで Linux 用パッケージを選ばない ([#2960](https://github.com/k-k1/agent-fleet/issues/2960))
- **[jira]** Markdown の表を Jira の表として送る ([#2943](https://github.com/k-k1/agent-fleet/issues/2943))
- **[agent／efs]** Agent がアーカイブ済み・停止中の claude セッションのファイルを裏で読み続けない ([#2850](https://github.com/k-k1/agent-fleet/issues/2850))
- **[内部]** Control Plane・Agent・Console のコードを整理（ADR 0124）。動作は変えていないつもり

**Fixed**

- **[ターミナル]** 並べたペインの文字が崩れ、クリックするまで直らなかった ([#2983](https://github.com/k-k1/agent-fleet/issues/2983))
- **[cursor]** 既定（Default）が CLI の最後に使ったモデルで動き、Free プランで拒否された。既定は Auto に ([#2928](https://github.com/k-k1/agent-fleet/issues/2928))
- **[UI 設定同期]** 保存された値のどれかが空だと、同期した設定が読み込まれなかった ([#2904](https://github.com/k-k1/agent-fleet/issues/2904))
- **[MCP]** リモート MCP クライアントがサインインの更新を 2 回同時に行うと接続が切れることがあった ([#2885](https://github.com/k-k1/agent-fleet/issues/2885))

## [0.36.0](0.36.0.ja.md) — 2026-10-28

**CLI ピン** — Claude Code 2.1.312 / Codex 0.165.0 / Copilot 1.0.105 / Antigravity 1.4.8 / Kiro 2.35.1 / OpenCode 2.2.0 / Muse Code 1.4.14-R7309.1

**New / Improved**

- **[スキル]** エージェントのスキルを読み取り専用で表示。個人のもの（Claude Code・Codex・OpenCode・Muse Code）は 設定 › スキル、リポジトリのもの（Cursor も）は行のメニューの スキル… ([#2792](https://github.com/k-k1/agent-fleet/issues/2792), [#2795](https://github.com/k-k1/agent-fleet/issues/2795))
- **[アシスタント]** 長引く利用上限・レート制限で表示前に失敗したチャットのターンを次のバックエンドで実行し直し、お知らせを残す。AI 補助の単発の生成も避ける。解除が近い制限では切り替えない。制限で失敗した圧縮とメモリのレビューは別のバックエンドで再試行しない ([#2780](https://github.com/k-k1/agent-fleet/issues/2780))
- **[作業項目]** 行に新しい動きの印、GitHub と Bitbucket の行にはコメント数 ([#2779](https://github.com/k-k1/agent-fleet/issues/2779))
- **[ワークスペース]** 設定 › マシン にメモリ逼迫のグラフ（測定のみ） ([#2516](https://github.com/k-k1/agent-fleet/issues/2516), [#2837](https://github.com/k-k1/agent-fleet/issues/2837))
- **[ビューア]** PDF ペインの検索。Ctrl/Cmd+F で全ページを探す専用の検索バー ([#2822](https://github.com/k-k1/agent-fleet/issues/2822))
- **[作業項目]** 権限の確認が通れば GitHub App でのサインインにも マージ ボタン ([#2753](https://github.com/k-k1/agent-fleet/issues/2753))
- **[計画レビュー]** この版から始めたレビューの「‹reviewer› で再レビュー」がどの端末でも出る ([#2496](https://github.com/k-k1/agent-fleet/issues/2496))
- **[ミラー]** Agent のバックアップから復元した Claude の会話にその旨を表示 ([#2740](https://github.com/k-k1/agent-fleet/issues/2740))
- **[作業項目]** コメントの投稿は Console からメンバー本人のものだけを受け付け、監査ログに記録 ([#2752](https://github.com/k-k1/agent-fleet/issues/2752))

**Fixed**

- **[チャット]** 打ち間違えたスラッシュコマンドが claude でずっと送信待ちだった。警告を表示 ([#2830](https://github.com/k-k1/agent-fleet/issues/2830))
- **[Jira]** 日本語の隣の Markdown が崩れ、`issue create -P` で親が付かなかった ([#2809](https://github.com/k-k1/agent-fleet/issues/2809), [#2812](https://github.com/k-k1/agent-fleet/issues/2812))
- **[opencode]** opencode 2 でエージェント指示のプレビューが空、`/new` のセッションの最初のターンで状態が更新されなかった ([#2799](https://github.com/k-k1/agent-fleet/issues/2799), [#2827](https://github.com/k-k1/agent-fleet/issues/2827))
- **[アシスタント]** Agent Fleet のメモリが有効でも claude 自身の自動メモリが有効だった ([#2488](https://github.com/k-k1/agent-fleet/issues/2488))
- **[ミラー]** 添付付きのスラッシュコマンドのチップに内部向けの指示が出ていた ([#2823](https://github.com/k-k1/agent-fleet/issues/2823))
- **[その他]** 通信の許可リストでの IPv6 の Control Plane URL、MCP の接続テストの時間切れ、設定の見出しの間隔 ([#2754](https://github.com/k-k1/agent-fleet/issues/2754), [#2820](https://github.com/k-k1/agent-fleet/issues/2820), [#2813](https://github.com/k-k1/agent-fleet/issues/2813))


## [0.35.0](0.35.0.ja.md) — 2026-10-26

**CLI ピン** — Claude Code 2.1.310 / Codex 0.164.0 / Antigravity 1.4.7 / OpenCode 2.1.4 / Muse Code 1.4.13-R6996.1 / rtk 1.1.0

**New / Improved**

- **[AWS / egress]** 任意の egress ゲートウェイ（`EgressRoute=gateway`、プレビュー）。ワークスペースの HTTP(S) の通信が専用の Elastic IP から出て、通信の許可リストが ECS のワークスペースにも効き、各接続を照合できたワークスペースと一緒に記録する。`pause.sh` / `standup.sh` で止めて戻す ([#2717](https://github.com/k-k1/agent-fleet/issues/2717), [#2728](https://github.com/k-k1/agent-fleet/issues/2728), [#2729](https://github.com/k-k1/agent-fleet/issues/2729), [#2742](https://github.com/k-k1/agent-fleet/issues/2742), [#2759](https://github.com/k-k1/agent-fleet/issues/2759), [#2665](https://github.com/k-k1/agent-fleet/issues/2665))
- **[AWS / ネットワーク]** ワークスペースに専用のサブネット、S3 エンドポイントに制限的なポリシー ([#2716](https://github.com/k-k1/agent-fleet/issues/2716), [#2657](https://github.com/k-k1/agent-fleet/issues/2657), [#2763](https://github.com/k-k1/agent-fleet/issues/2763))
- **[egress]** egress の生イベントを 30 日保存（`AF_EGRESS_EVENT_RETENTION_DAYS`）し、削除の前に S3・Google Cloud Storage・ローカルのディレクトリへアーカイブできる ([#2675](https://github.com/k-k1/agent-fleet/issues/2675), [#2699](https://github.com/k-k1/agent-fleet/issues/2699), [#2720](https://github.com/k-k1/agent-fleet/issues/2720), [#2732](https://github.com/k-k1/agent-fleet/issues/2732), [#2734](https://github.com/k-k1/agent-fleet/issues/2734))
- **[MCP]** テナント管理者が OAuth の MCP サーバーを配布する。事前登録したクライアントも付けられる ([#2479](https://github.com/k-k1/agent-fleet/issues/2479))
- **[MCP / メモリ]** メモリのツールにしか届かない `/mcp/memory`。外部から呼ぶメモリのツールはリポジトリの URL でプロジェクトを選ぶ ([#2764](https://github.com/k-k1/agent-fleet/issues/2764), [#2765](https://github.com/k-k1/agent-fleet/issues/2765), [#2766](https://github.com/k-k1/agent-fleet/issues/2766))
- **[MCP]** MCP トークンを 設定 › 外部からのアクセス › MCP トークン・接続アプリ へ移し、セッションに渡したトークンはスコープの範囲で全セッションに届くという警告を表示。この配備自身の `/mcp` はセッションの MCP サーバーとして登録できない ([#2680](https://github.com/k-k1/agent-fleet/issues/2680), [#2696](https://github.com/k-k1/agent-fleet/issues/2696), [#2677](https://github.com/k-k1/agent-fleet/issues/2677))
- **[作業項目]** 作業項目から GitHub のプルリクエストをマージする ([#2632](https://github.com/k-k1/agent-fleet/issues/2632))
- **[作業項目]** `pullrequest:write` があれば Bitbucket のプルリクエストに作業の報告をコメントする ([#2709](https://github.com/k-k1/agent-fleet/issues/2709))
- **[ツールチェーン]** JDK / Node.js の正確なパッチ・パッチの更新・インストールで取得する版の表示・古いパッチの整理・アンインストール ([#2624](https://github.com/k-k1/agent-fleet/issues/2624), [#2625](https://github.com/k-k1/agent-fleet/issues/2625), [#2646](https://github.com/k-k1/agent-fleet/issues/2646), [#2647](https://github.com/k-k1/agent-fleet/issues/2647), [#2648](https://github.com/k-k1/agent-fleet/issues/2648))
- **[セッション]** マネージドのセッションにも `$AF_WORK_DIR` と `$AF_SESSION_NAME`（opencode は共有サーバーの 2） ([#2431](https://github.com/k-k1/agent-fleet/issues/2431), [#2710](https://github.com/k-k1/agent-fleet/issues/2710), [#2715](https://github.com/k-k1/agent-fleet/issues/2715))
- **[opencode]** 共有サーバーで動く opencode 2 のターミナルのセッションで過去のメッセージから分岐。to-do を ToDo に表示 ([#2493](https://github.com/k-k1/agent-fleet/issues/2493))
- **[メモリ]** メモリブラウザで変更履歴と忘れたメモリを最後までさかのぼる。複数語の検索はすべての語を含むものを表示し、無ければ一部一致と分かるように表示 ([#2486](https://github.com/k-k1/agent-fleet/issues/2486))
- **[セッション]** 移動ダイアログに copilot と Antigravity のクォータ ([#2492](https://github.com/k-k1/agent-fleet/issues/2492))
- **[claude]** ログイン期限切れをリポジトリからの起動ダイアログにも表示。そのせいで送れなかった最初の指示に再認証ボタン ([#2494](https://github.com/k-k1/agent-fleet/issues/2494))
- **[ECS]** `30-ingress` でアイドルのタイマー・GitHub サインインの追加設定・LAN のエンジンを設定できる ([#2596](https://github.com/k-k1/agent-fleet/issues/2596))
- **[docker]** ワークスペース用リスナー（`AF_CP_INTERNAL_URL`）に対応 ([#2776](https://github.com/k-k1/agent-fleet/issues/2776))

**Fixed**

- **[ピアメッセージ]** 停止中の claude へのメッセージが再開時に失われても配達済みと報告されることがあった ([#2741](https://github.com/k-k1/agent-fleet/issues/2741))
- **[セッション]** ターミナルの停止で opencode・cursor・copilot を中断できないことがあった ([#2491](https://github.com/k-k1/agent-fleet/issues/2491))
- **[MCP]** 古い版からのアップグレード後、claude のセッションごとに `af` MCP サーバーが 2 つ動いていた ([#2678](https://github.com/k-k1/agent-fleet/issues/2678))
- **[多言語]** MCP の接続テストを含むエラーメッセージが表示言語にかかわらず日本語だった ([#2483](https://github.com/k-k1/agent-fleet/issues/2483), [#2721](https://github.com/k-k1/agent-fleet/issues/2721))
- **[ecs-ec2]** 停止（強制）でスロットのネットワークインターフェイスが残ることがあった ([#2524](https://github.com/k-k1/agent-fleet/issues/2524))
- **[管理]** ホームの容量を測る間、メンバー詳細が止まっていた ([#2425](https://github.com/k-k1/agent-fleet/issues/2425))
- **[egress]** Control Plane への報告に失敗すると観測が失われていた ([#2603](https://github.com/k-k1/agent-fleet/issues/2603))
- **[プレビュー]** 開発用 OIDC IdP がオーナーだけが開いたポートへのコールバックを拒否していた ([#2500](https://github.com/k-k1/agent-fleet/issues/2500))
- **[kubernetes]** ワークスペースからの AWS のインスタンスメタデータの探索を既定で無効に。ホームの空き不足の通知が出なかった ([#2498](https://github.com/k-k1/agent-fleet/issues/2498))
- **[その他]** MCP のサインイン・メモリの提案・メモリのインポートの上限・受信箱の添付・ツールチェーンの更新の見送り・表記 ([#2586](https://github.com/k-k1/agent-fleet/issues/2586), [#2689](https://github.com/k-k1/agent-fleet/issues/2689), [#2695](https://github.com/k-k1/agent-fleet/issues/2695), [#2690](https://github.com/k-k1/agent-fleet/issues/2690), [#2584](https://github.com/k-k1/agent-fleet/issues/2584), [#2487](https://github.com/k-k1/agent-fleet/issues/2487), [#2489](https://github.com/k-k1/agent-fleet/issues/2489), [#2499](https://github.com/k-k1/agent-fleet/issues/2499), [#2502](https://github.com/k-k1/agent-fleet/issues/2502), [#2484](https://github.com/k-k1/agent-fleet/issues/2484), [#2505](https://github.com/k-k1/agent-fleet/issues/2505))


## [0.34.1](0.34.1.ja.md) — 2026-10-23

**New / Improved**

- **[ECS]** `30-ingress` のパラメータ `McpEnabled`・`McpOAuth`・`McpOAuthTrustedHosts` で `/mcp` と MCP のサインインを有効にする。`SessionTtl`・`GithubAllowedEmails`・`KmsDataKeyCacheTtl` も設定できる ([#2595](https://github.com/k-k1/agent-fleet/issues/2595))

**Fixed**

- **[compose]** `.env.example` の `AF_MCP_ENABLED=1` では `/mcp` がオフのままだった。例を `true` に ([#2595](https://github.com/k-k1/agent-fleet/issues/2595))


## [0.34.0](0.34.0.ja.md) — 2026-10-23

**CLI ピン** — Claude Code 2.1.309 / Copilot 1.0.103 / Antigravity 1.4.5 / Cursor 2026.10.22-27dcf5f / Kiro 2.33.1 / OpenCode 2.1.3 / Muse Code 1.4.12-R6909.1

**New / Improved**

- **[MCP]** リモート MCP クライアント（claude.ai・ChatGPT・Claude Code など）がサインインで `/mcp` に接続する。接続済みアプリと最近の呼び出し・テナント単位のスイッチ・管理画面で信頼するクライアントのホスト・入力に **MCP 経由** の印 ([#2433](https://github.com/k-k1/agent-fleet/issues/2433), [#2434](https://github.com/k-k1/agent-fleet/issues/2434), [#2455](https://github.com/k-k1/agent-fleet/issues/2455), [#2457](https://github.com/k-k1/agent-fleet/issues/2457), [#2531](https://github.com/k-k1/agent-fleet/issues/2531), [#2542](https://github.com/k-k1/agent-fleet/issues/2542), [#2567](https://github.com/k-k1/agent-fleet/issues/2567))
- **[MCP]** OAuth が必要な MCP サーバーに設定からサインインし、セッションはワークスペース内の中継で使う ([#2479](https://github.com/k-k1/agent-fleet/issues/2479), [#2485](https://github.com/k-k1/agent-fleet/issues/2485), [#2549](https://github.com/k-k1/agent-fleet/issues/2549), [#2568](https://github.com/k-k1/agent-fleet/issues/2568), [#2580](https://github.com/k-k1/agent-fleet/issues/2580))
- **[MCP]** MCP サーバーの登録フォームをリモートサーバー前提に。表示名と認証方式を選ぶ ([#2550](https://github.com/k-k1/agent-fleet/issues/2550))
- **[ecs-ec2]** 応答しないプールのスロットを **停止（強制）** で止める ([#2449](https://github.com/k-k1/agent-fleet/issues/2449))
- **[ecs-ec2]** どのスロットでもホスト用に 2 GiB を残し、ECS と SSM のエージェントをメモリの回収から守る ([#2451](https://github.com/k-k1/agent-fleet/issues/2451), [#2452](https://github.com/k-k1/agent-fleet/issues/2452))
- **[ecs-ec2]** 停止しきれないタスクの後ろで止まった開始をブロック中と表示する ([#2447](https://github.com/k-k1/agent-fleet/issues/2447))
- **[ファイル]** フォルダのコンテキストメニューに「ここでシェルを開く」 ([#2460](https://github.com/k-k1/agent-fleet/issues/2460))
- **[jira]** `jira issue comment edit` と `delete` ([#2477](https://github.com/k-k1/agent-fleet/issues/2477))
- **[jira]** やり直し・時間切れ・作成が時間切れになったときの候補表示。エージェントへの指示で Atlassian の MCP ツールを優先できる ([#2476](https://github.com/k-k1/agent-fleet/issues/2476), [#2532](https://github.com/k-k1/agent-fleet/issues/2532), [#2538](https://github.com/k-k1/agent-fleet/issues/2538), [#2539](https://github.com/k-k1/agent-fleet/issues/2539), [#2543](https://github.com/k-k1/agent-fleet/issues/2543))
- **[muse]** Muse Code 1.4.12 と新しい種類の記録 ([#2575](https://github.com/k-k1/agent-fleet/issues/2575))
- **[muse]** Muse Code のコントリビューターモードの設定 ([#2535](https://github.com/k-k1/agent-fleet/issues/2535))

**Fixed**

- **[copilot]** copilot が 1.0.103 に自分で更新されるとセッションが始まらなくなっていた ([#2576](https://github.com/k-k1/agent-fleet/issues/2576))
- **[ecs-ec2]** 「開始中」のまま止まったワークスペースを停止できず、サイズ変更後の開始が応答しないスロットで時間切れになっていた ([#2446](https://github.com/k-k1/agent-fleet/issues/2446), [#2448](https://github.com/k-k1/agent-fleet/issues/2448))
- **[ecs-ec2]** `AF_ECS_EC2_HOST_RESERVE_MB=0` が `auto` として扱われていた ([#2503](https://github.com/k-k1/agent-fleet/issues/2503))
- **[ワークスペース]** `~/.af-work` の下にメンバーが作ったフォルダが起動時に消されることがあった ([#2454](https://github.com/k-k1/agent-fleet/issues/2454))
- **[ミラー]** 書き終わったばかりの返答が一瞬消えることがあった ([#2564](https://github.com/k-k1/agent-fleet/issues/2564))
- **[opencode]** 共有サーバーの再起動後、ターミナルペインがつながらないままになることがあった ([#2432](https://github.com/k-k1/agent-fleet/issues/2432))
- **[MCP]** ChatGPT が `/mcp` のツール一覧を不正なスキーマのため拒否していた ([#2540](https://github.com/k-k1/agent-fleet/issues/2540))
- **[プレビュー]** Control Plane のエラーの後でプレビューの設定項目が隠れたままになっていた ([#2317](https://github.com/k-k1/agent-fleet/issues/2317))
- **[コマンドパレット]** 選択が一覧の外に出ることがあった ([#2504](https://github.com/k-k1/agent-fleet/issues/2504), [#2554](https://github.com/k-k1/agent-fleet/issues/2554))

## [0.33.0](0.33.0.ja.md) — 2026-10-21

**CLI ピン** — Claude Code 2.1.305 / Copilot 1.0.101 / Antigravity 1.4.3 / Cursor 2026.10.19-6bbf2c4 / OpenCode 2.1.1 / Muse Code 1.4.11-R6667.1

**New / Improved**

- **[メンバー]** メンバー画面をメンバーごとのカードに：状態バッジ・絞り込み・並べ替え・検索・セッション数・最終アクティブ・home ディスク・メモリと CPU ([#2385](https://github.com/k-k1/agent-fleet/issues/2385), [#2388](https://github.com/k-k1/agent-fleet/issues/2388), [#2389](https://github.com/k-k1/agent-fleet/issues/2389))
- **[ワークスペース]** home ディスクの空き不足と CLI のインストール失敗をメンバーとテナント管理者に示し、その種類の開始は理由を添えて断る ([#2383](https://github.com/k-k1/agent-fleet/issues/2383), [#2398](https://github.com/k-k1/agent-fleet/issues/2398))
- **[コマンドパレット]** メモリ モードでエージェントメモリを検索する ([#2407](https://github.com/k-k1/agent-fleet/issues/2407))
- **[コマンドパレット]** パレットのキー＋Shift でモードを逆順に、PageUp/PageDown でページ移動。モードのヒントは別の行に ([#2412](https://github.com/k-k1/agent-fleet/issues/2412), [#2421](https://github.com/k-k1/agent-fleet/issues/2421))
- **[プレビュー]** Markdown 中のループバック URL をそのポートのワークスペースプレビューで開く ([#2414](https://github.com/k-k1/agent-fleet/issues/2414), [#2419](https://github.com/k-k1/agent-fleet/issues/2419), [#2426](https://github.com/k-k1/agent-fleet/issues/2426))
- **[セッション間メッセージ]** セッションツリー全体が 15 分アイドルなら親に一度だけ通知する ([#2397](https://github.com/k-k1/agent-fleet/issues/2397))
- **[ミラー]** ターミナルの返答の `$AF_WORK_DIR` のパスをリンクに。ファイルのメニューからフォルダやフォルダのギャラリーを開く ([#2429](https://github.com/k-k1/agent-fleet/issues/2429))
- **[セッション]** kiro を移動先に選べる ([#2252](https://github.com/k-k1/agent-fleet/issues/2252))
- **[引き継ぎ]** 引き継ぎファイルを Console の言語で書き、捨てた入力を載せ、古い読み取り専用の呼び出しを省く ([#2233](https://github.com/k-k1/agent-fleet/issues/2233))
- **[muse]** Muse Code 1.4.11 と新しい種類の記録に対応 ([#2394](https://github.com/k-k1/agent-fleet/issues/2394))
- **[ECS]** `pause.sh` が休止中は NAT ゲートウェイを削除し、休止中の RDS インスタンスを止めたままにする ([#2386](https://github.com/k-k1/agent-fleet/issues/2386))

**Fixed**

- **[ワークスペース]** 起動時の CLI のインストールが途中で失敗しても成功と記録され、壊れたバイナリが残っていた ([#2384](https://github.com/k-k1/agent-fleet/issues/2384))

## [0.32.1](0.32.1.ja.md) — 2026-10-19

**CLI ピン** — Claude Code 2.1.303

**New / Improved**

- **[メモリ管理]** テナント管理者が外部からの Agent Fleet メモリ利用を止められる。既定は許可 ([#2318](https://github.com/k-k1/agent-fleet/issues/2318))
- **[課題管理]** Jira カードが Jira Software のスコープ不足を表示する ([#2372](https://github.com/k-k1/agent-fleet/issues/2372), [#2377](https://github.com/k-k1/agent-fleet/issues/2377))

**Fixed**

- **[メモリ管理]** メモリの提案がオンにしたとたん自動で動いていた。自動のレビューは別スイッチ（既定オフ）に ([#2358](https://github.com/k-k1/agent-fleet/issues/2358), [#2356](https://github.com/k-k1/agent-fleet/issues/2356))
- **[opencode]** 止めたセッションの会話履歴が空だった ([#2379](https://github.com/k-k1/agent-fleet/issues/2379))
- **[ワークスペース]** `jira init` なしでは `jira issue create -p KEY` が失敗し、別プロジェクトの課題タイプを使っていた ([#2369](https://github.com/k-k1/agent-fleet/issues/2369), [#2373](https://github.com/k-k1/agent-fleet/issues/2373))
- **[課題管理]** Jira の作業項目の最初のプロンプトが `jira` CLI でなく Jira MCP サーバーを指していた ([#2367](https://github.com/k-k1/agent-fleet/issues/2367))
- **[MCP]** ロードバランサーの後ろでセッションを失うサーバーでも接続テストが成功していた ([#2368](https://github.com/k-k1/agent-fleet/issues/2368))

## [0.32.0](0.32.0.ja.md) — 2026-10-18

**CLI ピン** — Claude Code 2.1.302 / Codex 0.163.0 / Copilot 1.0.98 / Antigravity 1.4.2 / Cursor 2026.10.16-e3cb207 / Kiro 2.32.0 / OpenCode 2.0.32 / Muse Code 1.4.10-R6427.1

**New / Improved**

- **[セッション]** 引き継ぎファイルを付けてセッションを別のエージェントへ移す。利用上限の帯から移動を勧める ([#2182](https://github.com/k-k1/agent-fleet/issues/2182), [#2254](https://github.com/k-k1/agent-fleet/issues/2254))
- **[セッション]** 会話を Markdown で書き出す：会話のみ・ツール名つき・ツールの出力つき ([#2183](https://github.com/k-k1/agent-fleet/issues/2183), [#2202](https://github.com/k-k1/agent-fleet/issues/2202))
- **[プレビュー]** プレビュー用ホストのアプリ向け開発用ログイン（開発用 OIDC IdP）。設定例とテスト用ペルソナつき、既定でオン ([#2218](https://github.com/k-k1/agent-fleet/issues/2218), [#2222](https://github.com/k-k1/agent-fleet/issues/2222), [#2223](https://github.com/k-k1/agent-fleet/issues/2223), [#2228](https://github.com/k-k1/agent-fleet/issues/2228), [#2304](https://github.com/k-k1/agent-fleet/issues/2304))
- **[ワークスペース]** Jira CLI `jira` を同梱し、Jira 接続でサインインする ([#2178](https://github.com/k-k1/agent-fleet/issues/2178))
- **[メモリ管理]** 実験的：終わったセッションからメモリを提案し、変更 › 提案で承認する。既定はオフ ([#1559](https://github.com/k-k1/agent-fleet/issues/1559), [#2320](https://github.com/k-k1/agent-fleet/issues/2320), [#2321](https://github.com/k-k1/agent-fleet/issues/2321))
- **[メモリ管理]** Agent Fleet の外のエージェントが `/mcp` で Agent Fleet メモリを使える。既定はオフ ([#1988](https://github.com/k-k1/agent-fleet/issues/1988), [#2329](https://github.com/k-k1/agent-fleet/issues/2329))
- **[メモリ管理]** 設定をエージェントメモリとメモリのスナップショットに分け、メモリは一覧と詳細、取り込み・書き出しは 1 ページに ([#2324](https://github.com/k-k1/agent-fleet/issues/2324))
- **[opencode]** イメージが opencode 2（2.0.32）になる。会話は引き継がれる ([#2105](https://github.com/k-k1/agent-fleet/issues/2105), [#2134](https://github.com/k-k1/agent-fleet/issues/2134), [#2133](https://github.com/k-k1/agent-fleet/issues/2133))
- **[プラン]** 修正した計画を同じレビュー役で再レビューする。持ち越された計画も別セッションでレビューできる ([#2219](https://github.com/k-k1/agent-fleet/issues/2219), [#2211](https://github.com/k-k1/agent-fleet/issues/2211))
- **[エージェント]** アシスタントのチャットで Claude のログイン切れに再認証と再試行を出し、再認証はそのエージェントのカードを開く ([#2180](https://github.com/k-k1/agent-fleet/issues/2180), [#2177](https://github.com/k-k1/agent-fleet/issues/2177))
- **[エージェント]** ログイン更新のロック待ちをあきらめた claude がすぐ再開する ([#2231](https://github.com/k-k1/agent-fleet/issues/2231))
- **[アイドル停止]** バックグラウンド作業がワークスペースを起こしておくのは最長 2 時間（`background_hold_max`）。マネージドの cursor・kiro・codex・opencode のターンも 1 時間動きがなければ起こし続けない（ツール実行中・観測不能時は除く） ([#2338](https://github.com/k-k1/agent-fleet/issues/2338), [#1942](https://github.com/k-k1/agent-fleet/issues/1942))
- **[kiro]** ターミナルの承認待ちを kiro の記録ファイルから読む ([#2285](https://github.com/k-k1/agent-fleet/issues/2285))
- **[cursor]** ターミナルセッションがターンごとのトークン使用量を記録する ([#2286](https://github.com/k-k1/agent-fleet/issues/2286))
- **[セッション]** セッションメニューを区切りごとにまとめた ([#2189](https://github.com/k-k1/agent-fleet/issues/2189))
- **[エージェント]** claude での補助呼び出しがあなたの MCP サーバーを起動しない ([#2334](https://github.com/k-k1/agent-fleet/issues/2334))

**Fixed**

- **[セッション間メッセージ]** 作業中の claude ターミナルセッションへの長い・複数行のメッセージが切れていた。キュー待ち・拒否されたメッセージを「届いた」と答えていた ([#2195](https://github.com/k-k1/agent-fleet/issues/2195), [#2288](https://github.com/k-k1/agent-fleet/issues/2288), [#2299](https://github.com/k-k1/agent-fleet/issues/2299))
- **[エージェント種別]** `create_session` で種類を書き間違えると claude のセッションが始まっていた ([#2297](https://github.com/k-k1/agent-fleet/issues/2297))
- **[ワークツリー]** 2 つのリモートに同名のブランチがあるとリモートブランチへの切り替えがおかしくなっていた ([#2268](https://github.com/k-k1/agent-fleet/issues/2268))
- **[アイドル停止]** `workspace-agent` コマンドを動かすバックグラウンドシェルがワークスペースを起こしておく作業に数えられていなかった ([#2351](https://github.com/k-k1/agent-fleet/issues/2351))
- **[利用量]** リセット時刻を過ぎた枠を上限間近と表示していた ([#2184](https://github.com/k-k1/agent-fleet/issues/2184))
- **[ワークツリー]** 作業コピーの削除で、未プッシュ・未コミットの作業があると「先に実行中のセッションを止める」が出なかった ([#2201](https://github.com/k-k1/agent-fleet/issues/2201))
- **[Console]** 読み込みに失敗するとプロジェクト一覧が空になっていた。選択中のセッション行が状態チップを隠していた ([#2191](https://github.com/k-k1/agent-fleet/issues/2191), [#2192](https://github.com/k-k1/agent-fleet/issues/2192))
- **[プレビュー]** スマートフォンで WS バーのポートプレビューのボタンがポップオーバーからはみ出していた ([#2308](https://github.com/k-k1/agent-fleet/issues/2308))
- **[ネイティブ]** rootfs を使わないネイティブ環境で利用ガイドが開かなかった ([#2315](https://github.com/k-k1/agent-fleet/issues/2315))
- **[プレビュー]** プレビュー用ドメイン配下の不正なホスト名が 404 にならず Console へ届いていた ([#2240](https://github.com/k-k1/agent-fleet/issues/2240))
- **[メモリ管理]** スナップショットの履歴が「読み込み中…」のままになったり、読み込み失敗を空と表示したりしていた。今は再試行を出す ([#2344](https://github.com/k-k1/agent-fleet/issues/2344), [#2347](https://github.com/k-k1/agent-fleet/issues/2347), [#2349](https://github.com/k-k1/agent-fleet/issues/2349))
- **[設定/ツールチェーン]** `bkt` が出ていなかった ([#2179](https://github.com/k-k1/agent-fleet/issues/2179))
- **[ECS]** バックアッププランを追加しても EFS バックアップの警告が消えなかった ([#2063](https://github.com/k-k1/agent-fleet/issues/2063), [#2066](https://github.com/k-k1/agent-fleet/issues/2066))

## [0.31.0](0.31.0.ja.md) — 2026-10-14

**CLI ピン** — Claude Code 2.1.300 / Codex 0.162.1 / Copilot 1.0.97 / Antigravity 1.3.5 / Cursor 2026.10.12-d47ca18 / Kiro 2.31.0 / OpenCode 1.19.0 / Muse Code 1.4.8-R6256.1

**New / Improved**

- **[メンバー]** 受信箱：テナントのメンバー同士でメッセージと依頼を送り合う。依頼は受け手の 1 人が引き受け、そこからセッションを始められる ([#1961](https://github.com/k-k1/agent-fleet/issues/1961))
- **[メンバー]** 利用枠ボード（任意）：利用枠の状況をテナントか選んだメンバーに公開する ([#1962](https://github.com/k-k1/agent-fleet/issues/1962))
- **[オンボーディング]** 待っているもの・続き・新しく始めるものを並べたホーム。初回のチェックリストもここへ移った ([#2028](https://github.com/k-k1/agent-fleet/issues/2028), [#2027](https://github.com/k-k1/agent-fleet/issues/2027))
- **[管理 / テナント]** 「メンバーの既定」で新しいメンバーが接続するエージェントを指定する ([#2026](https://github.com/k-k1/agent-fleet/issues/2026))
- **[メモリ管理]** 設定のメモリ閲覧：すべての範囲、本文の検索、作成・編集、忘れさせる・復元、過去の版の削除 ([#1985](https://github.com/k-k1/agent-fleet/issues/1985), [#1999](https://github.com/k-k1/agent-fleet/issues/1999), [#2003](https://github.com/k-k1/agent-fleet/issues/2003), [#2007](https://github.com/k-k1/agent-fleet/issues/2007), [#1997](https://github.com/k-k1/agent-fleet/issues/1997), [#1982](https://github.com/k-k1/agent-fleet/issues/1982))
- **[メモリ管理]** muse とメモリのバンドルから取り込む。作業コピーのなくなったプロジェクトのメモリを移動・統合し、リモートで移動先を提案する ([#1991](https://github.com/k-k1/agent-fleet/issues/1991), [#2005](https://github.com/k-k1/agent-fleet/issues/2005), [#1983](https://github.com/k-k1/agent-fleet/issues/1983), [#1984](https://github.com/k-k1/agent-fleet/issues/1984), [#2110](https://github.com/k-k1/agent-fleet/issues/2110))
- **[メモリ管理]** オンにすると claude のメモリを取り込み、オフにすると書き戻す。オンの間は muse 自身のメモリもオフ ([#1972](https://github.com/k-k1/agent-fleet/issues/1972), [#1990](https://github.com/k-k1/agent-fleet/issues/1990))
- **[メモリ管理]** `memory_search` を一致の度合いで並べ、どれかの語での一致に切り替える ([#1981](https://github.com/k-k1/agent-fleet/issues/1981), [#1995](https://github.com/k-k1/agent-fleet/issues/1995))
- **[ミラー]** 変更ファイルの帯に出たメモリの書き込みを開ける ([#2148](https://github.com/k-k1/agent-fleet/issues/2148))
- **[プレビュー]** 持ち主は待ち受けているポートを登録せずにプレビュー用サブドメインで開ける ([#2138](https://github.com/k-k1/agent-fleet/issues/2138))
- **[プレビュー]** プレビューとブラウザペインがポートを開けなかった理由（待ち受けていない・HTTP でない・HTTPS）を伝える ([#2139](https://github.com/k-k1/agent-fleet/issues/2139), [#2151](https://github.com/k-k1/agent-fleet/issues/2151))
- **[Markdown]** ファイル・フォルダのリンクの右クリックメニュー ([#2059](https://github.com/k-k1/agent-fleet/issues/2059))
- **[ワークスペース]** Bitbucket の CLI `bkt` を同梱し、Bitbucket の接続でサインインする ([#2079](https://github.com/k-k1/agent-fleet/issues/2079))
- **[ECS]** home ごとの資格情報ストアの鍵（任意・`WorkspaceDekRandom`）と、KMS の鍵管理向けの `af-cp rewrap-keys` ([#1646](https://github.com/k-k1/agent-fleet/issues/1646), [#1979](https://github.com/k-k1/agent-fleet/issues/1979), [#1645](https://github.com/k-k1/agent-fleet/issues/1645), [#1956](https://github.com/k-k1/agent-fleet/issues/1956))
- **[引き継ぎ]** 受け取った引き継ぎを受信箱に表示し、メンバーをメールアドレスで示し、「push してから送る」を出す ([#2075](https://github.com/k-k1/agent-fleet/issues/2075), [#2072](https://github.com/k-k1/agent-fleet/issues/2072))
- **[共有]** セッションが多くても共有と引き継ぎのダイアログがすぐ開く ([#2074](https://github.com/k-k1/agent-fleet/issues/2074), [#2098](https://github.com/k-k1/agent-fleet/issues/2098))
- **[エージェント]** 停止した claude の会話を残し、バックアップして再開時に戻す ([#2062](https://github.com/k-k1/agent-fleet/issues/2062), [#2073](https://github.com/k-k1/agent-fleet/issues/2073))
- **[エージェント]** claude の `/model` が「Switch model?」のダイアログを飛ばす ([#1920](https://github.com/k-k1/agent-fleet/issues/1920))
- **[エージェント]** Claude のログイン切れで、断られた送信と開始ダイアログから再認証へ進める ([#2125](https://github.com/k-k1/agent-fleet/issues/2125))
- **[AWS]** ロールを引き受けるプロファイルが WS バーで元のプロファイルのログインに従う ([#1109](https://github.com/k-k1/agent-fleet/issues/1109))
- **[アイドル停止]** codex・cursor・copilot・kiro・opencode のターミナルのセッションが固まっても 1 時間でワークスペースを放す ([#1830](https://github.com/k-k1/agent-fleet/issues/1830))
- **[agy]** ターミナルのセッションが agy 自身のフックで会話と作業中・アイドルを追う ([#2156](https://github.com/k-k1/agent-fleet/issues/2156))
- **[opencode]** マネージドのセッションが再試行中のプロバイダーのエラーを表示し、直らないエラーなら失敗にする ([#2129](https://github.com/k-k1/agent-fleet/issues/2129))
- **[lcpp]** 多数の MCP ツールを検索ツール経由で使う ([#1565](https://github.com/k-k1/agent-fleet/issues/1565))
- **[ecs-ec2]** 古い起動テンプレートのスロットを次の起動で入れ替える ([#1934](https://github.com/k-k1/agent-fleet/issues/1934))
- **[ECS]** `Persistence=retain` で EFS のバックアップがないと管理者に警告する ([#2063](https://github.com/k-k1/agent-fleet/issues/2063), [#2066](https://github.com/k-k1/agent-fleet/issues/2066))

**Fixed**

- **[引き継ぎ]** 取り下げ直後の引き継ぎを受け手が始められ、終わった引き継ぎの通知を押すと開いた ([#2020](https://github.com/k-k1/agent-fleet/issues/2020), [#2040](https://github.com/k-k1/agent-fleet/issues/2040), [#2058](https://github.com/k-k1/agent-fleet/issues/2058), [#2041](https://github.com/k-k1/agent-fleet/issues/2041))
- **[引き継ぎ]** セッションがとても多いメンバーで「メンバーに引き継ぐ」がワークスペースが動いていないと表示した ([#2064](https://github.com/k-k1/agent-fleet/issues/2064))
- **[ワークツリー]** 最後の fetch の後に push されたベースで、新しいブランチのセッションが `invalid reference` で失敗した ([#2019](https://github.com/k-k1/agent-fleet/issues/2019))
- **[セッション]** 自動のタイトル生成の失敗後、数分間「AI に提案してもらう」が断られた ([#2061](https://github.com/k-k1/agent-fleet/issues/2061))
- **[opencode]** ターミナルのセッションが Agent の再起動後に会話を見失った ([#2122](https://github.com/k-k1/agent-fleet/issues/2122))
- **[Console]** 選択を背景の上で終えるとダイアログが閉じ、テキスト欄をダイアログより広げられた ([#2054](https://github.com/k-k1/agent-fleet/issues/2054), [#2056](https://github.com/k-k1/agent-fleet/issues/2056))
- **[ミラー]** 上の方を読んでいるとき、会話の上に帯が出ると表示がずれた ([#2144](https://github.com/k-k1/agent-fleet/issues/2144))
- **[管理 / ecs-ec2]** スマートフォンで EC2 プールの表がページを横にはみ出させ、スロットのタブの操作がボタンに見えなかった ([#1959](https://github.com/k-k1/agent-fleet/issues/1959), [#1935](https://github.com/k-k1/agent-fleet/issues/1935))

## [0.30.0](0.30.0.ja.md) — 2026-10-09

**CLI ピン** — Claude Code 2.1.295 / Codex 0.162.0 / Copilot 1.0.94 / Antigravity 1.3.2 / Muse Code 1.4.4-R5419.1

**New / Improved**

- **[コンポーザー]** 送信待ち：ターンの実行中に続きのプロンプトを溜め、1 件ずつ送る ([#1083](https://github.com/k-k1/agent-fleet/issues/1083))
- **[ファイル]** ファイルのツリーとギャラリーからフォルダを zip でダウンロード ([#1829](https://github.com/k-k1/agent-fleet/issues/1829))
- **[ターミナル]** Ctrl+C で選択範囲をコピーし Ctrl+V で貼り付け。設定 › 表示 でオフにできる ([#1708](https://github.com/k-k1/agent-fleet/issues/1708))
- **[AWS]** 設定のプロファイルの種類「別のプロファイルからロールを引き受ける」 ([#1109](https://github.com/k-k1/agent-fleet/issues/1109))
- **[メモリ管理]** Agent Fleet のメモリを Claude Code へ書き戻す ([#1914](https://github.com/k-k1/agent-fleet/issues/1914))
- **[メモリ管理]** メモリのピン留め。`memory_index` はほかを読まれた回数で並べる ([#1703](https://github.com/k-k1/agent-fleet/issues/1703))
- **[メモリ管理]** オンの間は Agent Fleet のメモリが claude 自身のメモリに代わる。全種類に使い方を伝え、取り込みで短くしない ([#1734](https://github.com/k-k1/agent-fleet/issues/1734), [#1733](https://github.com/k-k1/agent-fleet/issues/1733), [#1921](https://github.com/k-k1/agent-fleet/issues/1921))
- **[MCP]** `create_session` が親自身の作業コピーで子を起動できる（`allow_shared_working_copy`） ([#1826](https://github.com/k-k1/agent-fleet/issues/1826))
- **[左ペイン]** 畳んだリポジトリの行に、いちばん新しいセッションを表示 ([#1915](https://github.com/k-k1/agent-fleet/issues/1915))
- **[コマンドパレット]** 子セッションを親の下にまとめて表示 ([#1887](https://github.com/k-k1/agent-fleet/issues/1887))
- **[課題管理]** 接続先のどの Jira プロジェクトのキーもリンクになり、一覧にない Jira と Bitbucket の項目はその場で読み込み、Markdown ファイルのプレビューでも `#N` がリンクになる ([#1899](https://github.com/k-k1/agent-fleet/issues/1899), [#1661](https://github.com/k-k1/agent-fleet/issues/1661), [#1900](https://github.com/k-k1/agent-fleet/issues/1900), [#1909](https://github.com/k-k1/agent-fleet/issues/1909))
- **[Git ホスティング]** 期限のある GitHub App のユーザートークンを自動で更新 ([#1676](https://github.com/k-k1/agent-fleet/issues/1676))
- **[Google Cloud]** 設定と WS バーからログアウト。`af-gcloud-exec` は長いコマンドの間トークンを更新 ([#1850](https://github.com/k-k1/agent-fleet/issues/1850), [#1488](https://github.com/k-k1/agent-fleet/issues/1488))
- **[AWS]** メンバーのターミナルで実行した `af-aws-exec` と `af-gcloud-exec` も Console にログインを頼む ([#1512](https://github.com/k-k1/agent-fleet/issues/1512))
- **[課題管理]** GitHub の既定のクエリに種類を含める ([#1715](https://github.com/k-k1/agent-fleet/issues/1715))
- **[利用量]** Muse Code の利用量メニューから Meta の利用量のページを開ける ([#1892](https://github.com/k-k1/agent-fleet/issues/1892))
- **[i18n]** Console の残りの英語を平易にし、いくつかの説明を実際の動きに合わせた ([#1823](https://github.com/k-k1/agent-fleet/issues/1823))
- **[ガイド]** 自分用の Claude Code のフック、スキル、エージェントの置き場所 ([#1780](https://github.com/k-k1/agent-fleet/issues/1780))

**Fixed**

- **[ecs-ec2]** ecs-ec2 のワークスペースで Chromium が動かなかった。Fargate ではブラウザの機能を押せない状態にする ([#1927](https://github.com/k-k1/agent-fleet/issues/1927))
- **[エージェント]** 「リモートコントロール」をオンにしても claude のセッションがつながらなかった ([#1254](https://github.com/k-k1/agent-fleet/issues/1254))
- **[リポジトリ]** 残った git の `index.lock` で fast-forward での取り込みがずっと失敗した ([#1930](https://github.com/k-k1/agent-fleet/issues/1930))
- **[MCP]** 知らない引数を黙って無視した（`prompt` で何もしない子が起動した） ([#1905](https://github.com/k-k1/agent-fleet/issues/1905))
- **[Markdown]** 閉じていない `<a>` などの書式のタグで、後に続く段落がすべてリンクになった ([#1846](https://github.com/k-k1/agent-fleet/issues/1846), [#1853](https://github.com/k-k1/agent-fleet/issues/1853), [#1876](https://github.com/k-k1/agent-fleet/issues/1876))
- **[アイドル停止]** Antigravity がバックグラウンドで動かすコマンドがワークスペースを止めない理由にならなかった ([#1825](https://github.com/k-k1/agent-fleet/issues/1825))
- **[コマンドパレット]** 開き直すと前の選択が残り、古い「会話」のヒットが末尾へ移動した ([#1886](https://github.com/k-k1/agent-fleet/issues/1886), [#1663](https://github.com/k-k1/agent-fleet/issues/1663))
- **[メンバー]** ワークスペースが残っているのに「メンバーを完全に削除」が表示された ([#1888](https://github.com/k-k1/agent-fleet/issues/1888))
- **[クラウドのログイン]** コードを送ると、届いていてもエラーになることがあった ([#1885](https://github.com/k-k1/agent-fleet/issues/1885))
- **[WS バー]** スマートフォンで WS バーが画面より広くなった ([#1650](https://github.com/k-k1/agent-fleet/issues/1650))

## [0.29.1](0.29.1.ja.md) — 2026-10-07

**Fixed**

- **[MCP]** claude 2.1.292 で `list_repos`・`get_session_output` などの af ツールがスキーマ検証のエラーで失敗した ([#1842](https://github.com/k-k1/agent-fleet/issues/1842))
- **[セッション状態]** Stop フックが動いている間、claude のセッションが答えた後も 45〜60 秒「実行中」のままだった ([#1834](https://github.com/k-k1/agent-fleet/issues/1834), [#1836](https://github.com/k-k1/agent-fleet/issues/1836))

## [0.29.0](0.29.0.ja.md) — 2026-10-07

**CLI ピン** — Claude Code 2.1.292 / Codex 0.160.1 / OpenCode 1.18.35 / Copilot 1.0.92 / Antigravity 1.3.0 / Kiro 2.28.0 / Muse Code 1.4.3-R5018.1

**New / Improved**

- **[svn]** SVN の作業コピーで、差分付きのログとローカルの変更を表示 ([#1705](https://github.com/k-k1/agent-fleet/issues/1705))
- **[メモリ管理]** claude の自動メモリを 設定 › エージェントメモリ や `af-memory` から Agent Fleet のメモリへ取り込む ([#1569](https://github.com/k-k1/agent-fleet/issues/1569))
- **[表示]** テナントごとに外観を分け、テナントの切り替えで反映 ([#1692](https://github.com/k-k1/agent-fleet/issues/1692))
- **[アイドル停止]** 1 時間進まないターミナル（CLI）の claude と Antigravity のセッションは、ワークスペースの自動停止を妨げない。見通しに実行中の時間を表示 ([#1811](https://github.com/k-k1/agent-fleet/issues/1811), [#1818](https://github.com/k-k1/agent-fleet/issues/1818), [#1819](https://github.com/k-k1/agent-fleet/issues/1819))
- **[メモリ管理]** Agent Fleet のメモリのスイッチを 設定 › エージェントメモリ へ移動 ([#1735](https://github.com/k-k1/agent-fleet/issues/1735))
- **[メモリ管理]** `memory_index` を順位付けして上限内に収め、入りきらないものは名前を挙げる ([#1702](https://github.com/k-k1/agent-fleet/issues/1702))
- **[セッション]** 「アーカイブ済みセッション」がすぐに開き、幅も広い ([#1701](https://github.com/k-k1/agent-fleet/issues/1701))
- **[課題管理]** 一覧にない PR や Issue のリンクも、タイトル・状態・担当者を表示 ([#1697](https://github.com/k-k1/agent-fleet/issues/1697))
- **[画像生成]** Antigravity で参照画像 3 枚までの編集。画像生成のないアカウントはそう伝える ([#1718](https://github.com/k-k1/agent-fleet/issues/1718))
- **[i18n]** Console の日本語を用語集と表記の規則に統一し、英語の設定の文を平易に
- **[ガイド]** 利用ガイドを平易な英語と日本語で書き直し、古い章番号のリンクと記述の食い違いを修正 ([#1725](https://github.com/k-k1/agent-fleet/issues/1725), [#1726](https://github.com/k-k1/agent-fleet/issues/1726))

**Fixed**

- **[画像生成]** Antigravity では何も作られず、codex では ChatGPT のアカウントで失敗した ([#1716](https://github.com/k-k1/agent-fleet/issues/1716), [#1711](https://github.com/k-k1/agent-fleet/issues/1711))
- **[muse]** 質問に答えることも取り消すこともできず、質問中も実行中と表示された ([#1695](https://github.com/k-k1/agent-fleet/issues/1695))
- **[muse]** 使用量の上限で止まったセッションが表示も自動再開もされなかった ([#1766](https://github.com/k-k1/agent-fleet/issues/1766))
- **[エージェント]** RTK をオン／オフすると自分の Claude Code の Bash フックが消えた ([#1779](https://github.com/k-k1/agent-fleet/issues/1779))
- **[ワークツリー]** ワークツリーの claude のセッションがフォルダーの信頼の確認で止まった ([#1784](https://github.com/k-k1/agent-fleet/issues/1784))
- **[コンポーザー]** ターミナル（CLI）の claude で画像付きの長いプロンプトが `[Image #N]` として届いた ([#1686](https://github.com/k-k1/agent-fleet/issues/1686))
- **[テナント]** 切り替えた後も左ペインと上部バーに前のテナントのデータが残った ([#1680](https://github.com/k-k1/agent-fleet/issues/1680))
- **[テナント]** スケジュールでの起動とホームの容量変更で、テナントの既定のマシンの種類が使われなかった ([#1687](https://github.com/k-k1/agent-fleet/issues/1687))
- **[課題管理]** GitHub の更新が理由のない 422 で失敗した。理由を表示し、検索をやり直す ([#1690](https://github.com/k-k1/agent-fleet/issues/1690))
- **[AWS]** SSO のトークンが期限切れになった後、プロファイルのログアウトで AWS 側のセッションが終わらなかった ([#1689](https://github.com/k-k1/agent-fleet/issues/1689))
- **[ギャラリー]** 回転情報を持つ JPEG の写真のサムネイルが横倒しだった ([#1643](https://github.com/k-k1/agent-fleet/issues/1643))
- **[ミラー]** スキルピッカーの項目で説明の行が消えた。子セッションのバッジのツールチップに親の名前を表示 ([#1782](https://github.com/k-k1/agent-fleet/issues/1782), [#1752](https://github.com/k-k1/agent-fleet/issues/1752))

## [0.28.0](0.28.0.ja.md) — 2026-10-04

**New / Improved**

- **[セッション]** コマンドパレットの「会話」と `search_sessions` で過去の会話を検索 ([#1558](https://github.com/k-k1/agent-fleet/issues/1558))
- **[セッション]** 左ペインの絞り込みとパレットで Issue・PR・Jira のキーからセッションを探す ([#1665](https://github.com/k-k1/agent-fleet/issues/1665))
- **[ミラー]** ミラーとアシスタントのチャットのチケット番号から作業項目を開く ([#1659](https://github.com/k-k1/agent-fleet/issues/1659))
- **[使用量]** セッションごとの費用の予算。達したらターン後に停止、「予算を上げて再開」 ([#1054](https://github.com/k-k1/agent-fleet/issues/1054))
- **[メモリ管理]** 全種別で共有する Agent Fleet のメモリ。既定はオフ、変更一覧から元に戻す・消す ([#1569](https://github.com/k-k1/agent-fleet/issues/1569))
- **[git]** 組み込みの OAuth App／GitHub App で GitHub に接続。テナント自前のアプリの種類は自動で判別 ([#1667](https://github.com/k-k1/agent-fleet/issues/1667))
- **[画像生成]** インペイントのマスクを画像に重ねたキャンバスで塗る ([#956](https://github.com/k-k1/agent-fleet/issues/956))
- **[ギャラリー]** サブフォルダーを含める、画像をセッションへ送る、向きを反映した幅×高さ ([#961](https://github.com/k-k1/agent-fleet/issues/961))
- **[エンジン]** 管理 › 推論エンジン で LAN の ComfyUI の URL とキー。`comfyui-lan.sh` で固定版のイメージを LAN のホストで動かす ([#957](https://github.com/k-k1/agent-fleet/issues/957), [#958](https://github.com/k-k1/agent-fleet/issues/958))
- **[AWS]** メンバーの秘密情報を封印する KMS のキー管理（任意） ([#969](https://github.com/k-k1/agent-fleet/issues/969))
- **[通知]** 設定を 1 つの表に。種類 × 未読の印／OS の通知／読み上げ ([#1085](https://github.com/k-k1/agent-fleet/issues/1085))
- **[Console]** WS バーは折り返さず幅に合わせて畳む ([#1642](https://github.com/k-k1/agent-fleet/issues/1642))
- **[エージェント]** codex のターミナルと OpenCode でコンパクト化中を表示。OpenCode の報告費用を使用量に ([#1139](https://github.com/k-k1/agent-fleet/issues/1139), [#1082](https://github.com/k-k1/agent-fleet/issues/1082))

**Fixed**

- **[エージェント]** 使用量の上限で断られた最初の依頼を、自動再開で断っていた ([#1658](https://github.com/k-k1/agent-fleet/issues/1658))
- **[質問カード]** 単一選択で選択肢を選ぶと自由入力の文字が消えた ([#1653](https://github.com/k-k1/agent-fleet/issues/1653))
- **[セッション状態]** 自分の Stop フックが停止を止めるとターンが早く終わったと報告された ([#1600](https://github.com/k-k1/agent-fleet/issues/1600))
- **[ミラー]** `~/repos`・`~/.af-work` がシンボリックリンクだと変更ファイルの分類がずれた ([#1610](https://github.com/k-k1/agent-fleet/issues/1610))

## [0.27.0](0.27.0.ja.md) — 2026-10-03

**CLI ピン** — Claude Code 2.1.288 / Codex 0.160.0 / Copilot 1.0.91 / Antigravity 1.2.16 / Cursor 2026.10.01-e373342 / Kiro 2.27.1 / Muse Code 1.4.2-R4684.1

**New / Improved**

- **[Google Cloud]** 設定のプロファイル、Console でログインする `af-gcloud-exec`、WS バーのバッジ ([#1495](https://github.com/k-k1/agent-fleet/issues/1495), [#1496](https://github.com/k-k1/agent-fleet/issues/1496), [#1497](https://github.com/k-k1/agent-fleet/issues/1497), [#1498](https://github.com/k-k1/agent-fleet/issues/1498), [#1511](https://github.com/k-k1/agent-fleet/issues/1511), [#1517](https://github.com/k-k1/agent-fleet/issues/1517))
- **[AWS]** WS バーにプロファイルのサインイン状態、プロファイルごとのログアウト、ログインが切れる前の警告、リージョンの一覧 ([#1477](https://github.com/k-k1/agent-fleet/issues/1477), [#1502](https://github.com/k-k1/agent-fleet/issues/1502), [#1483](https://github.com/k-k1/agent-fleet/issues/1483), [#1029](https://github.com/k-k1/agent-fleet/issues/1029), [#1506](https://github.com/k-k1/agent-fleet/issues/1506))
- **[セッション]** セッションの行にブランチの PR と待ち受けポート ([#1062](https://github.com/k-k1/agent-fleet/issues/1062))
- **[スケジュール]** 届け先（アシスタント・通知・Discord・Slack）と `[SILENT]` の答えで黙る ([#1560](https://github.com/k-k1/agent-fleet/issues/1560))
- **[起動導線]** 最初のプロンプトにテンプレートと履歴、スキルピッカー、どの種類のファイルも添付。仮のブランチ名は最大 45 秒まで聞き直す ([#1469](https://github.com/k-k1/agent-fleet/issues/1469), [#1448](https://github.com/k-k1/agent-fleet/issues/1448), [#1447](https://github.com/k-k1/agent-fleet/issues/1447), [#1440](https://github.com/k-k1/agent-fleet/issues/1440))
- **[セッション]** セッションのメニューから無くなったワークツリーを作り直す・レポのメニューを開く。セッションのリンクからメニュー ([#1445](https://github.com/k-k1/agent-fleet/issues/1445), [#1557](https://github.com/k-k1/agent-fleet/issues/1557), [#1553](https://github.com/k-k1/agent-fleet/issues/1553))
- **[MCP]** `peek_session_output` でピアの最近の出力を読む ([#1061](https://github.com/k-k1/agent-fleet/issues/1061))
- **[セッション間メッセージ]** ユーザーの判断を待つセッションへのピアメッセージは回答までキューに入る ([#1031](https://github.com/k-k1/agent-fleet/issues/1031))
- **[ecs-ec2/スロットプール]** 次の起動でのスロットの置き換えを予約（設定 › 管理 › スロット） ([#1473](https://github.com/k-k1/agent-fleet/issues/1473))
- **[内部 git]** テナント管理者がメンバー 1 人の git トークンを再発行 ([#1199](https://github.com/k-k1/agent-fleet/issues/1199))
- **[ECS]** 「作り直し」「ホームを掃除」「破棄」が EFS のホームに届く。途切れたホームの操作は CP の再起動後に完了 ([#1260](https://github.com/k-k1/agent-fleet/issues/1260), [#1536](https://github.com/k-k1/agent-fleet/issues/1536), [#1537](https://github.com/k-k1/agent-fleet/issues/1537), [#1544](https://github.com/k-k1/agent-fleet/issues/1544))
- **[管理]** メンバーを外すとワークスペースを止めスケジュールを一時停止、招待し直すと再開 ([#1087](https://github.com/k-k1/agent-fleet/issues/1087))
- **[ミラー]** 変更ファイルで作業用の一時領域と他の作業コピーを分ける ([#1607](https://github.com/k-k1/agent-fleet/issues/1607))
- **[表示]** 新しいユーザーと端末の既定レイアウトはタブ付きグリッド ([#1481](https://github.com/k-k1/agent-fleet/issues/1481))
- **[モバイル]** スワイプは左レールの順、シェル／SSM は飛ばす ([#1595](https://github.com/k-k1/agent-fleet/issues/1595))
- **[設定モーダル]** 設定と管理のダイアログの見出し・節・余白をそろえた ([#1480](https://github.com/k-k1/agent-fleet/issues/1480), [#1491](https://github.com/k-k1/agent-fleet/issues/1491))
- **[ECS]** CP タスクロールをこの配備のインスタンスと Amazon 所有／公開のイメージに限定 ([#1423](https://github.com/k-k1/agent-fleet/issues/1423), [#1522](https://github.com/k-k1/agent-fleet/issues/1522), [#1576](https://github.com/k-k1/agent-fleet/issues/1576))

**Fixed**

- **[セッション]** キューのピア・オペレーター・スケジュールのメッセージが停止や Agent の再起動で消えていた。キューのピアが再開したターンに入ることがあった ([#1255](https://github.com/k-k1/agent-fleet/issues/1255), [#1257](https://github.com/k-k1/agent-fleet/issues/1257), [#1550](https://github.com/k-k1/agent-fleet/issues/1550))
- **[AWS]** SSM の強制再ログインがすべての AWS プロファイルをサインアウトしていた ([#1484](https://github.com/k-k1/agent-fleet/issues/1484))
- **[ecs-ec2]** 同じホームのマウントで解放と起動がぶつかるとスロットが隔離されることがあった ([#1592](https://github.com/k-k1/agent-fleet/issues/1592))
- **[画像生成]** 後からスイッチを入れたスタジオの試走ツールが codex の Managed に見えなかった ([#1132](https://github.com/k-k1/agent-fleet/issues/1132))
- **[codex]** 読み込み済みスレッドの遅い走査が終わらなかった ([#1147](https://github.com/k-k1/agent-fleet/issues/1147))
- **[ミラー]** キャンセルした質問がエージェントが断ったと出た、チップのメニューが閉じたタップで開き直した、開き直すと翻訳が押せない ([#1604](https://github.com/k-k1/agent-fleet/issues/1604), [#1556](https://github.com/k-k1/agent-fleet/issues/1556), [#1589](https://github.com/k-k1/agent-fleet/issues/1589))
- **[Console]** 概要のカードのメニューが Esc で閉じない、折り返したレポの見出しの下にワークツリーの見出しが隠れる、先行／遅れのチップの間隔 ([#1449](https://github.com/k-k1/agent-fleet/issues/1449), [#1584](https://github.com/k-k1/agent-fleet/issues/1584), [#1509](https://github.com/k-k1/agent-fleet/issues/1509))
- **[管理]** メンバーのキーやテナントのスラッグがデータルートの別のディレクトリを指せた ([#1455](https://github.com/k-k1/agent-fleet/issues/1455), [#1214](https://github.com/k-k1/agent-fleet/issues/1214))

## [0.26.0](0.26.0.ja.md) — 2026-10-01

**CLI ピン** — Claude Code 2.1.286 / Codex 0.159.3 / OpenCode 1.18.34 / Copilot 1.0.90 / Antigravity 1.2.14 / Kiro 2.26.1 / Muse Code 1.4.1-R4503.1

**Security**

- **[AWS]** ワークスペースやホストの AWS 認証情報をエージェントのセッションに渡さない。運用者の作業はノートに

**New / Improved**

- **[配布]** 1 バージョン 1 つの GitHub Release に rootfs も載る。arm64 の Linux 向けネイティブパッケージ ([#1345](https://github.com/k-k1/agent-fleet/issues/1345))
- **[停止]** Managed セッションの 2 段停止。1 回目はターンだけ止めてキューを残し、2 回目（か「停止してキューも捨てる」）で捨てる。戻す／入力欄へ戻す／取り除く ([#1289](https://github.com/k-k1/agent-fleet/issues/1289), [#1292](https://github.com/k-k1/agent-fleet/issues/1292), [#1293](https://github.com/k-k1/agent-fleet/issues/1293), [#1294](https://github.com/k-k1/agent-fleet/issues/1294), [#1244](https://github.com/k-k1/agent-fleet/issues/1244), [#1256](https://github.com/k-k1/agent-fleet/issues/1256))
- **[ミラー]** claude の返答を書いている途中から表示。オフ／行ごと／文字送り（既定） ([#1250](https://github.com/k-k1/agent-fleet/issues/1250), [#1274](https://github.com/k-k1/agent-fleet/issues/1274), [#1396](https://github.com/k-k1/agent-fleet/issues/1396))
- **[ブランチ名]** Console から Git Flow を初期化。ローカル追跡ブランチも作る ([#1126](https://github.com/k-k1/agent-fleet/issues/1126), [#1329](https://github.com/k-k1/agent-fleet/issues/1329))
- **[ワークスペース]** 30 分を過ぎても起動中のままなら止め、メンバーに通知し管理者に理由を示す（`AF_WORKSPACE_START_DEADLINE`） ([#1240](https://github.com/k-k1/agent-fleet/issues/1240), [#1298](https://github.com/k-k1/agent-fleet/issues/1298), [#1384](https://github.com/k-k1/agent-fleet/issues/1384))
- **[ブランチ名]** テナント設定 › ブランチ命名ルール でテナントの規則 ([#1127](https://github.com/k-k1/agent-fleet/issues/1127), [#1120](https://github.com/k-k1/agent-fleet/issues/1120))
- **[ブランチ名]** 英字以外の題名に AI 提案の英語スラッグ ([#1129](https://github.com/k-k1/agent-fleet/issues/1129))
- **[MCP]** セッション向けの `branch_name` ツール ([#1128](https://github.com/k-k1/agent-fleet/issues/1128))
- **[通知]** Claude Code のプッシュ通知が通知センターに届く ([#1069](https://github.com/k-k1/agent-fleet/issues/1069))
- **[AWS]** プロファイルと SSM ホストをその場で編集。使用中のプロファイルは削除できない ([#1409](https://github.com/k-k1/agent-fleet/issues/1409), [#1411](https://github.com/k-k1/agent-fleet/issues/1411))
- **[画像ギャラリー]** タイルの大きさ（小・中・大）、幅×高さ、新しい画像が速く開く ([#961](https://github.com/k-k1/agent-fleet/issues/961))
- **[ワークツリー]** 同期チップと親の取り込みは親ブランチの upstream と比べる ([#1415](https://github.com/k-k1/agent-fleet/issues/1415))
- **[エンジン]** テナント管理者が LLM／画像エンジンを許可したメンバーだけに絞れる ([#1215](https://github.com/k-k1/agent-fleet/issues/1215))
- **[ワークツリー]** 作り直しが squash／rebase マージされた PR の head を出す。使い回したブランチは最新のマージ ([#1043](https://github.com/k-k1/agent-fleet/issues/1043), [#1397](https://github.com/k-k1/agent-fleet/issues/1397))
- **[概要]** すべてのエージェント種別でコンテキストのゲージ・トークンの推移・モデル・最後の行 ([#1342](https://github.com/k-k1/agent-fleet/issues/1342), [#1362](https://github.com/k-k1/agent-fleet/issues/1362))
- **[スキル]** スキルピッカーが他のエージェントの個人スキルも出す ([#1351](https://github.com/k-k1/agent-fleet/issues/1351))
- **[指示]** エージェントへの指示に llama.cpp ([#1202](https://github.com/k-k1/agent-fleet/issues/1202))
- **[ECS]** `Persistence=retain` で EFS を毎日バックアップ ([#1195](https://github.com/k-k1/agent-fleet/issues/1195), [#1235](https://github.com/k-k1/agent-fleet/issues/1235))
- **[ECS]** `standup.sh`／`update.sh` の `--comfy-digest` で ComfyUI のコピーを固定 ([#966](https://github.com/k-k1/agent-fleet/issues/966), [#1319](https://github.com/k-k1/agent-fleet/issues/1319))
- **[muse]** 再開時にミラーを補う、画像のサムネイル、バックグラウンドのコマンドを実行中と示す（codex の Managed も） ([#1197](https://github.com/k-k1/agent-fleet/issues/1197), [#1350](https://github.com/k-k1/agent-fleet/issues/1350), [#1358](https://github.com/k-k1/agent-fleet/issues/1358))
- **[codex]** Managed → ターミナルの切り替えは先にセッションを止める ([#1148](https://github.com/k-k1/agent-fleet/issues/1148), [#1147](https://github.com/k-k1/agent-fleet/issues/1147))
- **[管理]** 取り消せない管理操作は実行前に監査ログへ記録し、記録できなければ断る ([#1266](https://github.com/k-k1/agent-fleet/issues/1266), [#1334](https://github.com/k-k1/agent-fleet/issues/1334))
- **[内部 git]** 名前変更と削除は作成者かテナント管理者だけ ([#1200](https://github.com/k-k1/agent-fleet/issues/1200))
- **[課題管理]** レールが畳んでも飛ばない、絞り込みを固定、折りたたみボタンのフォーカスを保つ ([#1348](https://github.com/k-k1/agent-fleet/issues/1348), [#1360](https://github.com/k-k1/agent-fleet/issues/1360))
- **[配備]** `AF_MASTER_KEY` なしでサインインさせる配備に警告とバナー ([#1080](https://github.com/k-k1/agent-fleet/issues/1080))

**Fixed**

- **[muse]** Muse Code 1.4 でモデル未指定のセッションが contributor モデルで動き、ピッカーは「既定」だけだった ([#1344](https://github.com/k-k1/agent-fleet/issues/1344))
- **[AWS]** 作り直しとホームの掃除が何も消していなかった。ecs-ec2 で動き、ecs では断る ([#1225](https://github.com/k-k1/agent-fleet/issues/1225), [#1259](https://github.com/k-k1/agent-fleet/issues/1259), [#1260](https://github.com/k-k1/agent-fleet/issues/1260))
- **[エージェント]** Codex／OpenCode／Cursor のターミナルの質問・許可・更新・ロック画面にプロンプトが打ち込まれていた ([#1227](https://github.com/k-k1/agent-fleet/issues/1227), [#1263](https://github.com/k-k1/agent-fleet/issues/1263))
- **[エージェント]** 「作業中」のまま: codex の Esc、kill 後の opencode、ランタイムを失った後の Managed のキュー ([#1264](https://github.com/k-k1/agent-fleet/issues/1264), [#1265](https://github.com/k-k1/agent-fleet/issues/1265), [#1258](https://github.com/k-k1/agent-fleet/issues/1258))
- **[agy]** ターンの途中で「入力待ち」と表示されていた ([#1424](https://github.com/k-k1/agent-fleet/issues/1424))
- **[AWS]** issuer 形式の開始 URL で Console のログインが「unexpected sign-in URL」で止まっていた ([#1408](https://github.com/k-k1/agent-fleet/issues/1408))
- **[ワークツリー]** 削除とブランチ切り替えが実行中の Managed セッションを見ていなかった ([#1169](https://github.com/k-k1/agent-fleet/issues/1169))
- **[ブラウザペイン]** 早すぎる「準備完了」、中断したナビゲーション後の「到達できない」、読み込み失敗での固まり、ループバック外の通知の重複 ([#1353](https://github.com/k-k1/agent-fleet/issues/1353), [#1377](https://github.com/k-k1/agent-fleet/issues/1377), [#1381](https://github.com/k-k1/agent-fleet/issues/1381), [#1386](https://github.com/k-k1/agent-fleet/issues/1386), [#1406](https://github.com/k-k1/agent-fleet/issues/1406))
- **[AWS]** 圧縮・計画の更新・質問・編集提案が 1 分を超えると失敗していた ([#1151](https://github.com/k-k1/agent-fleet/issues/1151))
- **[ソース管理]** 「コミット済み」の印とサブモジュールの一覧が読めていなかった ([#1183](https://github.com/k-k1/agent-fleet/issues/1183))
- **[ミラー]** ピアメッセージが自分の吹き出しにまとまる、マーカーのピルが隣のペインに塗る、スキルピッカーのタップ・閉じ方・ダークモードの見づらさ ([#1369](https://github.com/k-k1/agent-fleet/issues/1369), [#1286](https://github.com/k-k1/agent-fleet/issues/1286), [#1217](https://github.com/k-k1/agent-fleet/issues/1217), [#1220](https://github.com/k-k1/agent-fleet/issues/1220), [#1226](https://github.com/k-k1/agent-fleet/issues/1226))
- **[差分]** 最後の行の後の番号付き空行 ([#1160](https://github.com/k-k1/agent-fleet/issues/1160))
- **[ecs-ec2]** 起動した後に「起動できません」と出ていた ([#1271](https://github.com/k-k1/agent-fleet/issues/1271))
- **[画像生成]** Qwen-Image-Edit のインペイントの再利用が画像全体の編集になっていた ([#955](https://github.com/k-k1/agent-fleet/issues/955))
- **[lcpp]** サブディレクトリで開けないスキルが出ていた ([#1361](https://github.com/k-k1/agent-fleet/issues/1361))
- **[内部 git]** `PUBLIC_BASE_URL` にポートがあるとクローン失敗、LFS の GC が使用中のオブジェクトを消しうる、LFS 使用量のずれ、`PUBLIC_BASE_URL` なしでは `/git/` を断る ([#1198](https://github.com/k-k1/agent-fleet/issues/1198), [#1210](https://github.com/k-k1/agent-fleet/issues/1210), [#1211](https://github.com/k-k1/agent-fleet/issues/1211), [#1335](https://github.com/k-k1/agent-fleet/issues/1335), [#1212](https://github.com/k-k1/agent-fleet/issues/1212))
- **[配備]** `0` で 4 つの周期処理が止まらなかった。ソースからビルドした CP イメージにユーザーガイドがなかった ([#1186](https://github.com/k-k1/agent-fleet/issues/1186), [#1176](https://github.com/k-k1/agent-fleet/issues/1176))
- **[MCP]** 他メンバーのセッションを止める管理者ツールが動いていなかった。`stop_user_session` に ([#1188](https://github.com/k-k1/agent-fleet/issues/1188))
- **[ECS]** CP の SSM コマンドとタグの書き込みを自分のスロットのインスタンスに限定 ([#1182](https://github.com/k-k1/agent-fleet/issues/1182), [#1419](https://github.com/k-k1/agent-fleet/issues/1419))

## [0.25.0](0.25.0.ja.md) — 2026-09-29

**CLI ピン** — Claude Code 2.1.284 / Codex 0.158.0 / OpenCode 1.18.33 / Copilot 1.0.89 / Antigravity 1.2.12 / Cursor 2026.09.28-64d2043 / Muse Code 1.4.0-R4302.1

**New / Improved**

- **[ブランチ名]** 課題管理から始めたセッションのブランチ名と起点をリポジトリの規則（`.agent-fleet/branches`・git-flow・Bitbucket のブランチモデル）から決める。注記だけで断らない。既定は `feature/1113-<題名の英単語>`、バグは `fix/` ([#1120](https://github.com/k-k1/agent-fleet/issues/1120), [#1124](https://github.com/k-k1/agent-fleet/issues/1124), [#1125](https://github.com/k-k1/agent-fleet/issues/1125))
- **[課題管理]** 開いている PR に CI の状態とマージの衝突 ([#1113](https://github.com/k-k1/agent-fleet/issues/1113))
- **[課題管理]** 「開始済み」の一覧にセッション名。アーカイブされたセッションを戻せる ([#1108](https://github.com/k-k1/agent-fleet/issues/1108))
- **[AWS]** `af-aws-exec` が自分で定義した AssumeRole と `credential_process` のプロファイルを `--account` 付きで扱う ([#1107](https://github.com/k-k1/agent-fleet/issues/1107))
- **[AWS]** 設定 › AWS プロファイル/SSM（旧「AWS SSM」）。プロファイルの行にログインとログイン状態のバッジ
- **[エージェント]** 起動に失敗したマネージドのセッションが CLI の最後の出力を示す ([#1076](https://github.com/k-k1/agent-fleet/issues/1076))
- **[MCP]** `create_session` で子の推論の強さ（effort）を指定 ([#1068](https://github.com/k-k1/agent-fleet/issues/1068))
- **[画像生成]** スマホのスタジオ。入力中も下書きの帯が見え、入力欄は下端、トーストは入力欄を覆わない。「N 枚できました」は見るまで残る ([#1089](https://github.com/k-k1/agent-fleet/issues/1089), [#1090](https://github.com/k-k1/agent-fleet/issues/1090))
- **[課題管理]** AI 提案のタイトルが課題のキーを残す。絞り込みがほかと同じ入力欄・×・Escape
- **[質問カード]** 翻訳で抜けた欄をもう一度訳す ([#1114](https://github.com/k-k1/agent-fleet/issues/1114))
- **[エンジン]** gemma-4・LFM2.5・GPT-OSS のメモリを正しく見積もる ([#975](https://github.com/k-k1/agent-fleet/issues/975))
- **[ミラー]** 長い llama.cpp の会話が速く読める
- **[ECS]** `update.sh` が以前の既定のままの ComfyUI のタグを動かす ([#965](https://github.com/k-k1/agent-fleet/issues/965))

**Fixed**

- **[codex]** ターミナル（CLI）の codex のセッションがホームで動き再開できなかった。マネージドからの切り替えが「open in another app」で止まっていた ([#1131](https://github.com/k-k1/agent-fleet/issues/1131))
- **[ECS]** 返答に 1 分近くかかる AI の提案が AWS の配備で失敗していた

## [0.24.0](0.24.0.ja.md) — 2026-09-27

**CLI ピン** — Claude Code 2.1.283 / Codex 0.157.1 / Antigravity 1.2.11 / Cursor 2026.09.26-dd393fe / Kiro 2.24.1 / Muse Code 1.4.0-R4161.1

**New / Improved**

- **[AWS]** 設定 › AWS SSM のプロファイルを `~/.aws/config` に書き出す。`af-aws-exec` があなたとしてコマンドを実行し、ログインが切れていると Console のトーストがログインを求める ([#998](https://github.com/k-k1/agent-fleet/issues/998), [#1026](https://github.com/k-k1/agent-fleet/issues/1026), [#1036](https://github.com/k-k1/agent-fleet/issues/1036))
- **[worktree]** worktree の削除はブランチと未コミットの変更ごとごみ箱へ入り、戻すと同じパスにセッションごと戻る。以前に消したものはアーカイブから作り直せる ([#1040](https://github.com/k-k1/agent-fleet/issues/1040), [#1042](https://github.com/k-k1/agent-fleet/issues/1042))
- **[通知]** 対応が要るセッションは行が琥珀色の枠・ペインが輪、未読の行はタイトルが太字。**Alt+U** で次へ移る。通知は指す先が画面に出た時点で既読 ([#1057](https://github.com/k-k1/agent-fleet/issues/1057))
- **[モデル]** モデルの選択肢に API 定価・コンテキスト長・廃止予定（cursor・Muse Code・llama.cpp と claude の段階名には出ない） ([#1021](https://github.com/k-k1/agent-fleet/issues/1021))
- **[通知]** ターミナル（CLI）のセッションでプログラムが出すデスクトップ通知（OSC 9 / 99 / 777）が通知センターに届く ([#1058](https://github.com/k-k1/agent-fleet/issues/1058))
- **[設定/マシン]** 使われなくなったファイル。残った Chromium のプロファイル・持ち主のない `~/.af-work`・古い Node のパッチ版と Kiro を押して消せる。Agent の起動時にも消す（古い Copilot・Cursor も） ([#1038](https://github.com/k-k1/agent-fleet/issues/1038), [#981](https://github.com/k-k1/agent-fleet/issues/981))
- **[設定/エージェント]** 停止中セッションのアーカイブまでの期間を自分で選べる（1〜30 日、オフ） ([#982](https://github.com/k-k1/agent-fleet/issues/982))
- **[画像生成]** clip skip・FLUX の guidance・Anima の shift をスタジオ・カタログの行・`generate_image` から指定できる ([#1035](https://github.com/k-k1/agent-fleet/issues/1035))
- **[画像生成]** スタジオがスマホで使え、リポジトリや worktree の行から始められ、スタジオごとに結果が分かれていくつも並べられる。ペインは必ずスタジオを編集する ([#1074](https://github.com/k-k1/agent-fleet/issues/1074))
- **[課題管理]** ラベルをすべてトラッカーの色で優先度から表示。取得件数より多く一致したクエリはそう示し、GitHub は 100 件取得し、「トラッカーで探す」で残りを探せる ([#993](https://github.com/k-k1/agent-fleet/issues/993), [#994](https://github.com/k-k1/agent-fleet/issues/994), [#1095](https://github.com/k-k1/agent-fleet/issues/1095))
- **[設定モーダル]** 管理画面とテナント設定が前回閉じた場所で開く ([#1100](https://github.com/k-k1/agent-fleet/issues/1100))
- **[UI 設定同期]** 設定の同期の失敗を表示して再試行できる。同じブラウザの別アカウントの設定が混ざらない ([#1023](https://github.com/k-k1/agent-fleet/issues/1023))
- **[エージェント種別]** llama.cpp のセッションは、引数を変えて同じツールを呼び続けるモデルを 12 ターン目で警告し 20 ターン目で止める ([#953](https://github.com/k-k1/agent-fleet/issues/953))
- **[エンジン]** 時間内に上がらないエンジンは ECS が返した理由を示す ([#967](https://github.com/k-k1/agent-fleet/issues/967))
- **[設定/アシスタント]** アシスタントの設定が断られたとき、理由を利用者の言語で示す ([#971](https://github.com/k-k1/agent-fleet/issues/971))

**Fixed**

- **[削除ロック]** 同時に走ったセッションの操作で削除ロックが外れることがあった ([#950](https://github.com/k-k1/agent-fleet/issues/950))
- **[セッション]** ターミナル（CLI）のセッションの再開で、端末の中で切り替えたモデル・effort・モードが戻っていた ([#987](https://github.com/k-k1/agent-fleet/issues/987))
- **[MCP]** マネージドのセッションで、2 つのセッションが同じフォルダを使うと Agent Fleet のツールが断っていた。cursor ではすべての呼び出しが失敗していた ([#978](https://github.com/k-k1/agent-fleet/issues/978), [#951](https://github.com/k-k1/agent-fleet/issues/951), [#989](https://github.com/k-k1/agent-fleet/issues/989))
- **[アイドル停止]** 画像生成の実行中・待ち行列があってもワークスペースが止まることがあった ([#949](https://github.com/k-k1/agent-fleet/issues/949))
- **[設定/AI補助]** AI 補助で Muse Code を選んでも claude で動いていた ([#1020](https://github.com/k-k1/agent-fleet/issues/1020))
- **[SSM]** 停止中の SSM のペインの「再開」が SSO のログイン画面を飛ばし、狭いペインではサインインのリンクが切れていた ([#1025](https://github.com/k-k1/agent-fleet/issues/1025))
- **[セッション]** フォルダを消した codex・opencode のマネージドのセッションの再開が断られなかった ([#1039](https://github.com/k-k1/agent-fleet/issues/1039))
- **[エンジン]** flux1 の画像モデルをカタログから揃えられなかった ([#1053](https://github.com/k-k1/agent-fleet/issues/1053))
- **[画像生成]** スタジオ: 送ったメッセージが「送信中」のまま・タブの名前とメニュー・戻ったときのちらつき・スマホのスワイプ・終わった試し生成が溜まる・変更の枠がすべての欄に広がる ([#1089](https://github.com/k-k1/agent-fleet/issues/1089))
- **[起動導線]** 課題管理からセッションを始めると最初のプロンプトが 2 回送られることがあった
- **[コンポーザー]** `-` で始まるプロンプトが「invalid flag」で失敗していた。履歴（↑/↓、Ctrl+R）に自分が打っていない文が出ていた
- **[claude 認証]** 「Could not refresh your login because another Claude Code process is refreshing it」を再試行し続け、サインインの導線を出していなかった
- **[antigravity]** agy のセッションが作業中なのに「入力待ち」と出ていた。ミラーで agy・llama.cpp・Muse Code の返答にモデルが出ていなかった
- **[MCP]** CP の `list_models` が llama.cpp を断っていた ([#1075](https://github.com/k-k1/agent-fleet/issues/1075))

## [0.23.2](0.23.2.ja.md) — 2026-09-25

**CLI ピン** — Claude Code 2.1.282 / Antigravity 1.2.10 / Kiro 2.24.0

**New / Improved**

- **[セッション]** ターミナル（CLI）のセッションごとに作業用のフォルダ `$AF_WORK_DIR`（`~/.af-work/<セッション>/`）が付き、セッションの削除で消える（マネージドはまだ）
- **[設定/マシン]** ツールのキャッシュ。go・npm・uv・pip がホームに溜めるキャッシュを押したときだけ測り、空にできる。実行中のビルドが使っているものは空にできない
- **[掃除]** 作業コピーの削除の各行に、そこで動くセッション（種別アイコン・表示名・稼働中は状態チップ）を表示
- **[ガイド配布]** 利用ガイドのトップで、更新履歴をリファレンスの直後の独立した段落に置いた

**Fixed**

- **[通知]** 「子セッションの入力待ちを通知」をオフにしても、子の入力待ちが行・ペインのタブ・通知センターに未読で残っていた。いまは届いた時点で既読になる
- **[ファイルペイン]** ファイルペインで `~/.local/share/agent-fleet`（スクロールバック・掃除のアーカイブ・使用量の台帳）を開けていた。いまは開けない
- **[ecs-ec2]** `pause.sh` がエンジンの GPU の箱を残して課金が続いていた。いまは待つか終わらせ、CP の停止後に残りを掃除し、データベースも止める（`--keep-db` で残す）

## [0.23.1](0.23.1.ja.md) — 2026-09-24

**CLI ピン** — Claude Code 2.1.281 / Codex 0.156.1 / Antigravity 1.2.9 / Kiro 2.23.1

**New / Improved**

- **[画像生成]** 画像生成のスタジオ。「エージェントを付ける」でセッションを下書きに結び、エージェントが会話に合わせてプロンプト・negative・steps・cfg・寸法・LoRA・参照画像を書き直し、生成のボタンは人が押す。欄ごとの錠・巻き戻せる編集履歴・モデル／seed／マスクは人だけのもの・「エージェントを替える」で下書きを保ったまま結び直せる（claude・copilot・cursor・kiro はターミナル（CLI）だけ、opencode はマネージド以外、Muse Code はまだ不可）
- **[セッション]** セッションの削除はすべてごみ箱を通り元に戻せる（shell / ssm も）。セッションを消しても worktree は消えず、worktree を消すと中の停止中のセッションはアーカイブへ移る。ごみ箱のタブに「30 日より古いものを完全に削除」が付き、ひとりでに空にはならない
- **[掃除]** 掃除ダイアログで削除済みセッションのキャッシュ（貼り付けた画像・codex が読んだ画像）を、どこからも参照されなくなったものだけ片付けられる
- **[設定/マシン]** Agent Fleet が使っているディスクの内訳をフォルダのパス付きで表示。パスは左ペインのファイルで、画像のフォルダはギャラリーでも開ける
- **[質問カード]** 別の言語で届いた質問・回答済みの質問・他のセッションからのメッセージに翻訳ボタン。回答は原文と照合する
- **[ファイルビュアー]** PDF の文字を選択してコピーできる
- **[ガイド配布]** 利用ガイドに全リリースのノートとこの索引が入り、組み込みのアシスタントがそこから答える（新しい会話から）
- **[セッション]** 1 つのセッションが同時に持てる子セッションが 10 本まで（これまでは 6 本・既定の 3 本は不変）
- **[通知]** 「子セッションの入力待ちを通知」をオフにできる。子からの質問と許可の要求はオフでも通知する
- **[ミラー]** 思考ブロックは畳むと 1 行のプレビューになり、下の「閉じる」は長いときだけ出る
- **[コンポーザー]** 貼り付けた画像のチップを押すとライトボックスで開く（ミラーのコンポーザと起動ダイアログ）
- **[ファイルペイン]** 左ペインの長いファイル名は中央で省略し、拡張子と名前の末尾を残す。ツールチップにフルパス

**Fixed**

- **[オペレーター]** Antigravity のフリート・オペレーターと SRE アシスタントが、モデルがコマンドを試したり参考資料を読んだりすると「no response from agy」を返していた。いまは答えが返り、agy が失敗したときは理由が出る
- **[ギャラリー]** サムネイルのキャッシュのフォルダをギャラリーで開くと、サムネイルのサムネイルが作られ続けていた

## [0.23.0](0.23.0.ja.md) — 2026-09-23

**CLI ピン** — Claude Code 2.1.280 / Codex 0.156.0 / Copilot 1.0.88 / OpenCode 1.18.32 / Antigravity 1.2.8。Muse Code 1.3.0-R3401.1（新規・求めたときに導入）

**New / Improved**

- **[エージェント種別]** llama.cpp のセッション。配備のチャットエンジンの上でフリート自身のハーネスが動き、CLI も端末ペインも無い。ツール・MCP サーバー・承認・正確な使用量はミラーに出る。最初から有効（切るのは設定 › エージェントの「llama.cpp を使う」）で、「自分の接続先」に LAN の llama-server を入れるとそちらが優先され、到達できるかはカードとエンジンのピルに出る
- **[エージェント種別]** Muse Code のセッション。設定 › エージェントのカードから 1 回だけホームに導入し、ブラウザで Meta アカウントにサインインするか API キーを入れ、他のエージェントと同じように起動する。質問・使用量とコンテキストゲージ・スキル・MCP サーバー・フォーク・引き継ぎはミラーを通る。OS サンドボックスはワークスペースでは動かず、ツールを動かす前に尋ねない
- **[セッション]** セッション一覧の「俯瞰図」に切り替えると、セッションごとに 1 本のレーンを時間軸に描き、開始・停止・子の起動・メッセージ・報告といまの状態が見える。家系は畳め、アーカイブ済みのレーンは出し入れでき、窓は直近 24 時間から前後に動かして拡大縮小できる
- **[画像生成]** 指示による編集。Qwen-Image-Edit のファミリー（2509 / 2511）は一文と最大 3 枚の参照画像、inpaint 用のマスク画像を受け取る。絵は全体が対象で切り落とされない（スマホ写真の向きはそのまま・マスクは寸法が違っても同じ場所）。覚醒と生成は別々に計られ、再現情報にプロンプト・negative・寸法が残る。Qwen-Image 2.1 もファミリーに加わり、寸法は 2K まで
- **[セッション]** 停止セッションの保持期限が来ると、削除ではなく会話ごとアーカイブへ移る。worktree もセッションと一緒には消えなくなった（回収は掃除ダイアログ）
- **[設定／AI補助]** タイトル・ブランチ名・返信の提案、ファイル編集の提案、作業計画の更新、回答の翻訳のそれぞれにオン／オフとエージェント・モデルを持たせられる。オフにした機能はボタンごと隠れる
- **[プラン]** プランの「別セッションでレビュー」がプランを却下し、選んだエージェントでレビュー用のセッションを起こす。そちらはプランをコードと突き合わせ、決まった形式で答える
- **[エンジン]** エンジンの管理画面の役割ごとの「自動停止まで」が、固定だった GPU のアイドル時間に代わった
- **[エンジン]** Spot の提案は super admin が役割に「中断を許容する」を入れたときだけ買う。それ無しで固定された Spot の提案は飛ばされ、自動選択に戻る
- **[エンジン]** 登録済みモデルのカードの「別バージョン…」「別サイズ…」に同じ配布元の他のバージョンや量子化がサイズと収まりの判定つきで並び、取り込むと新しい行になる
- **[セッション]** リポジトリや worktree 配下のセッションを右クリックからまとめて停止できる。すぐ停止かターン終了後かを選び、止められないものには理由が並ぶ
- **[opencode]** カードが「opencode を使う」（新しいワークスペースではオフ。切ると起動メニューから消え、API からの作成も拒む）と課金の選択に分かれ、課金の選択に「使わない（自分の鍵だけ）」が増えた。この経路では opencode.ai の鍵を渡さない
- **[通知]** 未読の通知があるセッションに赤い点が出る。通知センターに「すべて既読にする」
- **[起動導線]** モデル一覧に「モデル一覧を取得しています…」が出て、空のときは理由を言う（全モデルを除外・課金の選択・ワークスペースの起動直後）
- **[使用量]** WS バーの使用量チップは直近で使った 2 つだけ残し、残りは「+N」に畳む。チップごとに常に出す／常に畳むを選べる
- **[エンジン]** エンジンのピルに載っているモデルが出て、リクエストが走っている間は「使用中」、最後に使った時刻も分かる
- **[ギャラリー]** カードの右クリックメニュー（パス／名前のコピー・名前の変更・削除・生成したセッションを開く）。ライトボックスの情報パネルがテーマに追従し、チャットに貼り付けた画像も同じライトボックスで開く
- **[セッション]** 変更ファイルの帯が llama.cpp・Kiro・Muse Code・Antigravity のセッションにも出る
- **[画像生成]** 編集の寸法警告が、入力ではなく実際に出てくる絵の寸法を名指す（全ファミリー）

**Fixed**

- **[エンジン]** 借用エンジンのモデルが読み込み中のとき、チャットが待たずに「時間内に上がらなかった」と答えていた。待ちはストリームで続き、向こうの配備の断りはそのまま中継される
- **[使用量]** フリート自身のチャットエンジン上のセッションのコンテキスト使用量が推測値だった。エンジンが実際に読み込んだ窓を読む
- **[エンジン]** チャットモデルの量子化の「収まるか」の判定が誤ることがあった。ファイル自身から読み、行の一生を通じて同じ判定を保つ
- **[エンジン]** モデルの取り込み: 誰も宣言していない `llm` のファイルに「消す」しか無かった（「登録」も出る）。計画カードで id を書き換えると「古い計画」で失敗していた。ダイアログを開くと 2 回計画してちらついていた。分割ファミリーの部品が別ファミリーのファイルに重なるのを計画の時点で検出する。置き場所を誤ったファイルの移設が必ず失敗していた（`60-engines` の更新が要る）
- **[ミラー]** claude のセッションで、端末には実況が出ているのに長いツール実行の間ミラーが無言に見えていた。実況は claude の thinking（Fable 5.1 / Opus 5.5 では要約された思考）で、ミラーがそれを捨てていた。畳める思考ブロックとして出るようになり、使用量は 1 応答 1 回で数える
- **[エンジン]** フリート自身の画像エンジンで長い生成の最中に、まだ動いているのに失敗と報告されることがあった（健康確認の一瞬の失敗が残っていた）。ジョブが待ち行列にある間は待ち続ける
- **[Console]** ポップオーバーや右クリックメニューの外側クリックが下のものまで押していた。閉じるだけになった
- **[連携／Discord]** 同じ「回答ができた」通知を 2 回送ることがあった
- **[ミラー]** 引用のコピーで段落の区切りが消えていた。スマホで幅の広い表を横にスワイプすると左ペインが開いていた

## [0.22.1](0.22.1.ja.md) — 2026-09-18

**Fixed**

- **[エンジン／ecs-ec2]** `EngineToolsImageTag` が最初から入っていた値のままの配備で、モデルの取り込みが両ロールとも失敗していた。テンプレートが要求する契約がイメージの話す契約より新しく、取得と転送が起動を拒んでいた（0.21.0 と 0.22.0 が該当・`update.sh` がこの 1 つの値を移すようになった）

## [0.22.0](0.22.0.ja.md) — 2026-09-18

**CLI ピン** — Claude Code 2.1.275 / Codex 0.155.0 / Copilot 1.0.86 / Antigravity 1.2.5 / Cursor 2026.09.15 / Kiro 2.22.0

**New / Improved**

- **[ワークスペース／データベース]** PostgreSQL と MySQL がワークスペースの中で動く。作業コピーごとに 1 つで、最初の `af-db url` で取得と起動まで済む。データは Stop → Start をまたいで残り、ポートは 5432 / 3306、エンジンを起動すると `psql` / `mysql` が `PATH` に出る
- **[ワークスペース／データベース]** ワークスペース設定の「データベース」タブ。エンジンごとの状態・版・メモリ・接続 URL、導入／開始／停止、名前を付けたデータベースの作成・削除・リセット、接続済みのシェル、そして「ワークスペース起動時に開始」（既定オフ）
- **[エンジン]** 登録済みモデルの見出しが配布元が付けた名前になり、配布元の作例画像が並ぶ。一覧はファミリーの区画に分かれチップが出る。前の版までに取り込んだモデルの名前と作例は「名前と作例をまとめて取る」の 1 押しで埋まる
- **[エンジン]** 量子化リポジトリが 1 枚のカードになり、ダウンロード前に「収まるか」を答える。文脈窓がカードの項目（既定は収まる最大）になり、ファイルごとに収まります／ぎりぎり／このクラスでは入りませんと収まるクラス名が出る。チャットのモデルはリポジトリごとにまとまり、他の量子化は 1 押しで並ぶ
- **[エンジン]** opencode のモデル一覧と画像生成ペインの選択欄が、id ではなく配布元の名前でモデルを名指す（id はリクエストが名指す鍵のまま）
- **[ミラー]** 「自動翻訳」が、そのセッションを見ている間に届いた回答について、ターン完了時に「翻訳」を自動で押す。既定オフで、開いた時点で画面にあった回答は対象外
- **[エンジン]** 登録済みモデルの一覧がカードのグリッドになり、カードはウィンドウではなく自分がもらった幅で畳む
- **[エージェント／opencode]** opencode の鍵や枠の変更が走っているターンを畳まなくなり、再起動は設定 › エージェントの opencode カードのボタンで利用者が選ぶ。モデル目録の変更は再起動なしで届く

**Fixed**

- **[エージェント／opencode]** opencode のセッションが作業の途中で黙って止まっていた。共有サーバが数分ごとに入れ替えられ、そこで死んだターンが「完了した回答」として報告されていた
- **[ワークスペース／agent]** `workspace-agent --version` が 2 本目の Agent を起動し、自分の MCP サーバ名を採番し直して claude / codex / opencode / cursor の設定を書き換えていた。知らない引数は使い方を出して止まり、`--version` / `--help` は正式対応
- **[agent／efs]** 配備の全ワークスペースが極端に遅くなることがあった。Agent の書き換わる状態が共有ファイルシステムから降り、転写の全掃引も無くなった。スループットモードは直書きの `bursting` から CloudFormation のパラメータ（`EfsThroughputMode`・既定 `elastic`）になった
- **[Markdown]** URL の直後に日本語の句読点があると次の空白までがリンクに入り、中黒で並べた 2 本の URL が 1 本に潰れていた

## [0.21.0](0.21.0.ja.md) — 2026-09-16

**CLI ピン** — Claude Code 2.1.273 / OpenCode 1.18.31 / Antigravity 1.2.3 / Cursor 2026.09.10 / Kiro 2.21.4

**New / Improved**

- **[エンジン]** モデルの取り込みが 1 押しに。計画カードが必要なファイルを費用・ライセンス・警告つきで並べ、宛先はこちらで決まり、複数ファイルに分かれたファミリーも 1 回で入り、欠けた行も同じ押下で揃う
- **[エンジン]** S3 Bucket が台帳に。カタログの 2 枚目がストレージの実体を並べ、どの行も宣言していないオブジェクトも行として登録するか消せる。置き場所が違うファイルは S3 Bucket の中で移して直る
- **[画像生成]** 画像エンジンを同時に複数持てる。絵の経路は provider の種類でなくエンジンの行になり、LAN の ComfyUI を優先して借用エンジンを後ろに置ける。設定 › エージェントの優先順位も行ベース
- **[エンジン]** 外部 ComfyUI に読み込まれている checkpoint・LoRA・VAE をそのマシンから読み、カタログの候補として出せる
- **[エンジン]** 全メンバーがトップバーの役ごとのピルでエンジンを見られる。行ごとの popover に状態・待ち・インスタンスが止まるまでの残り時間
- **[管理 / テナント]** テナント単位で `llm` / `image` を止められる（super admin のみ）。誰も何も言っていないテナントは両方とも使えるまま
- **[画像生成]** `external` / `remote` の行から任意の OpenAI 互換画像サーバに当てられる（`provider: "openai-compat"`・bearer は `AF_ENGINE_API_KEY_<KEY>`）。試験は自前の偽サーバに対してのみ
- **[画像生成]** `generate_image` が steps・CFG・sampler・scheduler を受け取る。省略した欄はモデルの公表値で走り、読まないファミリーはその旨を伝える
- **[画像生成]** LoRA のトリガー語がチャット経路に出て、選ぶ前の行にも出る
- **[エンジン]** SD 1.5・Anima・Krea 2 がファミリーの語彙に加わり、既定の寸法が常に 1024×1024 でなくファミリーごとの値になった
- **[エンジン]** Civitai のトークンを登録してログインが要る資産を取り込める。HF トークンと並んで管理モーダルの「API トークン」にあり、エンジン未登録でも開ける
- **[ギャラリー]** フォルダに表紙と枚数が出て、画像を開くと原本でなく画面の大きさの複製が届く
- **[課題管理]** プルリクエストの「始める」が head ブランチを新しい作業コピーへ checkout してレビューを頼む
- **[エンジン]** この build が serve できない provider を名乗る行が、ツール一覧から `generate_image` を黙って落とすかわりに「推論エンジン」の画面で印が付く
- **[エンジン]** 稼働中のセッションが新しく有効にしたチェックポイントを作り直さずに見られ、借用元の変更も最大 20 分でなく約 2 分で届く
- **[エンジン]** モデルカタログがスマホで使える。検索・絞り込みの帯が流れて消えず、末尾で次のページを読み、例示画像はサムネイルで届く
- **[エンジン]** 取り込みの検索をファミリーで絞れ、これまで拾えなかった ComfyUI 向けの構成のリポジトリも見つかる
- **[エンジン / ecs-ec2]** 監査ログに実際に買えたインスタンスの型と価格が残る
- **[ギャラリー]** フォルダ間の行き来が一度白くならずに描画され、サムネイルは画面の密度で頼む

**Fixed**

- **[ミラー]** 回答の翻訳: タブ切り替えで消える／長い回答の分割でサロゲートペアを壊す／ラベルが引用 1 個だけだと出ない／日本語の表示名が数語ある英語の回答で出ない／折りたたんだ作業過程の中間応答まで送っていた
- **[セッション]** managed セッションのターンが失敗したのに、応答が完了して入力待ちという報告が通ることがあった
- **[セッション]** 上限に当たったあとの再開予約が止まり、バッジが過ぎた時刻を出したまま次の試行も入らないことがあった

## [0.20.2](0.20.2.ja.md) — 2026-09-16

**Fixed**

- **[agent / efs]** 転写を探すたびに EFS 上の全プロジェクトディレクトリを ReadDir し、ワークスペース 1 つで毎秒 821 回のディレクトリ読み取りを発生させ配備全体の EFS バーストクレジットを枯渇させていた。掃引結果をメモ化して修正した

## [0.20.1](0.20.1.ja.md) — 2026-09-16

**Fixed**

- **[セッション / レール]** 5xx 応答でセッション行が全消えして自力では戻らなかった。ブラウザの再読込で即座に復元できる
- **[接続 / agent]** `claude auth status` がタイムアウト無しで同期実行されており `GET /connections` が 21〜28 秒かかってロードバランサーでタイムアウトしていた。非同期実行に変え、時間内に答えが来なければ直前の結果を返すようにした

## [0.20.0](0.20.0.ja.md) — 2026-09-13

**New / Improved**

- **[画像生成]** 画像生成のペイン。ファミリー・モデル・LoRA と起動語・プロンプトから流すところまでエージェントを介さずにでき、できた画像はセッションのフォルダに置かれ、使用量の画面に枚数とピクセル数が出る
- **[ギャラリー]** 画像ギャラリーのペイン。フォルダの画像をカードで並べ、ライトボックスで送り、フォルダを行き来できる（操作バー・レイアウト図・ファイルツリー・セッションのメニューから）
- **[セッション]** 「セッション一覧」ペイン。リポジトリの見出しに分かれ家系順に並ぶカードに、状態・最後の一言・（走っている間は）ミラーのコンテキストゲージとトークングラフが出る
- **[エンジン]** 別の Agent Fleet 配備から推論エンジンを借りられる。貸す側の super_admin がトークンを発行して「誰のための GPU か」を記録し、借りた行はそれと分かる形で出る
- **[エンジン]** LAN の ComfyUI を native / docker 配備の画像生成に使える（`AF_COMFY_URL`）。行は「外部管理」として出る
- **[エンジン / ecs-ec2]** image 役のインスタンスを提案（offer）の一覧から選び、コントロールプレーン自身が買い、インスタンスが来なければ次の提案へ落ちる。そのうち 1 つを Spot にできる。パネルに一覧・いまの提案・試した順が出る
- **[エンジン]** VAE を同梱しないチェックポイントをファイル自身のヘッダから検出し、有効化を拒み、ファミリーの VAE を `--vae` として取り込む 1 押しで直せる
- **[エンジン]** モデルの取り込みが 4 問のウィザード（何をする・どこから・どれを・確認）になり、有効化まで同じ面で終わる
- **[エンジン]** 推論エンジンの画面を「推論エンジン」（モード・状態・段・稼働実績）と「推論エンジンのモデル」（カタログ・取り込み・上流の検索）に分割。役割とモデル / LoRA のタブつき
- **[エンジン]** 検索結果に取り込む前の制限が出る（ログイン限定・商用不可・要クレジット・有料・NSFW・スキャン警告・HF の gated の種別）。LoRA を探すと LoRA だけが並ぶ
- **[エンジン]** ファミリーと作者の Steps / CFG / サンプラーが引用つきで埋まって取り込め、生成時にファミリーの既定へ欄ごとに上書きされる
- **[エンジン]** カタログの行を後から整えられる（ファイルごとの取り込み元リンク・差し替え・バケットからの行の作り直し・窓と実測 VRAM の編集・LoRA の起動語・取り込み履歴の削除・取り込み前の「このカードに載るか」）
- **[ミラー]** ターンを使わずに回答を翻訳でき、ツールを使ったターンの最終回答にも印を置ける
- **[Console]** モデルを選ぶ画面に発行元のブランドマークが出て、スマホでソフトキーボードが上がらない
- **[セッション]** 利用上限のリセット後、codex の managed セッションも自分で再開する（claude は従来どおり）
- **[画像生成]** 要求にネガティブプロンプトを書け、edit では元画像からどれだけ動かすかを指定できる
- **[ミラー]** スマホの電池の消費を大きく削減（無変化のポーリングで再描画しない・無変化が続くと間隔が広がる・ターン実行中に集計を送り直さない）
- **[ギャラリー]** サムネイルを先に用意し、カードが見えたときにだけ要求し、URL に版を付けたので、タブに戻っても取り直さない
- **[Console]** 作業コピーの削除が配下ごと片付ける画面になった。メモを行のメニューからコピーできる

**Fixed**

- **[スキル]** スキルのピッカーがセッション自身の作業ディレクトリではなく別の場所から並べていた
- **[画像生成]** `generate_image` の説明文に、その要求が通る経路とチェックポイントが出ていなかった

## [0.19.0](0.19.0.ja.md) — 2026-09-11

**CLI ピン** — Claude Code 2.1.268 / Antigravity 1.2.1

**New / Improved**

- **[エンジン]** 許可されたテナントの管理者がテナント設定からモデルを検索・取り込みできる（検索・取り込み・自分のジョブ・カタログの表示）。モード・クラス・有効化・HF トークンは super admin のまま
- **[画像生成]** 配備自身の ComfyUI で 5 ファミリーすべての編集・インペイント。要求に LoRA（重み付き 4 本まで）と seed。モデル同期中の要求は失敗せず待つ
- **[エンジン]** image 役を Spot で買える（`ImageCapacityOptionType=SPOT`・既定はオンデマンド）。llm 役にはあえて無い
- **[エンジン]** llm 役がカタログのモデルの上に LoRA の行を受け付け、固定 preset として提供
- **[エンジン]** 分割モデルを 1 行に: モデルファミリー＋役割付きの複数ファイル、既存行へのファイル追加、貼った HF / Civitai URL のフォーム展開
- **[管理 / ecs-ec2]** メンバーの home ディスクを `disk_gb` を増やしてオンラインで拡張。メンバー詳細を「サイズと上限」「操作」「取り消せない操作」に並べ直し
- **[ecs-ec2]** 隔離されたスロットを Console から終了（確認前に理由を表示・監査ログに残す）
- **[課題管理]** プルリクエストを開くとその場で取り直す: 下書き・競合・レビュー状況・CI・base ← head・差分量。主ボタンは GitHub / Bitbucket で開く
- **[設定 > 環境]** 上流の CLI リリース監視の生死。取得元の失敗か 48 時間より古い成功で警告（公開 GitHub issue を匿名で読む）
- **[エンジン]** 検索結果に HF / Civitai ページへのリンクと公開日。カタログ行にライセンスと非商用の同意者。結果を選ぶとファイル一覧へ直行。手登録にもライセンス
- **[エンジン]** llm の VRAM 判定がモデルのヘッダから読んだ KV キャッシュを数える。`vramMiB` はカードの物理量
- **[エンジン]** 稼働中に有効化したモデルが再起動なしで届く。エンジンのタブがボタン・バッジ・カードに。ComfyUI の実測 VRAM が CloudWatch へ
- **[セッション]** セッションを起こしたセッションが子の題名を付け替えられる（人が Console で付けた題名は不可）
- **[ミラー]** セッション・会話のリンクにマウスオーバーで題名
- **[Console]** 左ペインのスケジュールがアシスタントの直下に
- **[Console]** エージェント種別と接続サービスを各社のブランドマークで表示（セッション一覧・設定カード・WS バー）
- **[svn]** チェックアウト後に認証情報を入れられる（行メニュー・設定 > 接続）。セッション内の `svn` にも効く。SVN からの引き継ぎで worktree を勧めない

**Fixed**

- **[画像生成]** 配備自身の ComfyUI が Console だけの設定で最後まで通らない: SD3.5 が 1 枚も出ない・ファミリー未宣言で使えない・モード変更が稼働中セッションに届かない・インスタンス入れ替わりをまたぐ生成が再試行せず失敗。provider 未指定なら個人の Antigravity / Codex プランより先に自前エンジン
- **[画像生成]** Control Plane 入れ替え直後に、一覧にある `generate_image` が「許可されていないツール」と拒否される
- **[課題管理]** GitHub のプルリクエストが出ない（既定クエリの誤り。保存済みクエリは手で直す）
- **[エンジン]** 適用に失敗した GPU クラスをやり直せない。梯子の変更が Control Plane の再起動まで届かない
- **[エンジン]** purge が他の行のファイルまで消す。必要ファイルの足りない行が有効化できる。ログイン必須の Civitai 資産と未同意の gated HF リポジトリが一般的な失敗になる
- **[ミラー]** `<repo url>` のような山括弧の語がミラーとビュアーで消える
- **[メモ]** 展開した長いメモを畳めない。1 件だけの送信に見出しと項番が付く
- **[ecs]** CloudFormation のパラメータ説明で非 ASCII が `?` になる

## [0.18.0](0.18.0.ja.md) — 2026-09-10

**CLI ピン** — Claude Code 2.1.267 / Codex 0.154.0

**New / Improved**

- **[セッション]** セッションが自分でセッションを起こして世話できる（仕事を渡す・一覧・出力の確認・停止・再開）。指示・回答・削除はできない（既定オフ・設定 > エージェント。子の同時本数は 1〜6・既定 3）
- **[セッション]** フリート観測がどのセッションでも有効になり設定項目は廃止。メモは追加だけでなく編集もできる
- **[セッション]** 左ペインで worktree と関連セッションを系譜で入れ子にし、同じ family に同じ色の縦線。引き継ぎ提案から起動したセッションも提案元の family に入る
- **[セッション]** 起動されていない引き継ぎを抱えた行に専用のステータス（「やることが残っていないセッション」と同じ見た目をやめる）
- **[設定 > 管理]** 配備ごとの色とラベル（設定 > 管理 > 見た目）が favicon・ホーム画面のアイコン・ログイン画面・アプリ名に届く。再デプロイ不要
- **[エンジン]** 取り込み画面から Hugging Face と Civitai を検索。各行にライセンス・サイズ・コンテキスト長
- **[エンジン]** エンジンを 1 つも動かしていない配備でもモデルのカタログを閲覧できる
- **[エンジン]** Hugging Face のトークンを Console から登録。gated のリポジトリ（SD3.5・FLUX.1）に CloudFormation の実行が要らなくなった
- **[エンジン]** エンジンが買う GPU のクラスを Console から選ぶ（運用者が宣言した段の梯子から。`LlmInstanceClasses` / `ImageInstanceClasses`）
- **[エンジン]** 起動時は要求されたモデルだけを載せ残りは背後で同期。モデルの入れ替えも速くなった
- **[画像生成]** 配備自身の ComfyUI を provider に追加（SDXL・SD3.5・FLUX.1・FLUX.2 klein・Z-Image。`ImageEngine=comfy`）。要求でモデルを名指しでき、いま載っているモデルも分かる
- **[メモ]** カテゴリ見出しの ＋ からそのカテゴリへ直接追加（下書きとアップロード済み画像は持ち越す）

**Fixed**

- **[ミラー]** 後ろで何か動くと生成した画像が会話に出ない（カードが畳まれた「作業過程」に落ちていた）
- **[エージェント]** opencode の起動メニューに既定のモデルしか出ず、接続とプランのせいにされる
- **[セッション]** 「終わったら停止」が、背景で動いているコマンドを残したまま停止する
- **[メモ]** セッションに「メモに追加して」と頼むと、メモキューでなくエージェント自身の記憶に書かれることがあった

## [0.17.0](0.17.0.ja.md) — 2026-09-09

**CLI ピン** — Claude Code 2.1.266 / OpenCode 1.18.30 / Antigravity 1.1.28 / Cursor 2026.09.08 / Kiro 2.21.2

**New / Improved**

- **[エンジン]** フリート自身の推論エンジンをオンデマンドの GPU で動かす。`llm` 役は opencode の起動メニューに `llamacpp/<モデル>`、`image` 役は `generate_image` を配備自身で提供（設定 > 管理で 無効／常時稼働／オンデマンド・ECS のみ・任意）
- **[エンジン]** モデルの取り込み（Hugging Face 等）と入れ替えを Console から。CloudFormation の実行は不要
- **[エンジン]** エンジンの画面に起動時刻・自動停止時刻・直近の需要・VRAM 上のモデル・14 日の稼働実績
- **[セッション]** 「終わったら止まって」と指示できる。走っているターンをやり切ってから停止（⋯ メニュー・エージェント・オペレーター）
- **[定時実行]** 実行後にセッションを停止できる（アイドルタイムアウトまで起きっぱなしにしない）
- **[セッション]** セッションからのフリート観測（他セッションの状態・自分のコンテキスト使用量・メモの閲覧と追加）。動かす操作は増えない（既定オフ・設定 > エージェント）
- **[画像生成]** 2 本目の provider として Antigravity（別プランを消費・縦横比を守る）を追加し既定で先に試す。名指し指定と、枠切れ時の次への送りも
- **[ミラー/スキル]** claude 同梱スキルをスキルピッカーへ（利用者定義の下に畳んで表示）
- **[費用]** 共有費のカードで推論エンジンと音声エンジンを EC2／ECS から分けて表示
- **[セッション]** 別経路（掃除画面・別端末・オペレーター・エージェント）でアーカイブされたセッションのタブが自分で閉じる
- **[認証]** 再認証すると表示が変わり、セッションが自動で再開する
- **[リポジトリ]** 大きな submodule を持つ repo の worktree を、手元のクローンから複製（再ダウンロードしない）
- **[エージェント]** カーネルが RDRAND を取り下げたホストでも Antigravity を使える
- **[セッション]** Agent Fleet 自身のツール説明文が消費する文脈が減った

**Fixed**

- **[ミラー]** 長い会話で作業過程が勝手に開き位置が飛ぶ（スクロール中・以前の会話の読み込み時）
- **[質問カード]** 自由入力の書きかけが、停止・再開でカードが入れ替わると消えていた
- **[ビュアー]** フォントサイズ設定が Markdown に効かない／ミニマップのドラッグで本文が選択される
- **[ミラー]** パスがコミットのリンクに食われて開けない（特に生成画像のパス）
- **[通知]** 開く先を持たない通知が「該当セッションがありません」と言う
- **[ecs-ec2]** スロット種別を変えた起動が「このまま待っても進みません」と出す（30 秒後に起動する）
- **[使用量]** Codex の使用量チップに画像生成の消費が出ない
- **[エージェント]** opencode の起動メニューに使えない `amazon-bedrock/*` が並ぶ

## [0.16.0](0.16.0.ja.md) — 2026-09-07

**CLI ピン** — Claude Code 2.1.263

**New / Improved**

- **[画像生成]** 画像生成を持たないエージェント（claude/opencode 等）に `generate_image` を提供（既定 OFF・メンバーごと）
- **[画像生成/ミラー]** 生成した画像が会話にサムネイル付きカードで出る（claude / opencode / copilot）
- **[読み上げ]** ずんだもんの声をオンデマンド起動（無効／常時／オンデマンド・起動までは Polly が代読）
- **[設定/マシン]** 「マシン」タブ追加（実測値＋宣言値の 2 段・1 時間のリソース推移）
- **[コンポーザー]** `Ctrl`+`R` で過去に送った文を検索
- **[設定/ツールチェーン]** Node 26 を導入できる
- **[共有ファイル]** 共有画像はライトボックスで原寸表示（ズーム・パン）
- **[ミラー性能]** 長い会話ほど開くのが遅い、を解消（差分読み込み化）／共有画像パネルはサムネイル取得
- **[設定/ツールチェーン]** Node 18 を一覧から除外（EOL）

**Fixed**

- **[モバイル]** ワークスペースバーが画面幅を超え、横スワイプが一切効かなくなっていた
- **[質問カード]** 選びかけがタブ切替で消えていた
- **[モバイル/選択]** 選択の色チップがブラウザ純正メニューに隠れていた
- **[セッション状態]** 終了済みのエージェントプロセスが「稼働中」と報告されることがあった

## [0.15.1](0.15.1.ja.md) — 2026-09-05

**New / Improved**

- **[配布/ecs-ec2]** workspace イメージが arm64 対応（Graviton スロットを公式イメージのまま運用可・コードは 0.15.0 と同一）

**Fixed** — なし

## [0.15.0](0.15.0.ja.md) — 2026-09-05

**CLI ピン** — Claude Code 2.1.261 / Codex 0.153.4 / OpenCode 1.18.29 / Copilot 1.0.83 / Antigravity 1.1.26 / Cursor 2026.09.02 / Kiro 2.21.1 / rtk 0.48.0

**New / Improved**

- **[左ペイン/FILES]** ファイル一覧が自動更新され、増えた行に目印が付く
- **[コマンドパレット]** 先頭がセッション一覧になった（`Ctrl`/`⌘`+`P`）
- **[設定/AI補助]** AI 補助（タイトル・返信サジェスト・ブランチ名・ファイル編集提案）が独立タブに・個別 OFF 可
- **[設定/ツールチェーン]** node を導入できる
- **[Workspace イメージ]** Debian 13 (trixie) 化（chromium 更新・git-delta 追加）
- **[Workspace/アーキ変更]** `pip --user`・`uv`・グローバル npm を起動時に入れ直し、直せない物は通知センターに名指しで出る
- **[managed 実行基盤]** Codex / OpenCode の常駐サーバーは未ログインなら起動せず、無使用なら畳む
- **[起動導線]** 「作業を始める」の最初のプロンプトが閉じても残る
- **[i18n]** エージェントのサインインエラーが Console の言語に従う
- **[左ペイン/worktree]** ツールチップにディレクトリ名／右クリックの重複項目を削除

**Fixed**

- **[セッション間メッセージ]** 有効時に Claude がターンを開始できないことがあった（ツールのスキーマ不備）
- **[コンポーザー/添付]** 貼り付け・ドロップした画像が消えていた
- **[ファイルビュアー]** 読み位置を保つように／タブ切替時に生の端末が一瞬映るのを解消
- **[質問カード]** キャンセルするとコンポーザーから送信できなくなることがあった
- **[モバイル]** 画像をピンチズームして動かすと別セッションに切り替わっていた
- **[ECS 配備]** `30-ingress.yaml` が CFN の 51,200 バイト上限を超え、全配備経路が止まっていた
- **[管理メニュー]** バックエンド障害中に管理系項目が消え、リロードまで戻らなかった
- **[起動導線]** 未ログインで起動できなかった managed セッションが理由を言うようになった
- **[転写/マーカー]** 改行を跨ぐ選択でマーカーのピッカーが出なかった
- **[通知]** 会話が消えている通知が行き止まりだった
- **[メモリ管理]** 秘密スキャンの失敗が「秘密なし」と同じ画面になっていた
- **[codex/共有ファイル]** 生成画像を共有ファイルのプレビューから開ける
- **[ECS 運用スクリプト]** 撤収の失敗理由・stand-up の preflight が控えを現テンプレートと突き合わせ・Output にしかない値も保存

## [0.14.2](0.14.2.ja.md) — 2026-09-01

**CLI ピン** — Claude Code 2.1.252 / Codex 0.152.0 / Antigravity 1.1.23 / Cursor 2026.08.31 / Kiro 2.20.2

**New / Improved**

- **[使用量/稼働時間]** 24 時間 × 日付のヒートマップ（金額ではなく占有・記録はこの版から）
- **[設定/プレビュー]** プレビュー用サブドメインの設定が独立画面に

**Fixed**

- **[CP/データベース]** 自動パスワード更新の配備で、1 週間後に全リクエストが 500 になっていた（`/readyz` 新設・メール警報）
- **[セッション状態]** サブエージェント実行中が「入力待ち」に見えていた
- **[引き継ぎ/通知]** 通知から開いた先で受領した引き継ぎを開始できなかった
- **[課題管理]** チケット由来のブランチ名が課題キーの大文字を保つように

## [0.14.1](0.14.1.ja.md) — 2026-09-01

**New / Improved**

- **[プレビュー/ECS]** `PreviewHostedZoneId` でプレビューの証明書と DNS を別ゾーンへ置ける

**Fixed**

- **[設定保存/Postgres]** ワークスペース設定の保存が必ず失敗していた（読み出しは既定値を返すので画面は正常に見えた）
- **[ガイド配布]** ワークスペースの中から利用ガイドが開かなかった
- **[プレビュー]** 設定に「いまの URL」が出る／再発行が何をしたか必ず言う
- **[設定/ツール版一覧]** OpenCode と Copilot が「(timeout)」になることがあった

## [0.14.0](0.14.0.ja.md) — 2026-08-31

**CLI ピン** — Claude Code 2.1.251 / Codex 0.151.0 / Copilot 1.0.82

**New / Improved**

- **[プレビュー]** 起動ごとに専用 URL を発行（`https://{slug}-{port}.{domain}/` のルート直下・React / Next.js や Spring Boot が要求する形）
- **[ファイルペイン]** PDF を閲覧できる（連続スクロール・ズーム・ページ番号・日本語も文字化けなし）
- **[ファイルペイン]** Word / Excel / PowerPoint / OpenDocument / EPUB の簡易プレビュー
- **[リポジトリ取り込み]** 新しいフォルダが git 初期化され、そのまま「作業を始める」へ続く
- **[使用量]** セッションのトークンを API 換算した推定額を表示（タブ名は「エージェント使用量」）
- **[端末]** ヘッダにワークスペースまでの往復時間を表示
- **[端末]** 反応が速くなった（Esc の 0.5 秒遅延・DB 書き込み待ちを解消）
- **[ドキュメント]** 読者で分離（英語ガイド／日本語ガイド／README／開発者資料）
- **[タブ]** 右クリックで左ペインのセッション行と同じメニュー
- **[ミラー]** 長い作業過程・思考を本文の末尾からも閉じられる

**Fixed**

- **[質問カード]** キャンセルした質問が、何も効かないカードとして出直していた
- **[プラン]** 承認したプランに「却下」バッジが付くことがあった
- **[共有]** 共有先では質問が出ている間なにも見えなかった
- **[セッション間メッセージ]** claude 自身の経路で届いたものが CLI には来ていても画面に出なかった
- **[worktree/起動導線]** 新しい作業コピーのセッションが何週間も前の状態から始まることがあった
- **[CP/SQLite]** 新規構築の DB で後から足した列が失われていた
- **[コンポーザー]** 打鍵のたびに転写が最新メッセージから浮いていた
- **[opencode]** モデル一覧の並びがピッカーを開くたびに変わっていた
- **[スケジュール/ecs-ec2]** 定時実行が黙って不発（停止中を起こす待ちが 90 秒しかなかった）
- **[ecs-ec2/golden]** 焼き直しで ECS サービスと 50 GiB のディスクが残ることがあった
- **[表示]** アシスタントチャットのタブ名／課題管理の行の文字サイズ

## [0.13.1](0.13.1.ja.md) — 2026-08-28

**CLI ピン** — Claude Code 2.1.250 / OpenCode 1.18.25

**New / Improved**

- **[課題管理]** Bitbucket のクエリを選んで組み立てられる（重複チケットは 1 行に）
- **[命名]** レールと設定で「課題管理」に統一

**Fixed**

- **[claude 状態検出]** 回答を書いている最中に「入力待ち」と表示されていた
- **[引き継ぎ/起動導線]** 引き継ぎカードからの起動が「title is too long」で失敗することがあった
- **[課題管理]** 同じチケットが保存クエリの本数だけ並んでいた
- **[ブラウザペイン]** 真っ黒のまま描かれないことがあった
- **[表示]** ミラーの切替が TOP バーの色に追従／クエリ入力の取得元が暗色で読めない

## [0.13.0](0.13.0.ja.md) — 2026-08-28

**CLI ピン** — Claude Code 2.1.247 / Codex 0.150.1 / Copilot 1.0.81 / Antigravity 1.1.22 / Cursor 2026.08.25 / Kiro 2.20.1 / rtk 0.46.0

**New / Improved**

- **[課題管理]** 作業項目（GitHub Issue/PR・Jira 課題・Bitbucket PR）が左ペインに並び、1 件から作業を始められる
- **[課題管理/接続]** テナントごとに GitHub / Jira / Bitbucket を接続（設定に「課題管理」タブ）
- **[課題管理]** 作業の報告をチケットへ書き戻せる（事実は下書き、文章は利用者が書いて投稿）
- **[ecs-ec2]** ワークスペースにメモリ上限（1 つがインスタンスごと巻き添えにしない）

**Fixed**

- **[ecs-ec2]** Workspace が二度と起動できず毎回 504 になることがあった（外から健康に見えて中の OS が死んだインスタンス）
- **[モバイル/セッション状態]** 狭い画面で実行中のターンが「入力待ち」と表示されていた
- **[セッション間メッセージ]** 届いたメッセージが自分の発言のように見えていた
- **[起動導線/モデル]** 退役モデルでの起動失敗の理由が利用可能なモデル一覧に埋もれていた
- **[cursor]** 環境変数に `CI` を足すとバナーだけの死んだ画面になっていた

## [0.12.4](0.12.4.ja.md) — 2026-08-26

**Fixed**

- **[ecs-ec2]** 0.12.3 に上げると既存の Workspace が全部起動できなくなっていた（0.12.3 で入れた「同時 1 タスク」固定が AZ リバランシングと衝突）

## [0.12.3](0.12.3.ja.md) — 2026-08-26

**CLI ピン** — Claude Code 2.1.246 / OpenCode 1.18.23 / Antigravity 1.1.21 / Kiro 2.19.2

**New / Improved**

- **[リポジトリ取り込み]** 経過を見られるジョブに（「フォルダができていれば成功」をやめた）
- **[設定]** 書き出し／取り込みを 1 ファイルで（トークン・API キーは常に除外）
- **[ecs-ec2/ネットワーク]** 配備が外向き IP（NAT gateway の Elastic IP）を保つ
- **[ecs-ec2/スロットプール]** 停止したままのスロットを終了し root ボリュームを返す
- **[テナント上限]** 合計がプール容量を超えると知らせる・負の上限を弾く
- **[ecs-ec2]** Workspace の起動が速くなった（タスク定義の再利用）

**Fixed**

- **[ecs-ec2/スロットプール]** 埋まると Workspace が二度と起動できなくなることがあった
- **[使用量チップ]** 上限に近いアカウントでも 0% と表示することがあった
- **[費用按分]** AWS Organizations で「費用が誰にも割り当てられていません」が出続けていた
- **[表示/CJK]** 丸数字などが日本語の隣で細く小さく描かれていた
- **[タブ]** 溢れてスクロールバーが出ると中クリックで閉じられなかった

## [0.12.2](0.12.2.ja.md) — 2026-08-25

**New / Improved**

- **[メモリ管理]** 取り込みに「移設」を追加（相手の履歴ごと引き継ぎ、履歴一覧・差分・巻き戻しがそのまま効く）
- **[リソース表示]** メモリ・CPU・ディスクが ECS 構成でも出る

**Fixed**

- **[管理画面/通信・Postgres]** 「通信」が開けず、MCP 経由の通信統計も同じく失敗していた

## [0.12.1](0.12.1.ja.md) — 2026-08-25

**Fixed**

- **[ecs-ec2/standup]** `--cp-arch arm64` がイメージ検査には届くがスタックに渡らず、CP は x86_64 で動いていた
- **[費用按分]** AWS Organizations のメンバーアカウントではタグを読めず、メンバー別費用が「利用できません」になっていた
- **[メモリ管理]** 作ったばかりのワークスペースへの取り込みが最後の段で失敗していた

## [0.12.0](0.12.0.ja.md) — 2026-08-25

**CLI ピン** — Claude Code 2.1.243 / Codex 0.149.1 / OpenCode 1.18.22

**New / Improved**

- **[アイドル停止]** 質問で止まっているセッションが Workspace を起こし続けなくなった（専用タイムアウト）
- **[保留対話の持ち越し]** 畳んだ時点の質問・計画・許可要求を持ち越し、セッション一覧から答えられる
- **[ツール承認]** 「毎回たずねる」を種別ごと／セッション単位で選べる（既定は据え置き）
- **[メンバー引き継ぎ]** セッションを同じテナントの別メンバーへ差し出せる
- **[アイドル停止]** 「自動停止しない」ピンでセッションと Workspace を 4 時間守る
- **[管理画面/名簿]** 「いつ止まるか」「なぜ止まらないか」を表示
- **[在席判定]** 接続の有無ではなく直近の打鍵で見る／背景作業中のセッションは畳まない
- **[引き継ぎ]** 引き継ぎ先を新しい worktree で始められる
- **[モデル]** 新規アカウントの初期設定で Claude Fable を非表示

**Fixed**

- **[UI 設定同期]** 作業グループなどの累積した設定が別のアカウントへ漏れることがあった
- **[Workspace 起動]** 起動のたびに赤い「agent が応答しません」を踏む利用者がいた
- **[質問カード/背景作業]** サブエージェントや Workflow が走っている最中の質問に答えられなかった
- **[Markdown/CJK]** 日本語の文中でボールドと打ち消し線が効かなかった

## [0.11.0](0.11.0.ja.md) — 2026-08-23

**CLI ピン** — Claude Code 2.1.241 / OpenCode 1.18.21 / Antigravity 1.1.19

**New / Improved**

- **[git 接続]** OAuth アプリをテナント管理者が登録する（環境変数はもう読まない）
- **[配布/CP]** Control Plane イメージを x86_64 / arm64 の両方で公開（`CpArch` で選択）
- **[キーボード]** 毎日使う操作に Alt の直キー（タブ／ペイン・メモ・作業グループ・文字サイズ 等）
- **[ecs-ec2/golden]** 焼成中の様子が管理画面のプール画面に出る（焼いていない理由も述べる）
- **[返信サジェスト]** 「1 回だけの候補」を一括削除
- **[ecs-ec2 運用]** 立ち上げ・眠らせる・畳むをスクリプト化

**Fixed**

- **[antigravity]** 選んだのと別のモデルで動き、そのまま課金されることがあった
- **[ecs-ec2/スロットプール]** 空きスロットが眠らず、使用中と同じ料金で起動し続けていた
- **[マシン種別]** 変更するとその人の Workspace が二度と起動しなくなることがあった
- **[Workspace 電源]** 「起動中」から進まない Workspace を Console から停止できず、理由も分からなかった
- **[CP 再起動]** Bitbucket OAuth の保存・`af_*` ツール全部・通知の 3 つが壊れていた
- **[ecs-ec2 配備]** 0.10.0 の新規配備でスロットプールのスタックが必ず最後の段でロールバックしていた
- **[ミラー]** 他セッションの ToDo 帯が固着し、1 枚ずつ積み上がっていた
- **[モバイル/ミラー]** ピンチズームでコンポーザーが画面の中ほどに貼り付いていた
- **[ecs-ec2/golden]** 別アーキの候補から焼かれる／管理画面が起動中を「アイドル」と表示

## [0.10.0](0.10.0.ja.md) — 2026-08-22

**New / Improved**

- **[ecs-ec2/マシン種別]** Workspace が動くマシン種別をテナント・メンバーごとに選べる（Graviton クラスも宣言可）
- **[drawio]** ベンダーアイコン（AWS/Azure/GCP/K8s/BPMN/ラック）が描画される
- **[管理画面/掃除]** 空のテナントと除名済みメンバーの行を削除できる
- **[アカウントメニュー]** 稼働中の版とイメージタグを表示（ECS）
- **[管理画面]** 予約テナント `af-golden` を隠した

**Fixed**

- **[停止中セッション/端末]** デプロイ再起動後、停止中セッションが全部「切断されました」の壊れた端末に見えていた
- **[claude 状態検出]** claude が自己再起動で会話 id を落とし、ミラーで無言になっていた
- **[copilot / cursor]** 同じ形で無言になっていた
- **[ミラー]** 作業過程が勝手に開閉し、読んでいる位置が数千 px ずれていた
- **[メモ/Postgres]** カテゴリが壊れていた（テーブル未移送・エラーが空リストに畳まれていた）

## [0.9.3](0.9.3.ja.md) — 2026-08-21

**Fixed**

- **[管理画面/名簿]** 複数のテナントに所属していても自分のメンバーシップをどこからも外せなかった（拒否は「最後の 1 つ」だけに）

## [0.9.2](0.9.2.ja.md) — 2026-08-21

**New / Improved**

- **[ecs-ec2/golden]** Workspace イメージが変わったら Control Plane が golden を焼き直す

**Fixed**

- **[ecs-ec2/golden]** golden から作った home がまったく起動せず、タスクが永久に再起動していた
- **[ecs-ec2]** home ボリュームができる前に Start が失敗した Workspace が毎分・永久に再試行されていた
- **[ecs-ec2/手順]** golden の手焼きが、手順どおりには完了できなかった

## [0.9.1](0.9.1.ja.md) — 2026-08-21

**New / Improved**

- **[ECS/git 接続]** ECS で Bitbucket を接続できる（`BitbucketOauthKey`）
- **[読み上げ]** VOICEVOX エンジンの無い配備では関連設定を隠す

**Fixed**

- **[ECS/Workspace 到達]** CP 起動後に作られた Workspace へ到達できず、それを読む画面がすべて 502 だった
- **[読み上げ/ECS]** 常に失敗していた（CP のタスクロールに `polly:SynthesizeSpeech` が無かった）
- **[読み上げ]** 再生中に表示されるボイスが実際に話していないキャラを指すことがあった
- **[Workspace 電源]** 起動できない Workspace が何も言わなかった
- **[オンボーディング]** 新規ユーザーに初回ガイドが出なかった

## [0.9.0](0.9.0.ja.md) — 2026-08-21

**CLI ピン** — Claude Code 2.1.238 / Codex 0.149.0 / OpenCode 1.18.19 / Copilot 1.0.80 / Antigravity 1.1.17 / Kiro 2.19.0

**New / Improved**

- **[サインイン]** 任意の OpenID Connect プロバイダ、または GitHub でサインイン
- **[アカウント同一性]** メール変更・別プロバイダ・自分で足したサインイン方法でも Workspace は 1 つ（設定に「アカウント」タブ）
- **[テナント]** 1 つのデプロイを、独自のログイン URL・名簿・サインイン方法を持つ部署に分けられる
- **[テナント/接続元制限]** テナント管理者がメンバーの接続元ネットワークを制限できる
- **[ecs-ec2]** 停止しても消えないディスクに home を置く新しい AWS ランタイム
- **[Workspace サイズ]** メモリ・CPU・ディスクを人ごと・テナントごとに選べる
- **[費用]** クラウドの実際の請求額をメンバーごとに表示（Cost Explorer）
- **[drawio]** `.drawio` が図として開く（ズーム・パン・テーマ追従・同梱ビューア）
- **[変更ファイル一覧]** 「このセッション」が触ったファイルが並ぶ（ミラーの帯＋コマンドパレット）
- **[転写マーカー]** 会話に引いたマーカーが共有相手にも届く（4 色）
- **[共有]** 共有された会話が引き継ぎ提案・読み位置・セッション名とアイコン付きタブも運ぶ
- **[モバイル]** 実行中セッションを横スワイプで切替／「返信の先頭へ」
- **[ミラー]** 返信の中のファイルパスがリンクになる
- **[claude 認証]** ログイン切れを期限日付きで知らせ、送信を理由付きで拒否する
- **[利用上限]** 上限で止まったセッションがそう表示し、いつ戻るかも示す
- **[セッション間メッセージ]** 種別（request / question / answer / notice）が必須に
- **[オンボーディング]** 新規インストールは招待制から始まる
- **[ECS/ingress]** WAF を有効化できる（レート制限と IP レピュテーションのみ・既定 off）
- **[端末]** Chrome での描画が大幅に軽くなった
- **[アイドル停止]** アイドルのセッションと Workspace が自分で停止する（既定 1 時間 / 2 時間）
- **[ECS]** Docker と同じ更新バッジ／**[opencode・codex]** 一時的なプロバイダ障害を中断として managed の再開経路へ

**Fixed**

- **[端末/Chrome]** Console が数秒間固まっていた（GPU コンテキストの追い出しと、文字ごとの幅測定）
- **[UI 設定同期]** 学習チップ・ピン・SSM 履歴・キー割り当てが全端末で同時に初期化されることがあった
- **[質問カード/claude]** 選択肢がプレビューを持つとき、打ち込んだ自由入力が捨てられていた
- **[質問カード]** 承認待ちの質問やプランが二重に表示されていた
- **[使用量]** グラフが 1 ターン遅れたままだった
- **[Markdown/CJK]** `[保留]: …` のような行がミラーから消えていた（リンク参照定義と解釈）
- **[起動導線]** 起動時の最初の指示が届かない／二重に出ることがあった
- **[停止中セッション/端末]** エージェントは答えているのに「Workspace Agent に到達できません」と出ていた
- **[スケジュール]** 完了報告を off にした定時実行がミラーでバッジを持たなかった
- **[モバイル]** 特定のセッションだけ横スワイプが完全に効かなかった（折り返せない長い文字列 1 つが原因）
- **[opencode/プラン]** 選んでいないプランで動き出していた
- **[ECS/ガイド]** メンバーガイドが開けなかった／**[設定/ツールチェーン]** JDK をボタン 1 つで導入できるようにした
- **[ECS]** 起こした直後の OAuth 失敗・初回起動のゲートウェイタイムアウト・何も変わっていないのに点く「要再起動」

## [0.8.0](0.8.0.ja.md) — 2026-08-13

**CLI ピン** — Claude Code 2.1.231 / OpenCode 1.18.18 / Copilot 1.0.79 / Antigravity 1.1.12 / Cursor 2026.08.11 / Kiro 2.18.0 / rtk 0.45.0

**New / Improved**

- **[共有]** 会話を同じテナントの他メンバーに共有（閲覧のみ／提案可）
- **[セッション間メッセージ]** 同じ Workspace の別セッションへ短いメッセージを 1 通（既定 off）
- **[分岐]** 過去の自分の発言から会話ごと分岐（claude / codex / opencode / Copilot）
- **[レイアウト]** メイン領域を分割ではなくタブのグリッドにできる
- **[エージェント指示]** 全エージェントへの自分の常設指示
- **[MCP/プロジェクト]** リポジトリがコミットしている MCP サーバーを確認・複写・Git の無視リストへ
- **[ブラウザ受け渡し]** タッチ対応／渡されたページ内でタブ切替（Retarget）と操作結果のセッションへの反映
- **[codex]** スクリーンショットがミラーに表示される
- **[opencode]** Sakana AI をプロバイダプリセットとして追加
- **[掃除]** リポジトリの停止中セッションを一括アーカイブ
- **[Markdown]** コードブロックが既定で折り返す
- **[共有性能]** 共有会話の表示が大幅に高速化／**[アシスタント]** 完全に off にできる
- **[Control Plane]** 複数レプリカでも競合に耐える／**[MCP]** 内蔵サーバーが起動ごとに新しい名前を取る

**Fixed**

- **[ブラウザ受け渡し]** 渡されたページでのクリック・キー・スクロールがすべて捨てられていた（接続は閲覧のみで始まる）
- **[端末/タブ]** タブを切り替えても前のタブの端末が映り続けていた
- **[codex/質問カード]** 複数質問のプロンプトで違う質問に答えていた
- **[コンポーザー]** 送信を素早く 2 回押すと入力欄が固まった
- **[セッション状態]** スラッシュコマンド実行中のセッションが idle と判定されていた
- **[引き継ぎ]** 提案が複数出ると最後の 1 つしか残らなかった
- **[共有]** 共有一覧に古いアーカイブしか出なかった
- **[アシスタント/opencode]** 何も接続していないのに無料枠へ落ちていた
- **[プラン/質問カード]** 状態バッジが「許可待ち」になっていた／配送されなかったプランへのコメントが送信済みと表示
- **[軽量プレビュー]** 下位リクエストでテナントを解決できず、何かを取得するページが壊れて表示されていた
- **[表示]** 暗色の引用が暗すぎる・ペインのボタンがタブ列に出る・色見本が 2 行に折り返す
- **[ペイン切り離し]** WebGL コンテキストの漏れ／**[codex]** thread 設定がマージされる 他

## [0.7.0](0.7.0.ja.md) — 2026-08-07

**CLI ピン** — Claude Code 2.1.224 / Codex 0.147.0 / OpenCode 1.18.15 / Copilot 1.0.78 / Antigravity 1.1.11 / Cursor 2026.08.04 / Kiro 2.16.2

**New / Improved**

- **[opencode 認証]** Console からサインイン（デバイスフロー・動作中の daemon が再起動なしで拾う）
- **[opencode プラン]** Workspace が使うプランを選べる（無料枠・Go・Zen／無料枠にはキーを注入しない）
- **[MCP]** AWS の Agent Toolkit を内蔵連携に追加（既定は読み取り専用）
- **[中断ターン再開]** claude のターンが自分で再開する（最大 2 回・既定 on）
- **[引き継ぎ提案]** エージェントが次のセッションを提案できる（最初のプロンプトと名前つき）
- **[起動導線]** 作業コピー配下のフォルダでセッションを開始できる
- **[worktree]** 親リポジトリのコミットを fast-forward で取り込める（分岐した履歴は拒否）
- **[claude モデル]** モデル一覧を自分で持てる
- **[返信サジェスト]** `Tab` で候補を巡回できる
- **[外観/Markdown]** 色 5 種追加・引用ブロックのコピー・コードブロックの折り返し切替
- **[claude 認証]** ログイン切れが赤いエラーとして見え、再認証を案内する
- **[利用上限]** 止められた場所で見える（managed の codex・モデル固有の claude 上限も）
- **[質問カード]** 選択式の回答が「選ぶ→確定」の 2 段階に

**Fixed**

- **[転写]** ターンがミラーから永久に消えることがあった（書きかけの行で読み取りカーソルが飛ぶ）
- **[スケジュール]** 誰にも見えない場所で永久に発火し続けることがあった
- **[worktree/submodule]** 取得できていない worktree が固まっていた（自分で修復するように）
- **[Markdown/CJK]** 全角の `｜` で書かれた表が表として描画されなかった
- **[返信サジェスト]** 実際の回答ではなく進捗の断片から作られていた
- **[opencode]** モデル一覧・接続解除・キー変更の反映・最終回答のミラー到達
- **[ミラー]** 開いた直後の着地位置・回答フッターの時刻・`"` での表示切れ
- **[起動導線]** スマホのソフトキーボードが勝手に開く／接続確認の失敗で起動ボタンが固着

## [0.6.0](0.6.0.ja.md) — 2026-08-02

**CLI ピン** — OpenCode 1.18.11 / rtk 0.44.2

**New / Improved**

- **[ブラウザ受け渡し]** エージェントが操作しているページを人に渡せる（最後の公開・送信・同意のクリックは代行しない）
- **[表示設定]** 思考の展開表示をエージェント種別ごとに設定（既定 off）
- **[i18n]** Console が表示言語で話す（アシスタント・返信候補・compact の引き継ぎ・作業計画）
- **[完了報告]** どちらの言語でも読める
- **[配布/Compose]** ⚠️ 破壊的変更: イメージを tar からではなく GHCR から pull する

**Fixed**

- **[使用量チップ/claude]** 丸一日固まることがあった（ステータスラインが包み直され、やがて実行できなくなる）

## [0.5.1](0.5.1.ja.md) — 2026-08-01

**New / Improved**

- **[リリースゲート]** 全成果物を公開前に再帰的に展開して検査する
- **[コミットグラフ]** ブランチとタグをラベルの列ではなく折りたたみ 1 つに

**Fixed**

- **[配布物]** Console のバンドルがソースのコメントを抱えていた（0.1.0〜0.5.0 のダウンロードは取り下げ）
- **[i18n]** 返信言語が *auto* のとき、英語 Console でも日本語で返っていた

## [0.5.0](0.5.0.ja.md) — 2026-08-01

**CLI ピン** — Codex 0.146.0 / OpenCode 1.18.10 / Copilot 1.0.77 / Antigravity 1.1.9 / Kiro 2.16.0 / rtk 0.44.1

**New / Improved**

- **[作業グループ]** リポジトリ・チャット・セッションをプロジェクト単位でまとめ、左ペインを切り替える
- **[MCP]** 自分の MCP サーバーを登録（stdio / リモート HTTP・接続テスト・テナント管理者は全員へ配布）
- **[メモリ管理]** メモリのファイルを版管理（履歴と差分・巻き戻し・バンドルの書き出し／取り込み）
- **[エディタ]** 開いているファイルへの編集を依頼し、差分で確認してから受け入れる
- **[スキルピッカー]** セッションチャットから引数付きで選べる
- **[プラン]** 一節を選んで注釈を付け、まとめて送れる
- **[利用上限/claude]** 自動復帰（費用のかからない「リセットを待つ」の確定と 1 回だけの再開予約）
- **[エージェント切替]** 会話の途中で切り替え／**[モデル]** 使わないモデルを種別ごとに隠す
- **[プラン持ち越し]** 作業計画が引き継ぎで失われない
- **[トークン削減]** アシスタント↔セッション間の消費を大きく削減（5 つのつまみ）
- **[ライトモード]** 実測コントラストに基づいて作り直し
- **[掃除]** 段階制（アーカイブ → worktree の削除 → 棚の解放）
- **[worktree]** 既存ブランチで作れる／**[更新バッジ]** 稼働中が古いと Workspace バーに「要再起動」
- **[左ペイン・Markdown・命名]** プロジェクト別のまとめ・front matter 表示・commit / セッション id の自動リンク・名称整理

**Fixed**

- **[利用上限/セッション状態]** 上限のメニュー後、「実行中」のまま戻らなくなることがあった（再起動以外に手が無い）
- **[MCP/opencode]** 1.18.8 で MCP ツールが全部消えていた
- **[完了報告]** 消えることがあった（opencode のアシスタントセッションは届けておらず、codex も失敗することがあった）
- **[ファイル検索/スキルピッカー]** Console が真っ暗になることがあった
- **[更新バッジ/Docker]** 消えなくなる／**[AI 補助]** 件名が前置きを伴い表示言語を無視する

## [0.4.0](0.4.0.ja.md) — 2026-07-27

**New / Improved**

- **[使用量]** 機能別の使用量タブ（セッションのターンと fleet 自身の補助呼び出しを 1 つの台帳で）
- **[エディタ]** File ペインでのテキスト／コード編集（undo 付き未保存バッファ・リビジョン検査）
- **[削除ロック]** セッション・作業コピー・会話を固定（REST 層で強制）
- **[中断ターン再開]** 送り直せば直る理由で落ちたターンを再開（2 回まで・既定 on）
- **[アシスタント/モデル]** チャット用と補助生成用に別々のモデルを指定
- **[opencode]** モデル一覧の絞り込みと失敗ターンの表示／**[モバイル]** 設定を一覧から開く形に

**Fixed**

- **[アシスタントチャット]** 別のチャットを開くと会話間で回答が混ざることがあった
- **[削除ロック]** 状態が再読み込みするまで反映されなかった
- **[プラン]** 再提示されたプランの承認バッジが正しくなかった
- **[ファイル保存]** 保存・復元の競合（放棄された PUT が進む・古い読み取りが保存成功に見える）
- **[使用量台帳]** 取りこぼし・書き込み阻害・二重計上

## [0.3.0](0.3.0.ja.md) — 2026-07-25

**CLI ピン** — Claude Code 2.1.220 / Codex 0.145.0 / OpenCode 1.18.5 / Copilot 1.0.75 / Antigravity 1.1.7 / Cursor 2026.07.23 / Kiro 2.14.2（新規）

**New / Improved**

- **[エージェント種別]** Kiro CLI 対応（7 種目）
- **[返信サジェスト]** 学習した定型返信のチップと、✨ による文脈に沿った生成
- **[オペレーター]** セッションの質問への回答とプランの承認・却下（無人で回す自動走行モードつき）
- **[スケジュール]** セッションではなくオペレーターとの会話へ発火できる
- **[メモ]** 折りたためるカテゴリにまとめた
- **[native/更新]** ホスト更新の案内を設定画面ではなく上部バーに
- **[CLI 自己更新]** 実際に前へ進むようになった（全ツールを 1 つのシャドウ方式に統一）
- **[使用量]** Opus 5 / Sonnet 5 を 1M コンテキスト扱い／**[モバイル]** エージェント選択が横スワイプに
- **[配布/ライセンス]** dist repo に `LICENSE` と `NOTICE`・以後のリリースにノートが付く

**Fixed**

- **[完了報告/背景作業]** サブエージェントが動いている最中にセッションが終わると報告が失われることがあった
- **[転写]** スキルがコマンドタグを逆順に出すと、利用者のターンが丸ごとミラーから消えていた
- **[スケジュール/掃除]** 有効なスケジュールが参照する worktree・セッションの削除を、黙って壊す代わりに拒否する

## [0.2.3](0.2.3.ja.md) — 2026-07-24

**New / Improved**

- **[メモ]** セッションの入力欄へドラッグして送れる
- **[git 接続]** GitHub トークン発行時に必要な権限を設定モーダルが説明する
- **[左ペイン]** clone / チェックアウト後に再読み込みし、新しい作業コピーが現れる
- **[native / SVN]** アカウントメニューを常時表示・SVN のフォルダ命名と文言を修正

**Fixed**

- **[ペイン切り離し]** 切り離しボタンがペインヘッダーの操作と重なっていた

## [0.2.2](0.2.2.ja.md) — 2026-07-24

**New / Improved**

- **[ペイン切り離し]** どのペインも独立したブラウザタブへ切り離せる
- **[スケジュール]** 詳細・編集モーダル
- **[アシスタントチャット]** Cursor を使える
- **[メモ/アシスタント]** 行に `⋯` メニュー（削除をその中へ）
- **[設定モーダル]** 拡大とスマホでの見出し表示／**[セッション上限]** shell / SSM を数えない
- **[引き継ぎ/コマンドパレット]** 選択肢を起動モーダルに揃え、矢印キー選択がスクロール追従

**Fixed**

- **[cursor/アシスタント]** ヘッドレスの Cursor が確認なしに書き込み操作を実行できてしまっていた
- **[スケジュール]** 長期セッションを再利用する定時実行が黙って消えることがあった

## [0.2.1](0.2.1.ja.md) — 2026-07-23

**New / Improved**

- **[引き継ぎ]** 作業を新しいセッションへ持ち越す操作が 1 つのモーダルに（旧「fork」）
- **[git 接続/Bitbucket]** 接続カードが必要なスコープを示し、接続時に検査する
- **[cursor]** 返信ごとにモデルバッジ／**[キー設定]** 送信キーを *Keys* タブへ

**Fixed**

- **[git 接続/Bitbucket]** API トークンでの clone / push が認証に失敗していた
- **[ミラー]** セッションが動いている間、質問への回答・プラン承認・委任が出なかった

## [0.2.0](0.2.0.ja.md) — 2026-07-23

**CLI ピン** — Cursor 2026.07.20（新規）

**New / Improved**

- **[チャットブリッジ]** Discord / Slack からセッションを操作（セッションごとのスレッド・ボタンでの回答）
- **[スケジュール]** cron・間隔・1 回きりの定時実行（停止中の Workspace を起こして実行し、元の状態に戻す）
- **[エージェント種別]** Cursor CLI 対応（6 種目）
- **[SVN]** Subversion のチェックアウト（basic 認証・サブパス・自己署名証明書）
- **[native/自動更新]** ホストバイナリ `af` の自動更新（適用は明示操作）
- **[copilot]** モデル選択と使用量チップに対応
- **[通信量削減]** gzip・ETag による再検証・4 本の定期ポーリングを 1 本の SSE に
- **[設定モーダル]** 10 個の平らなタブを 3 グループに再編／**[ガイド]** 利用者ガイドを二言語化
- **[ミラー]** スクロール追従が正直に・「最新へ」を常設・返信前の空白を解消・ライトボックスが戻るに応答

**Fixed**

- **[プラン]** 却下が承認として記録されていた
- **[リモートコントロール]** 既定を off に（既存 Workspace にも 1 度だけ適用）

## [0.1.2](0.1.2.ja.md) — 2026-07-21

**New / Improved**

- **[Workspace 起動]** 進捗ダイアログ（boot-install がどの段階かを表示）
- **[配布/README]** Getting Started・機能一覧・アンインストール手順と日本語訳

**Fixed**

- **[claude/native]** Claude セッションが入力をまったく受け付けなかった（`git credential` のプロンプトが pty を奪う）
- **[Workspace 起動]** 初回起動中のダウンロード失敗で中途半端なまま残らなくなった（再試行する）
- **[native/`af start`]** 最初の `boot-install` の進捗をターミナルに流すようにした

## [0.1.1](0.1.1.ja.md) — 2026-07-21

**New / Improved**

- **[設定/アシスタント]** アシスタント設定をセッション設定から切り離し、独立したタブに
- **[配布物/i18n]** 利用者の目に触れるものをすべて英語化・README の冒頭を刷新

**Fixed** — なし

## [0.1.0](0.1.0.ja.md) — 2026-07-21（初回公開）

**CLI ピン** — Claude Code 2.1.215 / Codex 0.144.6 / OpenCode 1.18.3 / Copilot 1.0.73 / Antigravity 1.1.5 / rtk 0.43.0

**New**

- **[エージェント種別]** 5 種のエージェント CLI を 1 つの Console から（Claude Code / Codex / OpenCode / Copilot / Antigravity）
- **[Workspace]** ユーザーごとの隔離（CPU / メモリのクォータ・永続する home・ネットワーク分離）
- **[リポジトリ/worktree]** 実際の git リポジトリで並列にセッション（HTTPS clone・LFS・submodule）
- **[Control Plane]** Workspace のオーケストレーション・資格情報の暗号化・クォータ・管理画面
- **[配布]** Docker 不要の native パッケージと Docker Compose バンドルの 2 形態
