---
audience: "配備を新しいバージョンに上げる人"
source_of_truth: "`deploy/compose/update.sh`、`deploy/compose/docker-compose.yml`、ECS の手順書と `deploy/aws/ecs/update.sh`（食い違ったら手順書とスクリプトが正）"
---

# アップグレードする

[English](upgrade.md) | 日本語

配備を新しいバージョンに上げ、メンバーのワークスペースを新しいイメージへ移します。
コマンドは形態ごとの手順書にあります。ここでは、何が起きて何に気をつけるかをまとめます。

## 全体像

| あなたがやること | 起きること |
|---|---|
| 先に `backup.sh` でバックアップを取る | 戻る道ができる。ダウングレードはできないので、戻すときは復元します |
| バージョンを変えてイメージを取得し、Control Plane を起動し直す | スキーマの移行は Control Plane が起動時に自動で行う |
| ワークスペースの入れ替えをメンバーに任せる | 動いているワークスペースは古いイメージのまま。Console に「要再起動」が出る |

| 形態 | 手順書 |
|---|---|
| Docker Compose | 下の [Docker Compose で上げる](#docker-compose-で上げる) |
| ECS（`ecs` / `ecs-ec2`） | [アップグレードする（ECS）](../aws-ecs/upgrade.ja.md) |
| Kubernetes | [CP をアップグレードする](../kubernetes/upgrade.ja.md) |

## 上げる前に

- **必ずバックアップを取ってください。** 新しいバージョンで移行したスキーマは、古い Control Plane には読めません。うまくいかなかったときは、古いイメージに戻すのではなく、バックアップから復元します（[バックアップして復元する](backup-restore.ja.md)）
- 互換性のない変更がないか、リリースノートで確かめます
- スキーマの移行は Control Plane に組み込まれていて、起動時に自動で行われます。手で実行するものはありません

## Docker Compose で上げる

`docker-compose.yml` と同じディレクトリにある `update.sh` が 1 回で行います。

```bash
./update.sh                    # 最新のリリースへ
AF_VERSION=0.54.0 ./update.sh  # 版を指定して
./update.sh --dry-run          # やることだけを表示する。バックアップも変更もしない
```

| 手順 | することと止まる条件 |
|---|---|
| 1 | 上げ先の版を決め、**下げる向きは断ります**。戻すにはバックアップを復元します。動いている Control Plane が `.env` の `VERSION` と違う版のときも断ります |
| 2 | 上げ先のリリースのバンドルを取得し（`SHA256SUMS` で検証）、手元のファイルと比べます。**リリースが `docker-compose.yml`・`docker-compose.macos.yml`・`Caddyfile` を変えていた、または `.env.example` にキーが増えていたら止まります** |
| 3 | 新しい Control Plane・プロキシ・ワークスペースのイメージを取得し、新しい `.env` を元の隣に用意します。ここでの失敗では何も変わりません |
| 4 | `cp` と `caddy`（その配備にあるものだけ。プロファイルで有効にしたプロキシも含む）を止め、`backup.sh --no-stop` を実行します。**どちらかに失敗したときも、中断したときも止まり、サービスを起動し直します** |
| 5 | 新しい `.env`（`VERSION`、と下の条件で `WS_IMAGE`）を所定の場所に移し、`docker compose up -d` します |
| 6 | `/healthz` を待ち、Control Plane が新しいタグで動いているかを確かめ（違えば失敗にします）、動いているワークスペースを表示します |

- **`update.sh` ができる前のインストールで初めて使うとき：** それ以前のバンドルには `update.sh` が入っていません。最新のバンドルを `SHA256SUMS` と一緒に取得し、検証してから、スクリプトを取り出して実行します:

  ```bash
  V=<最新>; B=https://github.com/k-k1/agent-fleet-dist/releases/download/v$V
  curl -fsSLO "$B/agent-fleet-$V.tar.gz" && curl -fsSLO "$B/SHA256SUMS" \
    && grep " agent-fleet-$V.tar.gz\$" SHA256SUMS | sha256sum -c - \
    && tar xzf "agent-fleet-$V.tar.gz" --strip-components=1 "agent-fleet-$V/update.sh"
  # macOS: shasum -a 256 -c - in place of sha256sum -c -
  ```
- **`WS_IMAGE`** を書き換えるのは、今の版の標準のワークスペースイメージ（`<REGISTRY>/workspace:<今の版>`）のときだけです。独自の `WS_IMAGE` は触らず、その旨を表示します。メンバーに使わせたいイメージを指すように、取得やビルドも含めて自分で行います
- **バンドルが変わっていたとき**は、バックアップの前に止まり、差分（あなた自身の編集ではなく、リリースが変えた分）を表示し、新しいバンドルを `.update/` に残します。変更を手元のファイルに反映してから `AF_VERSION=<版> ./update.sh --bundle-reviewed` を実行します。すでに新しい状態に直してあるファイルと、リリースが変えていないファイルでは止まりません。今の版のバンドルを取得できないときは、あなたの編集とリリースの変更を区別できないので、差があるものをすべて表示し、`.env.example` の新しいキーはスクリプトの隣にある `.env.example` と比べて判断します
- ワークスペースは止めません。メンバーが再起動するまで古いイメージのままです（[ワークスペースを新しいイメージに移す](#ワークスペースを新しいイメージに移す)）
- `-f docker-compose.yml -f docker-compose.macos.yml` で起動した環境では、同じファイルで作り直します（`COMPOSE_FILE` を自分で設定していなければ）。そのファイルが 1 つでも無くなっていたら、何も変えずに止まります。Mac に入っている bash 3.2 で動き、`backup.sh` も同じです
- プロキシも Control Plane と一緒に止めて戻します。`--profile caddy` で起動したものも同じです
- `.env` は compose と同じ書き方で読みます。行頭の空白と `export` を受け付けますが、`=` の前後の空白はどの行でも受け付けません（`backup.sh` が bash で読み込むため）。複数行にまたがる引用値は断ります。`DATA_DIR` 自体がシンボリックリンクのときも断ります（`backup.sh` がリンクだけを保存し、データが入らないため）
- シェルの `DATA_DIR` が `.env` のものと違うとき、または Control Plane のデータが `.env` の `DATA_DIR` からマウントされていない（`WS_DATA` が別の場所を指している）ときは、何も変えずに止まります。`backup.sh` が動いているものと別のディレクトリを保存してしまうためです
- `.env` を 1 行ずつ書き換えるので、複数行にまたがる引用値のある `.env` は断ります。そのときは `VERSION` と `WS_IMAGE` を手で書き換えます
- 対象はリリースの配備だけです。`VERSION=dev`（ソースからのビルド）は断ります。チェックアウトを更新してビルドし直します
- `.env` を書き換えたあとで `docker compose up -d` が失敗したら、`update.sh` をもう一度実行します。Control Plane が `VERSION` の版で動いていないことを伝え、`docker compose up -d` を実行するよう案内します。取ったバックアップは失敗メッセージに出ます
- 新しいバンドルの `update.sh`・`backup.sh`・`restore.sh`・`load-images.sh` が手元と違うときは、最後にそう表示します。都合のよいときにバンドルから差し替えます
- 閉域網でバンドルをミラーするときは、`AF_VERSION` と一緒に `AF_DIST_URL_BASE` を指定します。置き方は `<base>/v<版>/agent-fleet-<版>.tar.gz` と `SHA256SUMS` です

### 手で行う

スクリプトを使えないときの同じ手順です。`.env` の `VERSION` を新しいタグに変え、イメージを取得（またはビルド）して `docker compose up -d` します。

```bash
./backup.sh
# .env を書き換える: VERSION=<新しいタグ>。WS_IMAGE も対応するワークスペースのタグにする
# （WS_IMAGE は VERSION とは別の変数で、VERSION からは決まらない）
docker compose pull            # またはビルドし直す: docker compose build
# ワークスペースのイメージは compose のサービスではないので、別に取得かビルドする:
docker pull <WS_IMAGE>         # またはビルドし直す: docker build -t <WS_IMAGE> ../../workspace
docker compose up -d
```

- イメージは GHCR（`ghcr.io/k-k1/agent-fleet/*`）から取得します。`REGISTRY` と `VERSION` で決まり、レジストリへのログインはいりません
- **ワークスペースのイメージは compose のサービスではありません。** `docker compose pull` では取得できないので、別に `docker pull` するか、ビルドし直します。`WS_IMAGE` は `VERSION` から作られない別の変数なので、合うバージョンを指すように変えます
- `docker compose up -d` は動いているワークスペースに触りません。Docker を再起動しても、作ったときの環境のままです。上げたあと（`AF_WS_WORKLOAD_AWS` を変えたあとも）、各ワークスペースを停止して起動します（[ワークスペースを新しいイメージに移す](#ワークスペースを新しいイメージに移す)）
- クラウドの VM の上なら、そのあとでホストのクラウドの ID がワークスペースに渡らないようになっているかを確かめます（[そのほかの運用上の制御](../secure/controls.ja.md#ワークスペースにホストのクラウドの-id-を渡さない)）
- ネイティブパッケージの手順は [ネイティブパッケージを更新する](../native/update.ja.md) にあります

## ECS で上げる

`deploy/aws/ecs/update.sh` が 1 回で行います。イメージを ECR に push し、ingress スタックの `ImageTag` だけを変えてデプロイし、Control Plane のサービスが入れ替わるのを待ちます。

| 気をつけること | 起きること |
|---|---|
| バージョンによって、あるスタックを先に更新する必要がある | `update.sh` が最初に確かめ、何にも触れずに止まります。単独で実行する `aws cloudformation deploy` のコマンドを表示するので、実行してから `update.sh` をもう一度実行します |
| データスタックは `update.sh` では更新されない | `Persistence=retain` で日次の EFS バックアップがない配備を、`update.sh` が読み取りだけで見つけて警告し、変更セットのコマンドを表示します。手順は [EFS のバックアップがあるか確かめる](../aws-ecs/upgrade.ja.md#efs-のバックアップがあるか確かめる) にあります |
| ネットワークスタック（`00-network`）も `update.sh` では更新されない | 手で更新します。新しいテンプレートを既定値のまま入れると、その S3 エンドポイントが、まだ再起動していないワークスペースの S3 リクエストをすべて拒否します（AccessDenied）。動いているワークスペースをすべて再起動するメンテナンスの時間を取ってください。手順は [v0.34.x から上げる](../aws-ecs/upgrade.ja.md#v034x-から上げる) にあります |
| `ecs-ec2` で、リリースがスロットの起動テンプレートを変えた | 既存のスロットには、入れ替えたときにしか反映されません（[スロットを入れ替える・止める](../aws-ecs/slot-maintenance.ja.md#古いスロット)） |

### EFS バックアップがないという通知

データスタックに日次の EFS バックアップがないと、Console の管理画面のすべてのセクションに、配備管理者向けの通知が出ます。
「この配備はメンバーのデータを EFS に保持（Persistence=retain）していますが、データスタックに日次の EFS バックアップがありません。」で始まるものです。

- `update.sh` が結果を ingress スタックのパラメータ `EfsBackup` に記録し、データスタックにバックアップが入ったことを確かめた時点で消えます
- `update.sh` がデータスタックを読めなかったときは前の判定を残すので、修正を確かめられる実行があるまで、通知は残ります
- 一度も記録していない配備には出ません
- 同じ確認は `deploy/aws/ecs/efs-backup-check.sh` だけでも実行できます。バックアップがあるか、配備にバックアップがいらない（`Persistence=delete`）ときだけ、終了コード 0 で終わります

## ワークスペースを新しいイメージに移す

動いているワークスペースは、自動では新しくなりません。次に作られたときから新しいイメージになります。

| 方法 | 起きること |
|---|---|
| メンバーが Console で停止して起動する | 新しいイメージと環境でコンテナが作り直されます。古いワークスペースのメンバーには「**要再起動**」のバッジが出るので、止めるタイミングは本人に任せます |
| メンバーが「**イメージの自動更新**」をオンにしておく | 使われていないときに、新しいイメージへ自動で再起動します（[新しいイメージへ自動で再起動する](../../admin/resources/idle-stop.ja.md#新しいイメージへ自動で再起動する)） |

自動更新について、配備管理者が知っておくこと：

- 静かだったとみなす時間は、テナントの上限です。配備の既定は `AF_IMAGE_REFRESH_QUIET` で、15 分です。`0` を指定すると自動更新を行いません
- アイドル停止の活動のシグナルは、別の Control Plane のレプリカが持つものも含めてすべて尊重します
- 再作成はせず、再起動だけです。同じイメージで試すのは、ワークスペースごとに 1 回だけです。起動に失敗したら停止したままです
- 毎回、監査ログに `workspace.image_refresh` が残り、メンバーに通知が 1 回届きます

## 関連

- [バックアップして復元する](backup-restore.ja.md)
- [閉じたネットワークに入れる](air-gapped.ja.md)：レジストリに届かないホストでイメージを用意する
