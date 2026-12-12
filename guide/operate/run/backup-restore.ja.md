---
audience: "デプロイメントのデータを守り、壊れたときに戻す人"
source_of_truth: "`deploy/compose/backup.sh` と `restore.sh`（食い違ったらスクリプトが正）"
---

# バックアップして復元する

[English](backup-restore.md) | 日本語

Docker Compose デプロイメントの `DATA_DIR` 全体を、定期的にタイムスタンプ付きの `tar.gz` に保存します。データを失った場合は、元のホストや別のホストに復元できます。

## バックアップの対象

| 含まれるデータ | 対象外 |
|---|---|
| `control-plane.db`（テナント、メンバー、ポート、トークン） | `shared/jvm`（取り直せる大きな JDK） |
| 各メンバーのホームディレクトリ（Git ワークツリー、ドットファイル、暗号化された `secrets.enc`） | **`AF_MASTER_KEY`**（`.env` に保存されたキー） |
| 各メンバーの `claude-config`（**平文の Claude のログイン状態**） | |
| Caddy の証明書（復元時に Let's Encrypt のレート制限に当たらないように） | |

これだけあれば、別のホストに復元できます。

> [!WARNING]
> **キーとデータをそれぞれバックアップし、キーはデータとは別のシークレットストアに保管してください。**
>
> - アーカイブには Claude のログイン情報が平文で含まれます。保管先へのアクセスを必要な人に限定し、アーカイブを暗号化してください。
> - アーカイブには、テナントが登録したサインイン方法の client secret も、このキーで暗号化された状態で入ります。キーをデータの隣に置くと、暗号化の意味がなくなります。
> - `AF_MASTER_KEY` をなくすと、過去のアーカイブはすべて復号できなくなります。
> - `AF_MASTER_KEY` を空のままにすると、メンバーの認証情報はホームディレクトリに暗号化されずに保存され、アーカイブにもそのまま入ります。`AUTH=dev` のほかでは使わないでください（[デプロイメントのキーを管理する](../secure/deployment-keys.ja.md#キー未設定のデプロイメントにキーを追加する)）。

## バックアップを取る

`deploy/compose/backup.sh` を実行します。本番では cron で定期実行します。

```bash
deploy/compose/backup.sh              # -> deploy/compose/backups/agent-fleet-<ts>.tar.gz ができる
OUT_DIR=/mnt/backups KEEP=14 deploy/compose/backup.sh
```

| 指定 | 意味 |
|---|---|
| `OUT_DIR` | アーカイブを置く場所。別のボリュームやリモートを指定します。デフォルトは `deploy/compose/backups/` です。 |
| `KEEP` | 残す世代の数。デフォルトは 7 です。`0` を指定すると消しません。 |
| `--no-stop` | Control Plane を止めずに取ります。呼び出し側で書き込みが止まっていることを保証できるときだけ使います。 |

取ったあと、`KEEP` を超えた古い世代は自動で消えます。

### 外部リバースプロキシを使う場合

自前のプロキシを前に置く場合は `.env` で `COMPOSE_PROFILES=` を設定し、Caddy が稼働中なら停止します。`backup.sh` はそのまま動かせます（cron でも同じです）。`cp` を止めて起動し直し、停止済みの Caddy は起動しません。Control Plane が止まっているあいだ、プロキシは動き続け、エラーを返します。

停止のあとも Control Plane が動いているときは、`backup.sh` はアーカイブを書かずに 0 以外で終わります。そのときも起動し直そうとし、起動し直せなかったときも 0 以外で終わります。`--no-stop` を付けないかぎり、書き込み中のデータベースをアーカイブすることはありません。

### バックアップを検証する

1. `backup.sh` が終了コード 0 で終了し、`tar tzf <アーカイブ>` で収録ファイルを表示できることを確認します。
2. `curl -s https://<PUBLIC_DOMAIN>/healthz` が `ok` を返すことを確認します。`AUTH=proxy` の認証ゲートウェイが `/healthz` も保護する場合は、メンバーと同じ経路でサインインして Console を開きます。
3. 別のホストで[復元する](#復元する)手順を試し、アーカイブが利用できることを確認します。

`backup.sh` はサービスの再起動に失敗すると終了コード 0 以外で終了しますが、応答の確認までは行いません。`CP_ADDR` だけを確認しても Caddy の再起動失敗は検出できません。

### メンバーへの影響

- `backup.sh` はデフォルトで、SQLite を整合した状態で取るために、**`${DATA_DIR}` を tar にまとめるあいだ Control Plane と Caddy（稼働中か再起動待ちのとき）を止め**、終わると再開します。ホームが大きいほど、止まる時間は長くなります。
- **メンバーのワークスペース（`af-ws-*`）は止まりません。** compose の管理外なので、中のエージェントの作業は続きます。
- 止まっているあいだ、Console のサインイン、API の中継、Console を通る接続（ターミナル、プレビュー）は応答しません。開いていたターミナルは切れ、つなぎ直しになります。

## 復元する

クリーンなホスト、またはデータを失ったあとのホストで行います。

1. `.env` を用意し、**バックアップ元と同じ `AF_MASTER_KEY`** をシークレットストアから戻します。同梱の Caddy で TLS を終端する場合は `COMPOSE_PROFILES=caddy`、外部プロキシを使う場合は `COMPOSE_PROFILES=` にします。
2. `deploy/compose/restore.sh <アーカイブ>` を実行します。
3. `docker compose up -d` で Control Plane と、有効にしたプロファイルのサービスを起動します。
4. メンバー（または管理者）が Console でワークスペースを「**起動**」します。

```bash
# 1) .env を作り直す。AF_MASTER_KEY は前と同じ値（パスワードマネージャーの控え）
# 2) アーカイブを戻す:
deploy/compose/restore.sh /mnt/backups/agent-fleet-<ts>.tar.gz
# 3) 起動する。コンテナを戻すには、各ワークスペースを Console で起動する
docker compose up -d
```

復元時は、次の要件と動作を確認してください。

| 項目 | 要件と動作 |
|---|---|
| `AF_MASTER_KEY` の一致 | 値が違うか空だと、メンバーの認証情報を復号できません。最初にシークレットストアからの復元を確かめます。 |
| `DATA_DIR` の**最後のディレクトリ名**の一致 | 親のパスは違ってかまいません（`/srv` → `/mnt` など）。Control Plane が起動時に付け替えます。最後の名前がアーカイブの最上位のディレクトリ名と一致しないと、`restore.sh` は復元を拒否します。 |
| ワークスペースコンテナの再作成 | compose の管理外なので、アーカイブには入りません。「起動」を押すと、Control Plane が復元した DB のポートとトークンでコンテナを作り直し、home の `secrets.enc` と `claude-config` から接続と Claude のログインが戻ります。 |

> [!TIP]
> 本番の復元に備え、`DATA_DIR` のディレクトリ名が一致することも含めて、事前に復元を確認してください。

## ほかのデプロイ形態

| 形態 | バックアップと復元 |
|---|---|
| ECS（`ecs` / `ecs-ec2`） | [EFS をバックアップ・復元する](../aws-ecs/backup.ja.md) |
| Kubernetes | [バックアップ・復元する（Kubernetes）](../kubernetes/backup.ja.md) |

## 関連

- [アップグレードする](upgrade.ja.md)：アップグレード前のバックアップ
- [デプロイメントのキーを管理する](../secure/deployment-keys.ja.md)：`AF_MASTER_KEY` の紛失が意味すること
