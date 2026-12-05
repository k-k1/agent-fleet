---
audience: "AWS の ECS デプロイメントの送信元 IP アドレスを、取引先のファイアウォールや SaaS の許可リストに登録してもらうデプロイメント管理者"
source_of_truth: "`deploy/aws/ecs/cfn/00-network.yaml`（`NatEip`）と `deploy/aws/ecs/capture-env.sh`"
---

# 外向きの IP アドレスを固定する

[English](egress-ip.md) | 日本語

ECS デプロイメントの送信元 IP アドレスを確認し、再構築時に同じアドレスを再利用します。
社内ファイアウォールや SaaS の管理者に、このアドレスの許可リストへの登録を依頼します。

## Elastic IP の割り当て

デフォルトの NAT 経路では、NAT ゲートウェイの Elastic IP を許可リストの管理者に登録してもらいます。再構築前に取得済みの設定に `NatEipAllocationId` があることを確認すると、許可リストに登録済みの IP アドレスを再利用できます。稼働中のスタックでは、このパラメータを指定せずに IP アドレスを保持し、NAT ゲートウェイの置換を防ぎます。

## Elastic IP アドレスを確認する

デフォルトの `EgressRoute=nat-gateway` では、デプロイメントは**ちょうど 1 つのアドレス**から外へ出ます。`00-network` の NAT ゲートウェイに付いた Elastic IP です。

- ワークスペースの Git 通信、モデル API の呼び出し、パッケージ取得、および Control Plane 自身の通信は、すべてこのアドレスを通ります。
- スロットと Control Plane のタスクは、パブリック IPv4 のないプライベートサブネットにあります。スロットの起動テンプレートも、パブリック IPv4 を付けません。
- VPC エンドポイントは、プライベートのルートテーブルの S3 ゲートウェイエンドポイントだけです。これはパブリック IP アドレスを使用せずに Amazon S3 へ接続できます。
- `EgressRoute=gateway` では、ワークスペースはゲートウェイのアドレスから出ます。両方を登録してもらいます（[外向きの通信をゲートウェイで制御する](egress-gateway.ja.md#アドレスを-2-つ登録する)）。

```bash
alloc=$(aws cloudformation describe-stacks --stack-name af-ecs-network \
  --query "Stacks[0].Outputs[?OutputKey=='NatEipAllocationId'].OutputValue" --output text)
aws ec2 describe-addresses --allocation-ids "$alloc" --query "Addresses[0].PublicIp" --output text
```

> [!WARNING]
> `describe-addresses` は ALB のアドレス（`ServiceManaged: alb`）も表示します。これは受信用で AWS のものであり、変わらない保証もありません。許可リストに載せないでください。受信は FQDN で受けます。

## 作り直してもアドレスを保つ

`NatEip` には `DeletionPolicy: Retain` と `UpdateReplacePolicy: Retain` が付いています。スタックの操作でアドレスが解放されることはなく、`teardown.sh` も `--release-nat-eip` を付けるか、質問に `n` と答えない限り残します（解放を選んでも、解放するのは `00-network` が割り当てたアドレスだけ）。次の構築では、その割り当て ID を渡します。

この ID は `capture-env.sh` が引き継ぎます。

- スタックが自分で EIP を作ったとき、`NatEipAllocationId` は空のパラメータで、本当の ID はスタックの出力にしかありません。
- `capture-env.sh` は、**取得した値が空のパラメータと同じ名前の出力があれば、その値を使います**。
- そのため ID はほかのパラメータと同じように取得した状態に入り、次の構築で渡されます。
- `install-ecs.sh` も、アドレスがまだ割り当てられていて何にも付いていなければ渡します（[CloudShell で記録から再構築する](lifecycle.ja.md#cloudshell-で記録から再構築する)）。
- 撤去はアドレスを残すのがデフォルトで、そのことを取得した状態に記録します。意図して解放するときは `teardown.sh --release-nat-eip` を使います。取得した状態はそのアドレスを指さなくなり、再構築では新しいアドレスになります。

### 古い取得結果から構築する前に確かめる

この規則より前に取った取得結果には `NatEipAllocationId` の行がありません。そのまま構築すると、2 つめの EIP が作られます。

- パラメータが空なので EIP がもう一度作られ、保持していたアドレスは使われないまま残ります。
- 取引先が登録したアドレスが、知らないうちに変わります。
- 使われない EIP は 1 つあたり月 $3.6 ほどかかります。

構築する前に、取得した状態を見ます。

```bash
grep '^NatEipAllocationId=' ~/.config/agent-fleet/deploy/<p>.<r>/params/00-network
```

行がないか空のときは、デプロイメントの状態で対処が変わります。

| デプロイメント | 対処 |
|---|---|
| まだ動いている | 取得し直す（`capture-env.sh --force`）か、出力を読んで行を手で書く |
| すでに撤去した | 保持されたアドレスはアカウントに残っている。新しく割り当てさせず、タグで探して渡す |

出力を読んで手で書くとき:

```bash
aws cloudformation describe-stacks --stack-name af-ecs-network \
  --query "Stacks[0].Outputs[?OutputKey=='NatEipAllocationId'].OutputValue" --output text
# -> NatEipAllocationId=eipalloc-... を ~/.config/agent-fleet/deploy/<p>.<r>/params/00-network に書く
```

撤去したあとにタグで探すとき:

```bash
aws ec2 describe-addresses --output text --query \
  "Addresses[].[AllocationId,PublicIp,AssociationId,Tags[?Key=='Name']|[0].Value]"
# 名前が af-<stack>-nat-eip で association id のない行が、保持されたアドレス
```

見つけた ID を、新しく構築するときに渡します。

```bash
aws cloudformation deploy --stack-name af-ecs-network --template-file cfn/00-network.yaml \
  --capabilities CAPABILITY_IAM --parameter-overrides NatEipAllocationId=eipalloc-...
```

## 稼働中のスタックにはパラメータを渡さない

> [!CAUTION]
> **動いているデプロイメントに `NatEipAllocationId` を設定しないでください。** スタックがすでに作ったアドレスと同じ値でもだめです。

- CloudFormation は、`AllocationId` の出どころが `!GetAtt NatEip.AllocationId` からパラメータに変わったと見て、**NAT ゲートウェイ**の置き換え（`ReplaceAndDelete`）を計画します。
- 同じ割り当てが古い NAT ゲートウェイに付いたままなので、外への通信が止まり、作成も成功しません。稼働中のデプロイメントで、変更セットを実行せずに確かめた結果です。
- このパラメータは、**新しく構築する**ときのためのものです。動いているスタックでは、保持だけでアドレスは守られます。

## NAT ゲートウェイの可用性

`00-network` は、費用を抑えるため、NAT ゲートウェイを最初の AZ に 1 つだけ置きます。

- その AZ が落ちると、2 つめの AZ のワークスペースも含め、**すべて**のワークスペースが外へ出られなくなります。
- AZ ごとに NAT を置けば直りますが、デプロイメントは**2 つ**のアドレスから出るようになります。
- 許可リストに登録してもらう前に決めておきます。付いていない EIP は月 $3.6 ほどなので、2 つめを先に割り当てて両方を登録しておくのが、安く選択肢を残す方法です。

## 関連

- [外向きの通信をゲートウェイで制御する](egress-gateway.ja.md)
- [スクリプトで構築、一時停止、撤去する](lifecycle.ja.md)：`capture-env.sh` と `standup.sh`
- [撤去する](teardown.ja.md)：撤去しても残るもの
