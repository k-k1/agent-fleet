---
audience: "配備のデータを守り、壊れたときに戻す人"
source_of_truth: "`deploy/compose/backup.sh` と `restore.sh`（食い違ったらスクリプトが正）"
---

# バックアップして復元する

[English](backup-restore.md) | 日本語

Docker Compose の配備のデータを定期的にアーカイブにまとめ、別のホストやデータを失ったあとのホストに戻せるようにします。

## 全体像

| あなたがやること | 起きること |
|---|---|
| `backup.sh` を cron で定期実行する | `DATA_DIR` がまるごと日時付きの `tar.gz` になり、古い世代は消える |
| `AF_MASTER_KEY` をデータとは別のシークレットストアに置く | アーカイブだけ盗まれても、メンバーの認証情報は読めない |
| 復元するときは、同じキーを戻してから `restore.sh` を実行する | Control Plane が上がり、メンバーが「起動」を押すとワークスペースが戻る |

## アーカイブに入るもの

| 入るもの | 入らないもの |
|---|---|
| `control-plane.db`（テナント・メンバー・ポート・トークン） | `shared/jvm`（取り直せる大きな JDK） |
| 各メンバーのホームディレクトリ（作業ツリー・dotfiles・暗号化された `secrets.enc`） | **`AF_MASTER_KEY`**（`.env` にあり、わざと入れません） |
| 各メンバーの `claude-config`（**平文の Claude のログイン状態**） | |
| Caddy の証明書（復元時に Let's Encrypt のレート制限に当たらないように） | |

これだけあれば、別のホストに復元できます。

> [!WARNING]
> **キーとデータは別々に、両方ともバックアップしてください。**
>
> - アーカイブには Claude のログイン情報が平文で含まれます。保管先へのアクセスを必要な人に限定し、アーカイブを暗号化してください
> - アーカイブには、テナントが登録したサインイン方法の client secret も、このキーで暗号化された状態で入ります。キーをデータの隣に置くと、暗号化の意味がなくなります
> - `AF_MASTER_KEY` をなくすと、過去のアーカイブはすべて復号できなくなります
> - `AF_MASTER_KEY` を空のままにすると、メンバーの認証情報はホームディレクトリに暗号化されずに保存され、アーカイブにもそのまま入ります。`AUTH=dev` のほかでは使わないでください（[配備のキーを扱う](../secure/deployment-keys.ja.md#キーのない配備にキーを入れる)）

## バックアップを取る

`deploy/compose/backup.sh` を実行します。本番では cron で定期実行します。

```bash
deploy/compose/backup.sh              # -> deploy/compose/backups/agent-fleet-<ts>.tar.gz ができる
OUT_DIR=/mnt/backups KEEP=14 deploy/compose/backup.sh
```

| 指定 | 意味 |
|---|---|
| `OUT_DIR` | アーカイブを置く場所。別のボリュームやリモートを指定します。既定は `deploy/compose/backups/` です |
| `KEEP` | 残す世代の数。既定は 7 です。`0` を指定すると消しません |
| `--no-stop` | Control Plane を止めずに取ります。呼び出し側で書き込みが止まっていることを保証できるときだけ使います |

取ったあと、`KEEP` を超えた古い世代は自動で消えます。

### 自前のプロキシを前に置いているとき

自前のプロキシを前に置くと、compose から `caddy` サービスを外すため、`backup.sh` は Control Plane を止められません。データベースに書き込んでいる最中のアーカイブになってしまうので、cron でも自分で止めます。

```bash
#!/bin/bash
cd /path/to/deploy/compose || exit 1     # the directory holding docker-compose.yml and .env
rc=0
if docker compose stop cp; then ./backup.sh --no-stop || rc=$?; else rc=1; fi
docker compose start cp || rc=1
exit $rc
```

スクリプトとして保存し、cron からはそれを動かします。止められなかったときはアーカイブを取らず、Control Plane はいつも起動し直し、どこかで失敗したら 0 以外で終わります。

### バックアップを確かめる

- `backup.sh` の終了ステータスが 0 で、`tar tzf <アーカイブ>` でファイルが一覧できること
- そのあとメンバーが Console に届くこと（`curl -s https://<PUBLIC_DOMAIN>/healthz` が `ok` を返す）。`backup.sh` は起動し直しの失敗を知らせず、`CP_ADDR` だけを確かめても、戻らなかった Caddy には気づけません。`/healthz` まで認証を求める認証ゲートウェイ（`AUTH=proxy`）の後ろなら、メンバーと同じ経路でサインインし、Console が開くことを確かめます
- 戻せるかどうかは、戻してみないとわかりません。別のホストで復元を試します（[復元する](#復元する)）

### メンバーへの影響

- `backup.sh` は既定で、SQLite を整合した状態で取るために、**`${DATA_DIR}` を tar にまとめるあいだ Control Plane と Caddy を止め**、終わると再開します。ホームが大きいほど、止まる時間は長くなります
- **メンバーのワークスペース（`af-ws-*`）は止まりません。** compose の管理外なので、中のエージェントの作業は続きます
- 止まっているあいだ、Console のサインイン、API の中継、Console を通る接続（ターミナル、プレビュー）は応答しません。開いていたターミナルは切れ、つなぎ直しになります

## 復元する

クリーンなホスト、またはデータを失ったあとのホストで行います。

1. `.env` を用意し、**バックアップ元と同じ `AF_MASTER_KEY`** をシークレットストアから戻します
2. `deploy/compose/restore.sh <アーカイブ>` を実行します
3. `docker compose up -d` で Control Plane と Caddy を上げます
4. メンバー（または管理者）が Console でワークスペースを「**起動**」します

```bash
# 1) .env を作り直す。AF_MASTER_KEY は前と同じ値（パスワードマネージャーの控え）
# 2) アーカイブを戻す:
deploy/compose/restore.sh /mnt/backups/agent-fleet-<ts>.tar.gz
# 3) 起動する。コンテナを戻すには、各ワークスペースを Console で起動する
docker compose up -d
```

気をつけることは 3 つです。

| 注意 | 理由 |
|---|---|
| `AF_MASTER_KEY` は元と同じ値にする | 値が違うか空だと、メンバーの認証情報を復号できません。最初にシークレットストアからの復元を確かめます |
| `DATA_DIR` の**最後のディレクトリ名**を元と同じにする | 親のパスは違ってかまいません（`/srv` → `/mnt` など）。Control Plane が起動時に付け替えます。最後の名前がアーカイブの最上位のディレクトリ名と一致しないと、`restore.sh` は復元を拒否します |
| 復元した直後はワークスペースのコンテナがない | compose の管理外なので、アーカイブには入りません。「起動」を押すと、Control Plane が復元した DB のポートとトークンでコンテナを作り直し、home の `secrets.enc` と `claude-config` から接続と Claude のログインが戻ります |

> [!TIP]
> 復元の手順は、本番で必要になる前に一度試してください。`DATA_DIR` の名前の制約に当たるのは、たいていそのときです。

## ほかの形態

| 形態 | バックアップと復元 |
|---|---|
| ECS（`ecs` / `ecs-ec2`） | [EFS をバックアップ・復元する](../aws-ecs/backup.ja.md) |
| Kubernetes | [バックアップ・復元する（Kubernetes）](../kubernetes/backup.ja.md) |

## 関連

- [アップグレードする](upgrade.ja.md)：アップグレードの前には必ずバックアップを取ります
- [配備のキーを扱う](../secure/deployment-keys.ja.md)：`AF_MASTER_KEY` の紛失が意味すること
