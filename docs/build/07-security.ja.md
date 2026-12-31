---
audience: "認証・暗号・隔離・監査・egress に触れる人"
source_of_truth: "コード（本書は境界と設計意図）"
---

# 07. セキュリティ — 脅威モデル・認証・暗号・監査

[English](07-security.md) | 日本語

## 7.1 脅威モデルと信頼境界

各 Workspace では CLI エージェントが**任意コードを実行**する（承認確認のスキップ運用を含む）。
「ユーザーのセッションが untrusted コードを動かす」前提で境界を設計する。守るのは
**他ユーザーのデータ / CP・ホスト基盤 / シークレット / 情報持ち出し**。

この「承認を全部スキップして起動する」は **2026-08 以降は既定であって固定ではない**——利用者が
kind 毎／セッション毎にオフにできる（[decisions/0056](../decisions/0056-tool-permission-choice.ja.md)。
どの kind が選べるかは [ref/agents](../../guide/ref/agents.ja.md)）。
ただし**境界の設計は変えない**: オフにできるのは一部の kind だけで、TUI 内でモードを戻すこともでき、
CLI 自身の設定経路まで塞いではいない。つまり承認確認は**事故を減らす手当**であって隔離境界では
なく、依然として Workspace の境界が唯一の砦である。

```
信頼度 低 ┌──────────────────────────────┐
          │ Workspace の内部              │ ← 任意コード実行を許容する領域
          └──────────────┬───────────────┘
                         │ 主要な隔離境界
信頼度 高 ┌──────────────▼───────────────┐
          │ Control Plane / ホスト / クラウド │ ← Workspace から侵害されてはならない
          └──────────────────────────────┘
```

**前提の限界（正直に明記）**: 1 デプロイ内では CP が全 Workspace の鍵を握るため、
**CP/ホストが侵害されるとそのデプロイ内の分離は一括で破れる**。

- `docker` では CP が Docker ソケット（ホスト root 相当）を持つ。
- `ecs` / `ecs-ec2` では CP のタスクロール（`deploy/aws/ecs/cfn/20-platform.yaml` の `CpTaskRole`）が、
  Workspace のサービスの作成・削除、全 Workspace の `AGENT_TOKEN` と DEK を載せた `/af-ws/` 配下の
  SSM パラメータの書き込み、home ボリュームの付け替え、`ssm:SendCommand` によるスロット上での
  シェル実行、（エンジンのスタックがあれば）GPU インスタンスの購入を行える。`SendCommand` は
  `AWS-RunShellScript` ドキュメントで、このプールの `af-pool` と `af-role=slot` のタグを持つ
  インスタンスに対してだけ許される（[#1182](https://github.com/k-k1/agent-fleet/issues/1182)）。
  そしてこのロールは既存のインスタンスをその集合へ移せない。タグの書き込みにも柵がある
  （`Ec2Tag*` の statement）。作成時のタグ付けは自分の `RunInstances` / `CreateFleet` /
  `CreateVolume` / `CreateSnapshot` 経由で、このプールの `af-pool` を付ける場合に限る。作成後は、
  すでにこのプールの `af-pool` を持つリソースに限り、`af-pool` キー自体には触れられず、`af-role` は
  `quarantined`（インスタンス）か `golden` / `golden-rejected`（スナップショット）にしか変えられない
  （`slot` へは不可）。`AF-ROLE` のような大文字小文字違いもそのキーとして扱う。したがって CP の不具合でも
  侵害された CP でも、自分のプールへ自分で起動したインスタンス以外へ `ssm:SendCommand` を送れない。アカウント内のほかの SSM 管理下の機械、
  別デプロイのスロット、このデプロイのエンジン機は宛先にならない
  （[#1419](https://github.com/k-k1/agent-fleet/issues/1419)）。ほかの EC2 の書き込みにも同じ柵がある
  （[#1423](https://github.com/k-k1/agent-fleet/issues/1423)）。起動・停止・終了・付け替え・切り離し・
  拡張・削除は、このプールの `af-pool` を持つインスタンス・ボリューム・スナップショットにだけ効き、
  2 つのリソースを名指す呼び出しでは両側とも要る。だから他人のインスタンスからボリュームを外すことも、
  よそのボリュームを自分のスロットに付けることもできない。作るものにはこのプールの `af-pool` が要り
  （`aws:RequestTag`）、複製の元もすでにプールのものでなければならない。よそのボリュームの
  スナップショットも、よそのスナップショットからの復元もできない。`iam:PassRole` が名指すのは
  自分の `40-ec2-pool` スタックのスロットロールだけだ。起動の元にも柵がある
  （[#1522](https://github.com/k-k1/agent-fleet/issues/1522)）。イメージは Amazon の所有
  （`ec2:Owner` = `amazon`）か公開のもの、または `40-ec2-pool` が名指すスロット AMI に限られる。
  だからこのアカウントのものも他アカウントのものも、非公開イメージはそのスロット AMI でない限り起動できない。
  ブロックデバイスマッピングにはこのアカウントが持つスナップショットを指定できないので、別デプロイの
  休止中の home やバックアップから、あるいはそれから作った非公開イメージからスロットを起動することもできない。
  エンジン機の購入である `CreateFleet` にも、`ImageId` の上書きに対して同じイメージの柵がある。
  残るものが 3 つある。他アカウントが所有しこのアカウントへ共有されたスナップショットは、追加ディスクとして
  指定できる。スナップショットの柵は否定形（アカウントに対する `StringNotEquals`）で、AMI 自身の
  スナップショットを IAM が評価するかが文書に無く、肯定形だとそのときすべての起動を拒むから選んだ。
  AWS がこのアカウントのスナップショットに所有者を示さなければ、柵は黙って効かない。そして `CreateFleet` の
  マッピングの上書きに柵が効くのは、instant フリートが起動を呼び出し元の `RunInstances` で認可するとき
  （ADR 0077 の前提）だけだ。`CreateFleet` はスナップショットを名指さず、作られるボリュームの
  `ec2:ParentSnapshot` は所有者を含まない ARN だからである。これを確かめる実機確認は #1522 の PR に挙げてある。
- どのターゲットでも CP が DEK を unwrap して平文で注入する（§7.6）。

会社間は別デプロイゆえ波及しない——これが提供モデルの強み（[decisions/0001](../decisions/0001-self-host-vs-saas.ja.md)）。
**`ecs` / `ecs-ec2` では、デプロイごとに AWS アカウントを分けている場合に限る。** `CpTaskRole` の範囲は
デプロイではなくアカウントだ。`EcsDrive`・`EcsContainerInstances` は条件なしの `Resource: "*"` で、
`SsmWorkspaceParams` の `parameter/af-ws/*` はアカウント全体で 1 つの接頭辞（パスにデプロイを含まない）。
したがって侵害された CP は、同じアカウントの別デプロイのサービスを更新・削除し、その Workspace の
`AGENT_TOKEN` と DEK を読み書きできる。できないのは、そのデプロイのインスタンスのタグを
付け替えること、そのプールへリソースを紛れ込ませること、そのインスタンス・ボリューム・スナップショットを
停止・終了・付け替え・切り離し・スナップショット・削除すること（EC2 の書き込みは書き手自身の
`af-pool` に縛られている）、そしてその home のスナップショットからスロットを起動すること（上の
`RunInstances` のイメージとスナップショットの柵。実機確認待ち）だ。ECS と EFS のタグ書き込みはこのクラスターのサービスと CP が書くキーに
限られるが、EFS のアクセスポイントは `af-pool` を持たないので、その限定はキーによるもので
デプロイによるものではない。
緩和候補: rootless Docker / socket-proxy / CP ロールの絞り込み。

## 7.2 隔離コントロール

各ターゲットで Workspace が**何であるか**は [ref/deploy-targets](../../guide/ref/deploy-targets.ja.md)。
この表は、あるメンバーの Workspace を他のメンバーのもの、そして CP から隔てているものである。

| 対象 | docker（既定） | ecs（Fargate） | ecs-ec2（本番） | kubernetes |
|------|----------------|----------------|-----------------|---|
| ユーザー間ファイル | そのメンバーの home を `<WS_DATA>/[<slug>/]<key>/home` から bind mount。**他ユーザーの home はマウントされない** | membership ごとの EFS アクセスポイント（`/home/<membership>`・`/claude-config/<membership>`）で root dir を固定。uid/gid は全員共通（`AF_ECS_POSIX_UID` / `_GID`）。ファイルシステムポリシー（`10-data.yaml`）が、TLS なし・アクセスポイントなし・マウントターゲット経由でないマウントを拒否するので、Workspace からルートは見えない。ルートをマウントできるのは Home タスクのロール（IAM 認可）だけ。**アクセスポイントの選択は依然としてクライアント側**: Workspace のボリュームは IAM 認可なしでマウントされ、タスクロールも共有なので、`ecs` では他メンバーのアクセスポイント ID を知るタスクはそれをマウントできる（メンバーごとのタスクロールは不採用: [SECURITY.md](../../SECURITY.md)）。`ecs-ec2` ではスロットがアクセスポイントをマウントしてタスクは bind するだけなので、`EfsWorkspaceIngress=deny`（`10-data`）にすれば Workspace のタスクは NFS の接続そのものを開けない | メンバー専用の EBS ボリューム。**同時に 1 メンバーだけ**に仕えるスロットへ付け（[decisions/0045](../decisions/0045-ec2-persistent-workspace.ja.md) 決定 8）、CP が SSM でマウントする。Claude の状態と保持する dotfile は EFS アクセスポイントに残る（同じファイルシステムポリシー、同じ限界） | Workspace ごとに claim 2 本。参照するのはその Workspace の StatefulSet だけで、ストレージドライバが対応すれば `ReadWriteOncePod`。メンバーは Workspace の名前空間に Kubernetes API で触れない — そこで Pod を作れる者はどの claim でもマウントできる |
| プロセス / メモリ | 1 membership = 1 コンテナ。`--memory`（`WS_MEMORY` 既定 `1g`・Workspace ごとに上書き可）、指定時は `--cpus` | 1 タスク。Fargate はタスク間でカーネルを共有しない | スロット 1 台に 1 タスク。メモリはスロットの容量より下で頭打ち（`AF_ECS_EC2_HOST_RESERVE_MB`）。スロットのルートボリュームは前のメンバーより長生きするので `/tmp` は tmpfs | 1 Workspace = 1 Pod。CPU・メモリ・ephemeral-storage の request と limit は Workspace のサイジングから。`/tmp` はサイズ上限付きの `emptyDir`。ephemeral-storage の limit は事後の退避で効くので、ノードのディスクの余裕と disk-pressure の警報が残りを受け持つ |
| ネットワーク | Workspace ごとの network（`af-net-…`）で相互到達を遮断。Agent はホストの loopback にだけ publish | `awsvpc`: タスクごとに ENI を持ち Workspace 用 SG に入る。SG は CP の SG からの Agent ポートだけを通し、他の Workspace からは通さない。公開 IP は付けない。外向きは開いている（`EgressRoute=gateway` なら egress gateway を通る。§7.8） | ecs と同じ。スロット自身の SG は ingress なし | NetworkPolicy（実装する CNI でだけ効く）: Agent のポートは CP の Pod からだけ。egress はクラスタ DNS、CP の Workspace 専用リスナ、私設・リンクローカル・クラスタ自身のレンジを除くインターネット。それ以外の外向きは開いている（§7.8） |
| 権限 | 非特権・`dev` で動く。Chromium の setuid サンドボックスが namespace を作れるよう **bounding set に `SYS_ADMIN` を足す**。他の setuid/setgid バイナリが残るとイメージのビルドが失敗するので、`dev` 自身は実効 capability を持たない | 特権モードなし・capability の追加なし（Fargate は `SYS_ADMIN` を足せないのでブラウザ機能なし: `BrowserUnavailable`） | 非特権。docker と同じ理由で、agent コンテナの bounding set に **`SYS_ADMIN` を足す**（タスク定義の `linuxParameters.capabilities`）。足さないとスロットの Docker 既定の seccomp が名前空間を断り、Chromium が起動時に落ちる。イメージは `chrome-sandbox` だけを setuid の経路に保つ。スロット側の対策が 2 つ付く（`cfn/40-ec2-pool.yaml` の user data）：`user.max_user_namespaces=0`（`SYS_ADMIN` に届くのは setuid ヘルパー経由だけになり、ほかのプロセスはユーザー名前空間を作れない。実測で `unshare -U` は ENOSPC、browser-smoke は通る）と、ホームボリュームの `nosuid,nodev` マウント。`kernel.unprivileged_bpf_disabled`（1）と `kernel.perf_event_paranoid`（2）は AL2023 で既に厳しいと実測したので触らない。スロットはその場でパッチを当てず、カーネルの修正は AMI の更新とスロット交換で届ける。どちらの対策もテンプレートに入った後に起動したスロットにだけ効く | 名前空間に `restricted` の Pod Security Standard を強制（CP には変えられないラベル）: 非特権・非 root・能力の追加なし・ホストの名前空間なし・`hostPath` なし — Fargate の水準で、Chromium 用の `SYS_ADMIN` も無い |
| クラウドの権限 | なし | タスクロール `WsTaskRole` は**ポリシーを 1 つも持たない**。`AGENT_TOKEN` と DEK はタスク定義の `secrets`（SSM。Workspace 用実行ロール `WsExecRole` が読み、読めるのは `/af-ws/*` だけで `/af-cp/*` は読めない。Control Plane 自身の秘密は別の `ExecRole` が読み、移行の 1 リリースの間は `/af-ws/*` も読め、その後外す）。両ロールは全 Workspace で共有なので、ある Workspace のタスク定義が他の Workspace のパラメータを名指すことは原理上できる。Workspace ごとの絞り込みは後続課題で届く | 同じタスクロール。スロットのインスタンスロールは ECS 登録・SSM 管理・イメージ取得・ログだけ。加えて `/af-cp` と `/af-ws` への `ssm:GetParameter*` を明示 Deny する（`AmazonSSMManagedInstanceCore` は全パラメータの読み取りを許すため） | なし: サービスアカウントのトークンはマウントせず、名前空間とそのサービスアカウントを名指す IAM 付与は無い。GKE では Workspace を載せるプールはすべて GKE メタデータサーバを使い、`169.254.0.0/16` への egress は拒否。`AGENT_TOKEN`・DEK・発行したトークンは Workspace ごとの Secret から `envFrom` で届き、Secret は etcd 内で暗号化（GKE では Cloud KMS） |
| 機微状態の退避 | Agent の平文状態は 2nd mount（`CLAUDE_CONFIG_DIR=/var/lib/af/claude`）で**ファイルブラウザの範囲外**へ。暗号化ストアは home 据置で Agent の denylist（`fsDeny`）の内側 | 同左（イメージ・Agent は共通） | 同左 | 同じ。2 本目の claim の上 |

**`kubernetes` の列は、前提条件を満たすクラスタでだけ成り立つ**（NetworkPolicy を
強制する CNI・Secret の暗号化・private か承認済みネットワークに限った control plane・kubelet の
読み取り専用ポートの無効化）。CP からはそれが見えない
（[guide/operate/kubernetes/overview.ja.md](../../guide/operate/kubernetes/overview.ja.md#前提条件)・[decisions/0106](../decisions/0106-kubernetes-runtime.ja.md) 決定 7）。
そこで CP が乗っ取られた場合に届くのは Workspace の名前空間 — すべての Workspace の Secret と、
作れるが特権にはできない Pod — で、読み取り専用のクラスタロールを通じてもそれ以上には届かない。

**`native` にはこのどれも無い。** Agent をサンドボックスしたホストのプロセスとして動かし、
コンテナ境界もメモリ上限も無いので**単一ユーザー専用**: CP は `AUTH` が `dev` 以外なら起動を拒む
（`AF_RUNTIME=native is single-user only`）。

**限界**: Workspace 内の shell は Agent と同じ uid で動くので、本人の BYO トークン・`AF_SECRET_KEY`・
`AGENT_TOKEN` を本人のセッションから不可視にはできない（原理的に不可）。ブラウザ不可視 +
at-rest 暗号 + env 注入で実用十分とする設計判断。セッション内で動くコードにとっての意味は
[SECURITY.md](../../SECURITY.md) に書いてある。
同じ理由で、メンバーの Console とセッションを区別すべきルートは Agent が持つものには頼れず、CP だけが作れる
印に頼る（§7.5.1）。

### 7.2.1 エンジン: 到達できることがアクセス制御

デプロイ自前のモデルサーバー——llama.cpp・ComfyUI
（[decisions/0071](../decisions/0071-self-hosted-inference-engines.ja.md)）——はどの Workspace の
外にもある。**Workspace がそれに届くのは CP のゲートウェイ経由だけ**——`/engine/{key}/v1/*` と、
走っているエンジンが起動したときの窓を Agent が読む `GET /engine/{key}/props`（`internal/enginegw/gateway.go`）:

- llama-server は変更系のエンドポイントを持ち、ComfyUI は認証を一切持たないので、
  **ポートに誰が届くかがアクセス制御**である。AWS ではエンジンの SG（`60-engines.yaml` の
  `EngineSg`）が CP の SG からのエンジンポートだけを通し、Workspace は載っていない。
  llama-server には SSM の API キー（`LlmApiKeySsmParam`）も渡し、CP が上流へ付ける——2 本目の
  鍵で、読めなくても致命にしないのは意図どおり（`readEngineAPIKey`）。
- ゲートウェイはログインの門から除外され、自前で認証する。Workspace は membership ごとの
  発行トークン（`AF_ENGINE_ISSUE_TOKEN`・`afei_…`）を持ち、`POST /internal/engine/token` で
  membership とエンジンのキー 1 つ、それに呼び出し側が指定したときは 1 セッション（lcpp の
  セッションやターミナルの opencode セッション）に縛られたトークン（`afe_…`・有効 30 日）と交換する。
  指定しない経路（opencode の共有 Managed デーモン・画像生成・起動時の問い合わせ）では
  Workspace 全体が単位になる。毎回、membership が生きている
  ことと、テナントがそのエンジンを使えることを確かめ直す。
- `docker` / `native` のエンジンは運用者がネットワーク上で既に動かしているもの
  （[decisions/0076](../decisions/0076-external-image-engine-on-lan.ja.md)）。その bearer は
  `AF_ENGINE_API_KEY_<KEY>` から来て、Workspace が直接届くかどうかは運用者のネットワーク次第。
  メンバー自身の llama.cpp 接続は Workspace が自分で繋ぎ、ゲートウェイを通らない。
- `ecs-ec2` では **CP が GPU インスタンスを自分で買う**
  （[decisions/0077](../decisions/0077-engine-boxes-bought-by-cp.ja.md)）。それで CP のロールに
  増えるのは `60-engines.yaml` の `CpIngestPolicy` だけ: `ec2:CreateFleet` / `DescribeFleets` /
  `DeleteFleets`、エンジンのインスタンスロールの `iam:PassRole`、Spot と EC2 Fleet の
  サービスリンクロール、モデル取り込み用に取り込みタスク定義への `ecs:RunTask` と
  Hugging Face・Civitai のトークン secret への書き込み。エンジンのインスタンスロールは ECS 登録と
  SSM 管理、エンジンのタスクロールはモデルバケットの読み取り。

VOICEVOX はこのゲートウェイの後ろではない: Console が CP に頼み（`/api/tts/*`・通常のログインの
内側）、CP がエンジンを呼ぶ。エンジンの SG は CP だけを通す。

### 7.2.2 フォルダの書き出し（`GET /api/fs/download-zip`）

1 回のリクエストで数に上限の無いファイルを読む、ファイルブラウザ唯一の経路
（[decisions/0111](../decisions/0111-folder-zip-download.ja.md)）。攻撃者が試す順に境界を並べる。

- **ファイルの読み取りより広くは届かない。** CP の経路は許可リストの明示の 1 行で、通常の本人確認と
  テナント解決（`withResolved`）の後ろにある。Agent の経路も、ほかと同じトークンの後ろ。閲覧ルート相対の
  パス、またはスクラッチ／配布ドキュメントのルート配下の絶対パスだけで、それ以外は通らない。
  **ルートそのものは断る。**
- **シンボリックリンクは一切たどらない。** 開始フォルダ・各子フォルダ・各ファイルを、ルート fd からの相対で
  `openat2(RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS)` により*使う瞬間に*開くので、走査の後のすり替えは
  開くのに失敗する。開始パスの途中のリンクは 400、フォルダ内のリンクは除いて数える。**名前が複数ある通常ファイル**
  （`st_nlink > 1`。走査時と、開いた記述子で再度）も同じ: 拒否リストにあるファイルへのハードリンクは
  シンボリックリンクではないので、`NO_SYMLINKS` では見えない。
  `.codex/generated_images` の 1 枚だけ読める例外は**引き継がない**（`resolveZipRoot` は専用の解決器）。
- **拒否リスト（`fsDeny`）は降りる前に刈る。** 閲覧ルート相対のパスで当てるので、祖先を書き出しても
  拒否されたツリーは入らない。一時のアーカイブは Agent の状態ディレクトリの下にあり、そこ自体が拒否リストの中。
- **不正な名前は書き出しを失敗させる**（422）。書き換えも、黙って落とすこともしない。不正な UTF-8・
  バックスラッシュ・制御文字・`.`/`..`/空の要素・ドライブ指定・重複。
- **資源の上限。** ファイル数・フォルダ数・深さ・見たエントリ数・名前の量・読んだバイト数（実際に読んだ
  バイトで数える）・書いたバイト数・走査とビルドの時間・転送の時間のすべてに上限があり（時間の上限は協調的: すでに固まったボリューム上の
  システムコールは中断されず、返るまでスロットを握る）、ワークスペースごとに
  同時に作るのは 1 つ、一時ファイルは作った時点でリンクを外すのでクラッシュしても漏れない。上限は
  [guide/ref/limits](../../guide/ref/limits.ja.md)。
- **監査はしない**（通常の読み取りはしない、`proxy.go`）。一括の書き出しを監査すべきかは未決
  （decisions/0111 の状態行）。
- **ハードリンクの検査は zip だけ。** 通常のファイル読み取り（`/fs/file`・`/fs/download`・
  `/fs/imagesize`・サムネイルの先読み）はシンボリックリンクと通常ファイル以外を断るが、
  `st_nlink > 1` は断**らない**: ハードリンクは作業ツリーでは普通にあり（パッケージマネージャのストア、
  git オブジェクト）、断ると通常の閲覧が壊れる。拒否リストのファイルへのリンクは、同じ uid で動くコードなら
  そのファイルを直接読めるので防御の上積みにしかならない。一括の書き出しだけ厳しい規則を保つのは、
  人がファイルを 1 つずつ指名せずにフォルダ配下をすべて読む唯一の経路だから。
- **変更系は拒否エントリの祖先も断る。** 名前変更（両端）・削除・mkdir・新規ファイル・アップロードは、
  拒否エントリ・その子孫・**それを含むフォルダ**（`.config`・`.local`・`.local/share`・閲覧ルート）に
  403 を返す。書かれたパスと、シンボリックリンク解決後のパスの両方で判定する（`fsWriteRefused`）。
  アップロードと画像生成の `out_dir` はリンクになっている送り先フォルダも断る。アップロードは
  `RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS` で開いたディレクトリ fd 経由で書き、生成した画像とそのサイドカーも
  同じ: フォルダはジョブを積んだ時のパスを信用せず、画像を保存する時点で開く。

## 7.3 L1 Console 認証（AUTH 3 モード）

`AUTH` env で分岐。いずれも解決した email を sanitize（小文字化・それ以外の文字の連なりを `-`・
40 字上限）して identity のキーにする。

| モード | 仕組み | 用途 |
|--------|--------|------|
| `oauth` | **CP 自身が OIDC クライアント**（§7.3.1）。`/login`・`/login/{slug}`・`/oauth2/{login,callback,logout,link}` を CP が所有し、成功で署名 cookie（HMAC-SHA256・`AF_COOKIE_SECRET`・HttpOnly・SameSite=Lax・公開 URL が HTTPS なら Secure・TTL `AF_SESSION_TTL` 既定 168h）を発行。compose と AWS のテンプレートが設定するのはこれ | セルフホスト本命。エッジで HTTPS 前提 |
| `proxy` | 上流ゲートウェイの email ヘッダ（`AUTH_EMAIL_HEADER`・既定 `X-Forwarded-Email`）を信頼。**ヘッダ欠落は 401**（フォールバック無し）。ヘッダは消さないので、CP にはそのゲートウェイ経由でしか届かないこと | oauth2-proxy など既存ゲートの流用。**SAML IdP の正式な答えもこれ** — ブリッジする（[decisions/0043](../decisions/0043-login-idp.ja.md)）。AWS のテンプレートには無い |
| `dev` | 固定ユーザー（`DEV_USER`・既定 `dev`）で、デプロイ管理者になる | ローカル開発のみ。**既定値は無い**: `native`/`wsl` 以外では `AUTH` 未設定だと起動を拒否する（`native`/`wsl` は `dev` を要求し、未設定ならこれになる）。そこで `AUTH=dev` にするには `AF_ALLOW_INSECURE_DEV_AUTH=1` が要り、`WARNING` を記録して `deployment_warnings` に `auth_dev` を載せる（`internal/auth/authmode.go`・`master_key_guard.go`）。`PUBLIC_BASE_URL` が https なら常に拒否する（#3485） |

**プロバイダ接続のコールバック**: Jira / Bitbucket の OAuth コールバック（`/api/oauth/{jira,bitbucket}/callback`）は
ゲートの内側にある。開始時に開始者の identity と membership を記録し、コールバックは、セッションがその identity で、
membership が有効で、そのテナントのログイン方式・接続元ルールを現在のセッションが満たすときだけコードを交換する。
トークンはその membership の Workspace に入る。それ以外はエラー表示で何も保存しないので、本人としてサインインし直して接続し直す。

**authGate の要点**（`oauth` モード）:

- 全リクエストを検査し、**受信した識別ヘッダを必ず削除**してから検証済みのものを自ら注入する
  （エッジがヘッダ素通しでも成りすまし不可）。
- 除外パスは 1 箇所で宣言する（`routes.go` と各ルート群の横の `exemptExact` / `exemptPrefix`）:
  ログイン導線・死活と readiness・ブランド資産と web manifest（監視や未認証のページは
  サインインできない）、自前認証を持つ面——`/mcp`（Bearer PAT）・`/git/`（git トークンの Basic）・
  `/engine/`（§7.2.1）・`/internal/`（用途ごとの Bearer トークン: egress・メモ・スケジュール・
  MCP サーバー・docs・AWS プロファイル・git OAuth の更新・エンジントークン）——と旧パスの
  リダイレクト。
- 許可リスト 3 系統の併用可: email（`AF_OAUTH_ALLOWED_EMAILS`）/ ドメイン
  （`AF_OAUTH_ALLOWED_DOMAINS`）/ **判定のたびに読み直すファイル（`AF_OAUTH_ALLOWED_EMAILS_FILE`）
  ＝追加は再起動不要**。provider ごとのリスト（`AF_OIDC_<ID>_ALLOWED_{EMAILS,DOMAINS}`）は、
  その provider ではデプロイ共通リストの**代わりに**使われる。
- **入口の判定は email 軸の「和」**（[decisions/0043](../decisions/0043-login-idp.ja.md)）:

  ```
  ( provider 固有リスト | デプロイ共通リスト )  ∪  ( テナントの自動参加ドメイン | membership 保有 )
  ```

  後半が DB 由来（30 秒キャッシュ・membership やテナントを書くたびに破棄）。**招待された人は
  環境の許可リストに載っていなくても入口を通る**ので、招待運用のデプロイは名簿を 1 箇所に
  寄せられる。**すべて空なら全拒否（fail-closed）は維持**。和を取るのは **email 軸の中だけ**で、
  種類の違う判定（GitHub の org メンバーシップなど）は AND のまま——さもないと membership を
  持つだけで迂回できる。
- **判定はログイン時だけでなく毎リクエスト**。許可リストから消す／membership を無効化すると、
  cookie の期限を待たずに次のリクエストで締め出される。cookie は stateless なので**個別失効は無く**、
  全セッションを即時に切る唯一の手段は cookie secret のローテーション。
- **テナントの門は authGate に置かない。** authGate はテナントを知らない（解決はその先）ので、
  テナント規則を持ち込むと「どのテナントで判定するか」が決まらない。テナント側の判定は解決の
  途中（`resolveFull` / `resolveMembership` がテナントの許可 provider とセッションのものを突合）で
  行い、外れたら **`provider_required`** を返して Console から再サインインへ誘導する
  （403 で終わらせない）。
- **デプロイ管理者リスト（`SUPER_ADMIN_EMAILS`）は起動時に 1 度だけ読み、それが唯一の正。**
  役割のヒントは upgrade-only なので、**降格は起動時の一括処理**（`DemoteSuperAdmins`。email が
  空の identity は名指せないので対象外）。ログイン時同期にしないのは、**退職者は二度とログイン
  しない**ため。

### 7.3.1 ログイン IdP

Google 固定ではなく**汎用 OIDC クライアント 1 本**で、Entra ID / Okta / Keycloak / Auth0 /
Cognito / GitLab が設定だけで載る（`AF_OIDC_PROVIDERS` ＋ `AF_OIDC_<ID>_*`）。Google も同実装の
1 インスタンスで、**env 名（`GOOGLE_OAUTH_*`）は据え置き**＝既存デプロイは無変更。

- ログイン画面には有効な provider の数だけボタンが出る。
- **redirect URI は 1 本のまま**（`/oauth2/callback`）。どの provider かは署名済み state cookie で
  運び、**設定済みの集合と突合してから**分岐する。セッション cookie は provider と subject を
  持ち、毎リクエストの判定はその provider に問う。
- **信頼の根拠に既定値を置かない**（`AF_OIDC_<ID>_TRUST`）。IdP が email を検証済みと言う
  （`email_verified`）か、issuer が単一テナントに固定済み（`issuer`）か。**Entra ID は検証フラグを
  出さない**のでこちら。宣言の無い provider は起動時に無効化される。
- **マルチテナントの issuer（`common` / `organizations` / `consumers`）でテナント制限
  （`AF_OIDC_<ID>_ALLOWED_TIDS`）が空なら起動を止める。** 許すと「Microsoft アカウントを持つ
  全人類」が入口に立ち、個人アカウントは email を付け替えられるので email 許可リストが無意味になる。
- **1 つの IdP の設定ミスで全員を締め出さない**: 設定不足の provider は無効化＋警告で、
  **有効な provider がゼロのときだけ fatal**。
- **id token の署名検証は行わない**（意図どおり）。認可コードフロー・client secret 付き・
  トークンエンドポイントから TLS 直受けのため。テナント id はそのペイロードから読む。
  **フロントチャネルの経路を足すなら JWKS 検証が必須**。JWT ライブラリ依存はゼロ。
- **テナント定義 provider の issuer はテナント側の第三者**なので、CP は discovery 文書が
  指す先を信用しない。issuer は `https` 必須（loopback の `http` は env 設定の provider だけ）。
  テナント provider の issuer への通信（discovery・token・userinfo）は、dial 時に非公開宛先を
  拒否し（`egressallow.AddrRefused`：gateway relay の広い範囲で private を含む。§7.8 の forward proxy が拒否する
  loopback・link-local・未指定より広い）、リダイレクトを辿らないクライアントで行う。
  authorization・token・userinfo の各 endpoint は `https` で、issuer の登録可能ドメイン
  （Public Suffix 考慮）上にあること。issuer と endpoint でドメインが分かれる IdP ファミリー
  （Google の `googleapis.com`、Cognito 既定の `amazoncognito.com`、Microsoft の userinfo 用
  `graph.microsoft.com` とソブリンクラウドの相当ドメイン）を例外として組み込む。独自ドメインの
  Cognito など endpoint が別の場所にある IdP は、運用者が `AF_TENANT_IDP_ENDPOINT_DOMAINS`
  （CSV）にそのドメインを列挙して承認する。判断はテナントのフォームではなくデプロイ設定に置き、
  スキーマ変更は要らない。それ以外はサインインが失敗してログに残る。保存時の pairwise 確認は
  discovery の 1 項目を読むだけで endpoint を呼ばないため、endpoint の固定は掛けない。規則より前に作られて違反する行は削除も書き換えもしない：
  保存・承認済みのまま、https でない issuer はボタンが隠れて警告ログ、issuer のサイト外の endpoint は
  サインインが理由付きのログと共に失敗する。行（または IdP の discovery 文書）を直せば戻る。
  env 設定の provider は変更なし。
- **テナント行が申告したドメインは、デプロイ自身のものと突き合わせて表示する。** テナント間の
  「1 ドメイン 1 テナント」検査に加え、承認画面（レジスタ、および super_admin が見るときのテナント
  一覧）で、申告ドメインのうち `AF_OAUTH_ALLOWED_DOMAINS`・許可ファイルの `@domain` 行・env
  provider 自身のドメイン一覧・`SUPER_ADMIN_EMAILS` のアドレスのドメインに含まれるものを、
  どれに当たるかとともに示す。拒否ではなく警告で、保存せず読むたびに再計算する（行を変えなくても
  デプロイ側の一覧は変わるため）。ゲートは super_admin の承認であり、共有ドメイン上の子会社が自前の
  IdP を使うことは正当にありうる。同じ重なりは、保存と承認のときにテナントを持たないデプロイ全体の別の監査行として残す（読めるのは super_admin だけ）。テナント管理者には
  デプロイのログインドメインが漏れるため見せない。
- **認可コードフローは、開始したブラウザに結び付ける。** サインインごとに PKCE verifier
  （RFC 7636、S256）と、OIDC で `openid` スコープがあるときは nonce を作り、どちらも署名済み
  state cookie に持つ。authorize 要求に `code_challenge` と `nonce`、token 要求に `code_verifier`
  を載せ、ID token に `nonce` があれば照合する（IdP が返さなくても拒否はしない）。コードが
  別のブラウザに漏れても、そこでは引き換えられない。Google・env の OIDC・GitHub・テナント
  定義の provider のすべてに適用する。`code_challenge` を拒否する IdP は provider ごとに
  `AF_OIDC_<ID>_PKCE=off`（GitHub は `AF_GITHUB_PKCE=off`）で外せる。テナント行には外す手段は
  ない。CP 更新時に進行中だったサインインの state cookie には verifier が無く、期限切れと同じ
  「session」エラーでログイン画面に戻す。アカウント連携フローは対象外。

**GitHub だけは専用アダプタ**（OIDC ではない）。許可は**独立した 2 つの門の AND**:

1. **org メンバーシップ**（必須・`AF_GITHUB_ALLOWED_ORGS`）。org が未設定なら provider ごと
   無効化する——**この env が GitHub ログインを有効にする合図**で、許可を与えているのが org
   メンバーシップそのものだから。client id だけでは何も有効にならない。
2. **email 許可リスト**（`AF_GITHUB_ALLOWED_{EMAILS,DOMAINS}`）→ 無ければデプロイ共通 →
   どちらも無ければ org が許可リストそのもの。上の DB 由来の項は**この門にだけ**足される。
   email はアカウントの **primary かつ verified** のアドレス、subject は**数値 id**
   （ログイン名は変えられる）。

毎リクエスト再判定は API 呼び出しになるので subject ごとにキャッシュし
（`AF_GITHUB_MEMBERSHIP_TTL`・既定 10 分）、GitHub 到達不能時は**最後の肯定結果を猶予期間だけ
延命**（`AF_GITHUB_MEMBERSHIP_GRACE`・既定 1 時間）して、超えたら拒否する。

**access token はプロセス内メモリにしか置かない**（cookie に載せれば XSS で漏れる）。
したがって **CP 再起動で判定材料が消える**。その人は org のメンバーのままなので、答えは
**「再ログイン」（`reauth`・API には 401）であって「禁止」ではない**——fail-closed は保ったまま、
事実と違うことを言わない。

**テナント定義のサインイン方法**（`tenant_idp`）で、子会社が自前の IdP——OIDC か GitHub の
org——を持ち込める。env の provider と決定的に違うのは**誰が有効化するか**で、そこが安全性の
全体を支えている:

- **書くのはテナント管理者、有効にできるのはデプロイ管理者だけ。** IdP の登録は「誰であるかを
  宣言する」権限で、identity は email をキーにデプロイ全体で 1 つなので、自分の IdP を有効化
  できる人は情シスのアドレスを名乗るトークンを発行できる。**issuer の固定は防波堤にならない
  （issuer が攻撃者自身）。** 悪意が無くても、セルフサインアップ可能なテナントを善意で登録した
  瞬間にデプロイ全体が開く。
- 承認前は**ボタンが出ず、callback もセッションも通らない**。issuer・client id・信頼の根拠・
  種類・結合に使う claim の変更、許可ドメイン・テナント id・org の**拡大**で承認待ちへ戻る。
  テナント管理者は停止も承認待ちへの差し戻しもでき、状態の変更はすべて監査に残る（`tenant_idp.*`）。
- **provider id は名前空間を分ける**（`t:<tenant-slug>:<name>`）。テナントが env の provider を
  上書きする行を作れない。
- **デプロイ役割は取れない。** identity の upsert は決して降格しないので、ここを抜かれると不正な
  provider を消しても役割が残る。
- **email 一致で既存の identity へ結合しない。** 一度もサインインされていない identity
  （招待の placeholder）だけを claim でき、ログイン実績のあるアドレスは拒否する。
- **入口の門は行の許可ドメイン（必須）だけ**で、デプロイ共通リストにも他テナントの名簿にも
  フォールバックしない。1 ドメインは 1 テナントに属し、これがその issuer の名乗ってよい
  アドレスの範囲を縛る。マルチテナントの issuer では許可テナント id も必須。
- **そのセッションは自テナントにしか入れない。**
- client secret は **テナント鍵で封印して DB に置き**（§7.6 の custodian）、UI へは返さず、
  **復号不能は空にせず明示エラー**にする。秘密がデータディレクトリに入るので、**マスター鍵を
  その外に置くルールの重みは増す**（§7.6）。

サインイン後の認可は [05 §5.4](05-api.ja.md): 自分のリソースのみ + membership 検証、admin API は
役割で絞る（デプロイ管理者はデプロイ全体、テナント管理者は自テナント）。役割は identity と
membership の 2 段（[06 §6.2](06-data.ja.md)）。

### 7.3.2 テナントの接続元制限

「誰か」の次に「どこから」を見る門。テナントごとの `allowed_cidrs`
（[decisions/0047](../decisions/0047-tenant-network-restriction.ja.md)）。

⚠️ **これはネットワーク防御ではない。** 要求は CP に届き、セッションが検証された**あとで**
拒否される。認証前の脆弱性・DoS・探索には効かない（そこは ingress の規則——AWS では
`AlbIngressCidr`——と WAF）。守れるのは「資格情報を持った人が、許されていない場所から
データに触る」だけである。

- **送信元アドレスは申告したプロキシのホップ数で決まる**（`AF_TRUSTED_PROXY_HOPS`・既定 0、
  AWS のテンプレートは 1）。0 = ソケットの相手、N = forwarded-for ヘッダの**右から N 番目**。
  このヘッダは誰でも先頭に足せるが、信頼するホップは**右に**追記するので、右から数える限り偽装が
  効かない。**左端を読む実装だけが危険**。読むのは最外周のミドルウェア 1 箇所だけ
  （authGate が識別ヘッダを 1 箇所で消すのと同じ理由）。
- **Workspace が呼ぶ面は対象外**——`/mcp`・`/git/`・`/engine/`・`/internal/`。送信元は本人の
  Workspace であり、人の所在を表さない。入れると自分の Workspace からの呼び出しを全部塞ぐ。
- **Workspace 専用リスナーは転送ヘッダを一切読まない**（`AF_CP_INTERNAL_LISTEN`・
  [09 §9.3](09-deploy.ja.md)）。ホップ数の設定にかかわらず接続そのもののアドレスを送信元とし、
  識別ヘッダと forwarded-for/-host/-proto 系のヘッダをハンドラの前で全部消す——そこへ接続した
  Workspace は利用者も送信元も名乗れない。配るのはトークンで認証する上記の面だけ。`docker` では
  docker0 のゲートウェイアドレスに bind し、ホスト上のどの Workspace からも届くが LAN のインタフェース
  には載らない。どの経路もそのメンバーシップ自身のトークンを求めるので、公開 URL で得られる以上のものを
  Workspace が得ることはない（`docker` で全インタフェースに bind すると起動時に警告を出す）。
- **締め出しの逃げ道**: デプロイ管理者は対象外。編集者の現在のアドレスを締め出す保存は拒否
  （`would_lock_out`）。プロキシのホップ未申告なのに forwarded-for が届いた場合
  （`proxy_not_configured`）と、チェーンが申告より短い場合（`client_ip_unknown`）も保存を拒否する。

## 7.4 L2 エージェント認証との分離

L2（エージェントを誰として動かすか）はユーザー本人のサインインで、CP は状態の表示と接続の
導線以外に関与しない（[08](08-integrations.ja.md)）。**Workspace を跨いだ認証情報の共有は設計上
禁止**（home 分離がそのまま境界）。メンバーのトークンが CP を通る唯一の場所は git OAuth の更新
（[decisions/0052](../decisions/0052-tenant-git-oauth.ja.md)）: Workspace が refresh token を
`/internal/git-oauth/{bitbucket,jira}/refresh` へ送り、CP がテナントの OAuth アプリの secret を
足して——これで secret を全メンバーのストアへ複写せずに済む——結果を返す。トークンは保存しない。

## 7.5 CP ↔ Agent 認証

- Workspace ごとのトークン（`AGENT_TOKEN`）は Workspace のレコード作成時に発行して永続化する
  （[06](06-data.ja.md)）。Agent へは、`docker run` では 0600 の env ファイル（コマンドラインには
  出さない）、`ecs` / `ecs-ec2` ではタスク定義の `secrets` 経由の SSM SecureString、`native` では
  プロセスの環境変数で届く。レコードの無いコンテナが既にあれば、作り直さず inspect でその
  トークンを採用する。
- すべての中継——REST・SSE・WebSocket・preview・CP 自身から Agent への呼び出し——が Bearer として
  付け、Agent の `RequireToken` が `/healthz` 以外を**定数時間比較**で検証する。未設定なら門は
  開く（開発用のみ）。
- ネットワーク分離（§7.2）との多層防御で、Agent を守る相手は**ネットワークであって自分の
  Workspace ではない**: エージェントのセッションも同じトークンを持つ（af MCP サーバーが要る）ので、
  Agent のどのルートもセッション内のコードから呼べる。人の押下でだけ始まるべき機能は、ルート認証に
  頼らず結果をその押下に結び付ける（[decisions/0102](../decisions/0102-aws-login-through-the-console.ja.md)）。

- メンバーごとの**ブリッジトークン**（メモ・スケジュール・MCP・ドキュメント・エンジン発行・Git OAuth・AWS／GCP プロファイル・ブランチ規則、`AF_PROVIDED_ROUTES=1` のときはルート発行）、内部 git トークン、開発用 IdP のクライアントシークレットも認証情報である。`AGENT_TOKEN` と同じ経路で Workspace に届き、タスク定義の `environment` には決して入れない（古いリビジョンは削除されず、`DescribeTaskDefinition` と CloudTrail は `environment` をそのまま返す）。`ecs` / `ecs-ec2` では `/af-ws/<workspace>/` 配下の SSM SecureString を `secrets` 経由で、docker では 0600 の env ファイル、kubernetes では Secret で渡す（名前の一覧は `runtime/secret_env.go`）。各ブリッジトークンは、署名鍵・membership id・membership の**ブリッジ epoch**（`membership.bridge_epoch`。epoch 0 は鍵そのままなので、アップグレードでは何も無効にならない）の HMAC。削除・再有効化・管理者のローテーション（`POST /api/admin/rotate-bridge-tokens`）で epoch が進み、リクエストごとに読み直すので、それ以前のトークンは即座に通らなくなる。動作中のコンテナは古いトークンを持ったままなので、再起動するまでコンソールに「再起動が必要」と出る。署名鍵は `AF_TOKEN_SIGN_VERSION` で選ぶルートから導出する（0＝既定は従来どおり master そのもの、1 以上は領域分離したルート。トークン鍵が認証情報鍵と導出元を共有せず、保存済みの認証情報に触れずにローテーションできる）。`af-cp advance-bridge-epochs --yes` で全 membership を一度に進める。運用は [ブリッジトークンを入れ替える](../../guide/operate/keys/bridge-tokens.ja.md) を参照。

### 7.5.1 メンバー由来の印

メンバー自身の Console からの要求だけを受け付けるべきルートには、CP が印を付ける
（[decisions/0113](../decisions/0113-member-origin-mark.ja.md)）。手書きの一覧はずれるので、この章はルートを
列挙しない。正はコードで、3 か所ある。

- `control-plane/relays*.go` の `sign` 付きのリレー行。
- CP のハンドラが直接署名するもの（リレー経路以外の `memberOriginSign`：作業項目のコメントとマージ、
  セッション引き継ぎの push）。
- Agent 側では、`workspace/agent/routes.go` で `memberorigin.Require` の内側に登録されたルートと、
  `POST /env/ui-prefs/edit` の条件付き検査（`ui_prefs.go`。メンバーの判断であるスイッチを入れる書き込みのときだけ印を求める）。`PUT /env/ui-prefs` は Agent が断る。

両方のモジュールが突き合わせる、チェックイン済みの一覧は
`workspace/agent/internal/memberorigin/signed_routes.txt` ひとつ
（`control-plane` の `TestSignedRoutesMatchRelayRows`、`workspace/agent` の
`TestSignedRoutesMatchRequireRegistrations`。2 つのモジュールは互いを import できないので、同じファイルをそれぞれが
検査する）。片側だけ署名するルートがあれば、どちらかのテストが落ちる。例外は一覧の `refused` で、まだそのルートを受け付けて
印を求める古い Agent のために CP が署名し、いまの Agent はどの呼び出しにも 410 を返す。

**新しいルートに印が要るとき**：その操作がメンバー自身の判断で、セッションにやらせてはいけないとき。どのセッションも
リレーと同じ `AGENT_TOKEN` を持つため。典型は、メンバーのメモリへの書き込み、メンバーの名前で成果を公開する操作、
会話を外へ送るスイッチ。`sign` 付きのリレー行を足し（またはハンドラで署名し）、Agent のルートを
`memberorigin.Require` で包み、一覧に 1 行足す。

- **非対称にするのは、Agent がセッションに対して秘密を守れないから**（同じ uid、§7.2）。CP はトークン署名
  マスターから導出した Ed25519 鍵で署名し、Agent は公開鍵だけを持って起動する（`AF_MEMBER_ORIGIN_KEYS` と
  `AF_WORKSPACE_ID` / `AF_MEMBERSHIP_ID`）。それを読んだセッションは検証できても署名はできない。
- **署名対象**：メソッド、Agent 側のパス、生のクエリ、本文の SHA-256、Workspace、メンバーシップ、CP の
  identity、`iat`、`exp`（60 秒）、ノンス。Agent は不一致、期限切れや長すぎる有効期間、既に見たノンス
  （`exp` まで最大 4,096 件保持。満杯なら拒否し、記録せずに受け入れることはしない）を拒否する。キャッシュは
  プロセスごとなので、Agent は起動 + 31 秒（受け入れる 30 秒のずれと切り捨て分）より前に発行された印をすべて
  拒否する。CP の時計にかかわらず再起動をまたいだリプレイはできず、代償として Agent の起動から約 31 秒は
  メンバーの書き込みが 503 になる。
- **CP はブラウザが送った `X-AF-Member-Origin` をすべての中継（REST・SSE・プレビュー）で捨て**、列挙した
  ルートだけを、呼び手自身の Workspace に対してだけ署名する。REST と SSE ではすべての Cookie とゲートウェイの
  identity ヘッダーも捨てるので、メンバーのログイン Cookie は Workspace に届かない。
- **中継するリクエストヘッダーは許可リスト**（`control-plane/internal/relayhdr`）で、拒否リストではない。
  コンテンツネゴシエーション、条件付き・範囲リクエスト、WebSocket のハンドシェイク・Fetch Metadata・Client Hints（`Sec-WebSocket-*`・`Sec-Fetch-*`・`Sec-CH-*`）、
  `X-Forwarded-Host` / `-Proto` / `-Prefix`、フレームワーク用の少数のヘッダー（`Next-*` と Next.js の `X-Nextjs-Request-Id` / `-Html-Request-Id`・`Hx-*`・`Turbo-*`・
  CSRF トークン）だけが Agent とプレビューのアプリに届き、前段のゲートウェイが足したもの（アクセストークン・
  グループ・OIDC のヘッダーなど）は捨てる。捨てたヘッダーの名前（値は出さない）をプロセスごとに 1 回ログに出し
  （`relay: dropped request header`）、アプリが必要とする名前は `AF_RELAY_EXTRA_HEADERS`（カンマ区切り、
  末尾 `*` で接頭辞）で足せる。
- **プレビュー中のアプリが受け取る cookie。** パス形式では何も渡さない。アプリの `Set-Cookie` はそこで捨てるので、
  届くものは Console か前段のゲートウェイの cookie である。プレビュー用ホストはアプリ自身の cookie を渡すので、
  ログイン cookie を名前で捨てる（`sensitiveBrowserCookie`）。CP 自身のもの、よくあるゲートウェイの既定の名前、
  `AF_PREVIEW_GATEWAY_COOKIES` が対象。別の名前を使い、cookie がプレビュー用ドメインにも届くゲートウェイでは設定が要る。
- **別のページのためには署名しない。** 署名の前に CP は `application/json`、送られていれば `Sec-Fetch-Site:
  same-origin`、送られていれば Console 自身のホストの `Origin` を求めるので、same-site のプレビューアプリが
  ブラウザーに署名付きのメンバー書き込みをさせることはできない。JSON を受ける署名ハンドラーはどれもこの検査
  （`memberOriginRequestCheck`）を自分で行い、`POST /api/session-handoff-offers`（先にプッシュする段）も
  含むので、この保証はグローバルな書き込みゲートやその除外に依存しない（multipart のアップロードのルートは別形で、`multipart/form-data` と、プリフライトを
  強いるカスタムヘッダー `X-AF-Console` を求め、`Sec-Fetch-Site` / `Origin` の検査は同じ）。パス形式のプレビューのアプリは Console の
  オリジンで動くのでこの検査の対象外で、制限は次の項目が担う。
- **パス形式のプレビュー（`/preview/{port}/…`）。** `AF_PREVIEW_DOMAIN` があると CP はこれを配らない。
  GET/HEAD をサブドメイン形式の持ち主専用の入口 `/preview-open-own` へ 302 で返し（他のメソッドは 405）、Workspace の
  内容が Console のオリジンで応答することはない（decisions/0062 決定 7、2026-11-07 の追記）。ドメインが
  無い構成では残り、`relayPreview` が応答を閉じ込める（`sandboxPathFormResponse`）：2 本目の
  `Content-Security-Policy: sandbox allow-scripts allow-forms allow-popups allow-downloads`（`allow-same-origin`
  なし。ページは opaque origin になり、メンバーの Cookie で CP API を読めない）を足し、`Set-Cookie`・
  `Service-Worker-Allowed`・`Clear-Site-Data` を落とす。`Origin` が Console のホストでない WebSocket
  アップグレードは、identity の解決や Workspace への副作用より前に 403 で断る（`gatePathForm`）。ターミナルと
  ブラウザーのソケットも、Agent へ接続した後ではなく先頭で同じ検査をする。sandbox 下のページは
  `Origin: null` を送るので、そのページ自身のソケットも断られる。
  **代償**：ページは自前の Cookie もストレージも持てず、module スクリプトや自オリジンへの `fetch` は
  資格情報なしのクロスオリジンになる。これらが要るアプリ（Vite、Next.js）はプレビュー用ドメインを使う。
  残る危険は `SECURITY.md` の「Known residual risks」。
- **閉じる側に倒れる**：鍵なしで起動した Workspace（古い起動、または `AF_MEMBER_ORIGIN_KEY_VERSION=0`）は
  これらのルートで 503。印がない、または `AGENT_TOKEN` / `X-AF-Relay` だけなら 403。
- **ローテーション**：Workspace は現在と次の鍵を持って起動するので、`AF_MEMBER_ORIGIN_KEY_VERSION` を 1 つ
  上げても直前の版で起動した Workspace はそのまま使える。再起動前に 2 回目を上げると使えない。
- **限界**：
  - **意図して署名していないメンバーの操作。** claude と muse のメモリ取り込みは、印なしで作者をメンバーと記録する
    （#2014）。AWS の使用前確認の承認（`POST /aws-confirm/{id}/approve`）も署名していない。止めるのは不注意や
    気づかない利用であり、突破しようとするセッションではない
    （[decisions/0126](../decisions/0126-aws-runs-in-the-mirror-and-confirm-before-use.ja.md) の決めたこと 6、
    `SECURITY.md` の「Known residual risks」）。
  - **印が守るのはルートで、ファイルではない。** セッションは Agent の uid が書けるファイルを何でも書けるので、
    ストアのファイルやほかの状態ファイルは対象外。`~/.config/agent-fleet/ui-prefs.json` がその一例で、
    これを書き込むルートの印はルートを守るだけであり、ファイルを直接書き換えるセッションは止められない。
    守るスイッチは Muse Code の contributor モード、メモリの統合、メモリの定期 lint、スキルキュレーターの 4 つ（`prefsNeedMark`）。
    印が防ぐのはセッションがルートを使うことで、ファイルへの書き込みではない。
  - 強さは CP のメンバー認証と同じ（`AUTH=dev` では何も足さない）。侵害された CP は対象外。

## 7.6 シークレット管理と封筒暗号

**原則: 秘密はユーザー領域に閉じ、CP はメンバーの資格情報の平文を保持・解釈しない。ログに秘密を
出さない。**

| シークレット | 保管 | 露出範囲 |
|-------------|------|----------|
| git 資格情報とプロバイダのキー（GitHub・Bitbucket・Jira・opencode のプロバイダなど） | Workspace home の**暗号化ストア** `~/.config/agent-fleet/secrets.enc`（AES-256-GCM・0600） | 当該ユーザーのみ。git は資格情報ヘルパ（`workspace-agent cred`）が都度復号して stdout に出したものを読み、他のキーは必要なプロセスへ注入する。**平文ファイルを作らない** |
| メンバーの MCP サーバーの秘密（ヘッダと環境変数の値） | 暗号化ストア、**および各エージェント CLI 自身の設定ファイルへ平文（0600）で home 内に**（`workspace/agent/internal/mcpreg/materialize*.go`。CLI が読む必要があるため） | 当該ユーザーのみ。これらの設定ファイルは home のバックアップとスナップショットに入り、Workspace の DEK を捨てても消えない。MCP の秘密の保管は #1056 |
| エージェント自身の資格情報ファイル | エージェントの設定ディレクトリ（home 外・ブラウザの範囲外、§7.2） | 当該ユーザーのみ |
| システム秘密——ログインの client secret・マスター鍵（`AF_MASTER_KEY`）・cookie secret | git 管理外の env ファイル。AWS では `/af-cp/` 配下の SSM SecureString（DB パスワードは RDS 管理の secret） | CP のみ。**マスター鍵はデータ領域の外で保管し、バックアップに含めない**＝失えば crypto-shred |
| テナントの秘密——テナント IdP や git OAuth アプリの client secret、MCP サーバーの資格情報 | DB（テナント鍵で封印） | CP のみ。UI へは返さない |
| GitHub でサインイン中の人の access token | **プロセス内メモリのみ** | CP のみ。再起動で消え、その人は再ログインを求められる |
| PAT | DB に SHA-256 ハッシュのみ | 平文は発行時 1 回だけ表示 |

テナントの MCP サーバーのヘッダー値は、入力した宛先に結び付く。保存済みサーバーの URL が別のホストまたは
ポートに変わるとき、または https から平文 http に下がるとき、マスクされた（`***`）値は保存行から補われず `mcp_header_secret_reenter` で拒否する
（Console はフォーム上でその行を空にする）。編集の監査行には変更前後の URL を残す。client secret は
同様に issuer と client id に結び付く。

⚠️ **`AF_MASTER_KEY` が無いと保管庫は平文になる。** マスター鍵が無ければ DEK も無く、agent は同じ
保管庫を暗号化せずに `secrets.json` として書く。`AUTH=dev` ではそれが意図どおり。それ以外の `AUTH` では
CP は起動するが、起動時に `WARNING` をログに出し、super_admin の `GET /api/admin/tenants` の
`deployment_warnings` に `plaintext_secrets` を載せる。Console はデプロイメントの設定でこれを帯で表示する
（`master_key_guard.go`）。拒否でなく警告にしたのは、鍵なしで動いている既存の配備を更新で止めないため。
後から鍵を設定しても透過ではない。動いているワークスペースは起動時の環境のままなので、停止して起動し直す
まで `AF_SECRET_KEY` を持たない（動作中のコンテナへの `Start` は状態を確かめるだけ）。起動し直した後の
agent は `secrets.enc` を読み、`secrets.json` を移行しないので、メンバーは保存していた認証情報を
つなぎ直すことになる。古い `secrets.json` は消すまで各ホームとすべての
バックアップに残るので、その認証情報は漏れたものとして扱い、ローテーションする。

**封筒暗号 + custodian 抽象**（[decisions/0005](../decisions/0005-envelope-custodian.ja.md)）:

- Workspace ごとの DEK をテナントごとの KEK で wrap して保存（`wrapped_dek`）。CP が Workspace
  起動時に unwrap して `AF_SECRET_KEY` として注入する。**Agent は暗号方式に無関心。**
- custodian は interface（`KeyCustodian`）。既定（`localCustodian`）は KEK をマスター鍵から
  導出する。`kmsCustodian`（`AF_KEY_CUSTODIAN=kms`、AWS）は値ごとに KMS の新しいデータ鍵で封じ、
  暗号化コンテキストで key ref に結び付け、KMS が失敗すれば失敗する（フェイルクローズ）。同じ custodian が
  上のテナントの秘密と、セッションの引き継ぎ・共有のペイロードも封印する。KMS へ切り替える前に封じた値は
  形式で見分けて local の custodian が開き、KMS の失敗で振り分けることは無い。`af-cp rewrap-keys` が
  それを一度に KMS で封じ直す（2026-10-10 追記、[operate/keys/kms](../../guide/operate/keys/kms.ja.md#切り替える前に保存された値を暗号化し直す)）。
- ⚠️ **正直な限界**: local の custodian では KEK がマスター鍵由来で、実効強度は単一のマスター鍵と同等。
  KMS では鍵の無効化で切り替え後に封じたものが shred されるが、ワークスペースの DEK 自体は今もマスター鍵と
  ユーザーキーから導出する（封筒保存より前に書かれたストアを開けるため）ので、メンバーの資格情報ストアは
  それでは shred されない。`AF_WORKSPACE_DEK=random` ではホームが KMS で封じた専用の鍵を持ち、それに移ったストアは
  master 由来の鍵では開けなくなる。KMS 鍵を無効化すると CP はその鍵を開けなくなるが、ワークスペースとランタイムに
  すでに渡した写しでは今も開けるので、shred にはそれらの除去も要る（🚧: 自動でするものは無く、まだ起動していないホームは
  導いた鍵のまま）。ホームは Agent の報告で確認され、その後は導いた鍵を受け取らない。
  Vault は 📋（[decisions/0005](../decisions/0005-envelope-custodian.ja.md) の 2026-10-04・2026-10-10 追記）。

### 7.6.1 master 鍵から導く鍵

方針: master 鍵から導く**新しい**鍵は、専用のラベル（`af-<用途>/v<N>`）を `info` にした HKDF-SHA256（RFC 5869）で master から導き、同じ変更でこの一覧に加えます。鍵を用途をまたいで使い回さず、master のダイジェストそのものを鍵にしません。下の HMAC による導出は方針より前からあるもので、変えると守っているものが無効になるため、そのままにします。`AF_COOKIE_SECRET` は別の秘密で、用途ごとの cookie 鍵は `oauth.go`（`cookiePurpose`）にあります。

| ラベル | 用途 |
|---|---|
| `af-kek:<keyRef>` | per-tenant KEK of the local custodian (`custodian.go`) |
| `<userKey>` (no label) | legacy per-member DEK (`dek.go`, `legacyDEK`) |
| `af-token-signing-root/v<N>` | token signing root at `AF_TOKEN_SIGN_VERSION` >= 1 (`bridge_epoch.go`); the master itself at version 0 |
| `af-git-token-sign/v1` | git HTTP token (`git_http.go`) |
| `af-git-oauth-token-sign/v1` | Git OAuth bridge token (`git_oauth_bridge.go`) |
| `af-memo-token-sign/v1` | memo token (`internal/memosrv/bridge.go`) |
| `af-schedule-token-sign/v1` | schedule token (`internal/schedsrv/bridge.go`) |
| `af-mcp-token-sign/v1` | MCP token (`internal/mcpsrv/mcp_server_bridge.go`) |
| `af-docs-token-sign/v1` | docs token (`docs_bridge.go`) |
| `af-engine-token-sign/v1` | engine token (`engine_token.go`) |
| `af-aws-profiles-token-sign/v1` | AWS profiles token (`aws_profiles_bridge.go`) |
| `af-gcp-profiles-token-sign/v1` | GCP profiles token (`gcp_profiles_bridge.go`) |
| `af-branch-rules-token-sign/v1` | branch rules token (`tenant_branch_rules.go`) |
| `af-member-origin-sign/v<N>` | member-origin Ed25519 seed (`member_origin.go`) |

## 7.7 監査

- 器は監査ログ（`audit_log`・[06](06-data.ja.md)）。actor の種類は user / admin / mcp / system、
  それに Claude 自身のツール呼び出しを転写から取り込むオプトイン（`AF_CLAUDE_AUDIT_INTERVAL`・
  既定オフ）の `claude`。
  `Bash` 呼び出しの対象はプログラム名（`go test` のような素直なサブコマンドまで）だけで、引数は
  記録しない（コマンドラインには資格情報が載るため）。`AF_CLAUDE_AUDIT_BASH_FULL=1` を設定すると
  コマンドの 1 行目を記録するが、秘密らしい値（`NAME=value`、`Authorization` / `Bearer`、
  `--token` / `--password` 系のフラグ、URL 内のパスワード、既知のトークン接頭辞）は `***` に
  置き換える。マスクはベストエフォートなので、全行が要らないならオフのままにする。
- **記録するのは変更・破壊操作だけ**で、読み取りの例外が 1 つ: メンバーのメモリを環境の外へ
  持ち出す唯一の経路 `GET /api/agents/memory/export`（対象は形式）。**ターミナルの生ストリームは
  保存しない**（秘密が混ざる）。proxy 層は対象を URL から取るが、`PUT /api/fs/file` だけは検証済みの
  JSON 本文の path を対象にする。**ファイルの内容は記録しない**。
- 書き込み点: CP の proxy 層、admin / テナントの API、MCP の書き込みツール（トークンの id を
  記録し、**役割は呼び出し時に live で解決**）。
- **取り消せない管理操作は依頼を先に記録する**（`store.BeginIrreversible`）: ホームのクリーン、
  ホームのバックアップ削除、ワークスペースの破棄、メンバーシップの除外と削除、テナントの削除、
  メンバーシップの役割変更（`membership.role`・detail は `from=<旧> to=<新>`）、
  プールのスロット終了、エンジンのモデルの purge、テナントのサインイン方法（IdP）の削除、
  内蔵 git のリポジトリの削除と改名は、実行前に `<action>.requested` を書き、
  **書けなければ `503 audit_unavailable` で断る**。終わったら `<action>` に結果と応答したステータスを
  書く。結果の書き込みの失敗はログに出して返さない（操作は済んでおり、依頼の行が誰の依頼かを残す）。
  それ以外の監査の書き込みは、これまでどおり事後のベストエフォート。
- 事後に記録する管理操作には `tenant.create`・`member.limits`・`tenant.slot_class`・`workspace.stop`
  がある。PAT の失効は、トークンのメンバーシップのテナント（`pat.create` と同じテナント）の下に
  `pat.revoke` として記録し、そのテナントの管理者に見える。identity がサインインできなくなったときの
  自動失効は、失効した PAT（`pat.revoke`）と MCP OAuth の grant（`mcp.oauth.grant`）を 1 件ずつ、
  actor の種類 `system`・理由を detail にして、失効と同じトランザクションで書く。
  `TestAdminWriteRoutesAreClassified` はルート登録を構文木から読み、ハンドラがその action を持つ監査呼び出しに
  到達しない admin の書き込みルートを（コメント付きの除外がない限り）落とす。
- 読み取り: `GET /api/admin/audit` と Console。テナントと役割で絞る。

## 7.8 egress 統制 🚧

実装済み:

- **forward proxy**。同じバイナリのサブコマンド（`egress-proxy`・`AF_EGRESS_LISTEN` 既定 `:3128`）。
  CONNECT / HTTP 要求のホスト名で判定し、**TLS は復号しない**。内部宛先は log-only を含む
  どのモードでも拒否する。検査は dial 自体に掛けた `net.Dialer.Control` フックで行い（CONNECT 経路と、
  平文 HTTP 用の専用 transport が共用する）、名前を別に引き直した結果ではなく実際に接続する
  アドレスを判定する。拒否するのは loopback（proxy ホスト自身）・link-local（クラウドの
  メタデータのアドレスを含む）・未指定アドレスで、IPv4-mapped IPv6 アドレスは対応する IPv4
  アドレスとして判定する（`egressallow.ProxyAddrRefused`）。private（RFC 1918・ユニークローカル）は
  意図的に拒否しない：Workspace は proxy 経由で社内 Git・MCP・クラスタ内サービスへ届く。AWS gateway
  relay とテナント定義 OIDC の issuer（§7.3.1）はより広い範囲（`egressallow.AddrRefused`：private・
  共有アドレス空間などの非公開レンジ）を拒否する。
- イベントは CP へ（`POST /internal/egress`・`AF_EGRESS_TOKEN`）送って日次集計（`egress_daily`）、
  ポリシーは `GET /internal/egress/policy` で配る。
  報告は at-least-once：proxy は 10 秒ごとに送信し（タイムアウト 10 秒・固定間隔・バックオフ
  なし）、CP が 2xx を返すまでバッチを保持し、CP の 1 MiB 上限に収まるチャンクに分けて送る。
  タイムアウト後の再送や途中まで記録されたバッチでは行が二重に数えられるため、件数は概数。
  CP に届かない間 proxy が保持するのは host/verdict 最大 5000 件で、超過分は `dropped` として
  報告され `egress.dropped` で監査される。保持中の件数はメモリ上のみで、proxy 再起動で失われる。
- **allowlist は版管理**（`egress_allowlist`: active / proposed / retired）+ デプロイ全体のモード
  （`egress_mode`）。**AI は提案のみ・人間が承認**（自動適用しない）。配る policy
  （`GET /internal/egress/policy`）には、この表と別に CP 自身のホスト（`PUBLIC_BASE_URL` と
  `AF_CP_INTERNAL_URL` のもの、`egresssrv.CPHosts`）が完全一致のホストとして必ず入る。Workspace は
  公開 base に egress の経路を通って届く（AWS の gateway では `NO_PROXY` に関係なく 443 が横取り
  される）ので、allowlist の編集で CP から切り離されてはならない（#2742）。Admin の一覧では組み込みと表示する。
  エントリはホスト全体（どのポート・パスも）で、gateway のポートと内部アドレスの拒否は解除しない。ホストが完全一致の
  1 つの名前でない URL と IPv6 リテラル（#2754）は許可せず、起動時にログに出す。
- **enforce は proxy で遮断する**: allowlist の外は 403。
- `AF_EGRESS_PROXY_ADDR` がどのターゲットでも全 Workspace に proxy の変数（`http_proxy`・
  `https_proxy`・`no_proxy`、と大文字の同名変数）を注入する。`docker`・`native`・Kubernetes は
  配備全体の env をそのまま渡し、`ecs` と `ecs-ec2` はこれらの変数（`AF_EGRESS_PROXY_ADDR` から生成したものだけで、同名の `WS_ENV` の項目は取らない）だけを取る
  （`WS_ENV` は資格情報を含みうるうえ、タスク定義の平文 env は読めてしまうため、意図して渡さない）。
  `AF_CP_INTERNAL_URL` があれば、そのホストを docker・Kubernetes・ecs・ecs-ec2 で `NO_PROXY` に加え、
  ecs / ecs-ec2 は proxy がリンクローカル宛を拒否するため、タスク／インスタンスのメタデータ
  アドレス（`169.254.170.2`・`169.254.169.254`）も加える。起動ごとの同名の変数は、配備全体の値に優先する。

**柵があるのは AWS だけで、選択制である。** `00-network` の `EgressRoute=gateway`
（[ADR 0122](../decisions/0122-egress-gateway.ja.md)）では、Workspace のルートテーブルの既定ルートが
egress gateway（Squid と、Squid の見えない部分を受け持つ nftables）へ向く。インターネット宛の TCP 80 と
443 は Squid を通るので、Workspace にインターネットへの他の出口は無く、**enforce が Workspace を縛る**。
プレビューで、確認はテスト用のデプロイだけである。制約も設計のうち: enforce は HTTP の Host か TLS の
SNI で判定するので、許可された名前なら 443 番のどの公開アドレスにも届く。VPC のリゾルバへの DNS は
記録されずに通る。それ以外のインターネット宛の通信は、SSH の git や他のリゾルバへの直接の DNS も含めて
落とす。VPC 内の通信（CP、2049 番の EFS）はセキュリティグループに従い、gateway を通らない。
Workspace は NAT gateway ではなく gateway 自身のアドレスから出る
（ガイドの [外向きの通信をゲートウェイで制御する](../../guide/operate/aws-ecs/egress-gateway.ja.md)）。

それ以外では柵が無い: `docker` に内部専用の network は無く、`native` はホストのネットワークを
共有し、Kubernetes の NetworkPolicy はインターネットを通し、AWS の既定の `EgressRoute=nat-gateway`
では Workspace はそのまま NAT gateway へ出る。proxy の変数を無視するプロセスはそのまま外へ出るので、**そこでは enforce は Workspace を縛らない**。
段階運用が設計の核なのは変わらない——log-only で実測し、測ったものから allowlist を固め、それから
enforce へ切り替える。

## 7.9 リスクと残課題

1. **承認確認スキップの既定運用** — Workspace の境界が唯一の砦なので §7.2 を厳格に。利用者は
   オフにできる（[decisions/0056](../decisions/0056-tool-permission-choice.ja.md)）が、隔離の代わり
   にはならない（§7.1）。
2. **CP/ホスト侵害 = デプロイ内一括崩壊**（§7.1）。会社間非波及が緩和（AWS ではアカウントを分けた場合だけ）。CP の AWS ロールには
   まだ絞る余地がある（[#1182](https://github.com/k-k1/agent-fleet/issues/1182)）。
3. **長期保持するエージェント資格情報の失効・ローテーション** — 枠組みはあるが、真の失効は
   ワークスペースの DEK をランダムにするまで待ち（§7.6）。
4. **サプライチェーン** — Workspace イメージ同梱ツールの出所管理・定期更新（[04](04-agent.ja.md)）。
5. **egress の enforce が Workspace を縛るのは AWS の `EgressRoute=gateway`（プレビュー）だけ** —
   それ以外では proxy は遮断するが、Workspace を proxy に通す柵が無い（§7.8・[#1181](https://github.com/k-k1/agent-fleet/issues/1181)）。
6. 対外的な脅威モデル・脆弱性報告窓口は [SECURITY.md](../../SECURITY.md)（英語）。

## 7.10 セキュリティ診断

セキュリティ診断の出発点になる地図。見る場所を示すもので、見つかったものは書かない。

**歩く信頼境界**

- ブラウザ → CP: §7.3、§7.3.1、§7.3.2。
- セッションゲートの対象外にしている CP のルート（§7.3）: 公開が意図されたもの（ログイン、
  ヘルスチェック、公開アセット）は例外。それ以外の対象外ルートは、用途に合う認証を持つこと。
- CP → Agent と、その逆: §7.5、§7.5.1。
- Workspace 内で動くコード → Agent と CP: §7.1、§7.4、§7.5（Agent トークンは同じ Workspace
  内のコードに対する防御にならない）。
- Workspace ↔ Workspace、テナント ↔ テナント: §7.2。エンジンの境界は §7.2.1。
- プレビュー ↔ Console: §7.5.1（同一オリジンの path 形式プレビュー）、§7.2。
- CP → クラウド: §7.1、§7.6。

**攻撃者の立場**

1. 未認証。
2. 別テナントのメンバー。
3. 同じテナントの一般メンバー。
4. Workspace 内で動くコード（プロンプトインジェクション、悪意ある依存）。利用者自身の秘密を
   読めるのは既知の性質（§7.1）なので、見るのはその先、つまり他のメンバー、CP、配備に届くか。
5. 外部サービス: IdP、git ホスト、MCP サーバー、Webhook の送り手。

**レーン**

次はそれぞれ 1 本ずつ:

- CP の認可
- ログインと連携
- Agent と CP ↔ Agent
- シンク（SQL、コマンド、パス、URL）
- 秘密・暗号・ログ
- Console
- 依存（`govulncheck`、`npm audit`）

配備先ごとに 1 本足し、その配備先の実行時コードと IaC を一緒に読む。最後にレーンをまたぐ
「連鎖」の確認を置き、重大度の低い指摘の組み合わせと、各レーンが前提にした境界を突き合わせる。

**既知の残存リスク**は新規の指摘として再報告しないが、それぞれコードと照らして確かめる。
コードが文書より弱ければ、それは指摘になる。出所は [SECURITY.md](../../SECURITY.md)
（"Known residual risks"、英語）、§7.1、§7.2、§7.5、§7.9。

**記録。** 2026-11: 静的診断、範囲は全コンポーネント、配備先は `ecs-ec2` を重点的に確認。
フォローアップ: #3445〜#3453。
