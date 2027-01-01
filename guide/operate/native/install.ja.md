---
audience: "Docker を使わずに、1 人用の Linux（WSL2 を含む）で Agent Fleet を動かす人"
source_of_truth: "`deploy/native/af` と配布リポジトリの `install.sh`（記述と実装が異なる場合は実装が正）"
---

# ネイティブパッケージを入れる

[English](install.md) | 日本語

WSL2 を含むシングルユーザーの Linux ホストに、Docker を使わずに Agent Fleet をインストールします。ホストに tmux、Git、Node.js、エージェント CLI をインストールする必要はありません。

初回の `af start` は rootfs（約 200 MB）を取得、検証、展開します。Control Plane と Console はホストプロセスとして動作し、ワークスペースは bubblewrap サンドボックスで実行されます。Console は `http://localhost:8099` でサインインせずに開けます。ワークスペースの初回起動時に、固定バージョンのエージェント CLI を仮想ホームにインストールします。

複数人で利用する場合や、コンテナによる分離、CPU またはメモリの制限が必要な場合は、[Docker Compose](../compose/install.ja.md)などの Docker を使用する形態を選択してください。

## 前提条件

| 前提条件 | 補足 |
|---|---|
| Linux のカーネル（特権のないユーザー名前空間） | WSL2 の標準カーネルは AppArmor が無効なので、そのまま動くはずです。Ubuntu 23.10 以降は以下の設定が必要になる場合があります |
| bash・coreutils・tar | 標準のものだけです。zstd は `bin/zstd` として同梱しているので、ホストには不要です |
| curl か wget | 初回の rootfs の取得にだけ使います（[オフラインのホストを更新する](update.ja.md#オフラインのホストを更新する) も参照） |
| （`agy` を使うなら）RDRAND を出す CPU | `agy`（Antigravity CLI）の FIPS のビルドは、RDRAND がないと止まります。カーネルが RDRAND を公開していないときは、Agent が OpenSSL の CPU 検出から RDRAND を外して動かし、乱数はカーネルから取ります。`AF_AGY_RDRAND_MASK=0` にするとこの回避を行わず、Console は `agy` を隠します |

ユーザー名前空間がまったく無効なカーネルでは、ネイティブパッケージは動きません。Docker の形態（`agent-fleet-<v>.tar.gz`）を使います。
macOS には、ネイティブパッケージはありません。Apple Silicon の Mac では Linux の VM の中で動かします（[Apple Silicon Mac で実行する](../compose/macos.ja.md#linux-の-vm-でネイティブパッケージを動かす)）。

### Ubuntu 23.10 以降で AppArmor が止めるとき

WSL ではないふつうの Ubuntu 23.10 以降では、AppArmor が特権のないユーザー名前空間を制限していることがあります。そのときは 1 回だけ実行します。

```bash
sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
# 再起動後も有効にする:
echo 'kernel.apparmor_restrict_unprivileged_userns=0' | sudo tee /etc/sysctl.d/60-agent-fleet.conf
```

## 1. パッケージをインストールする

配布リポジトリ（[k-k1/agent-fleet-dist](https://github.com/k-k1/agent-fleet-dist)）のインストーラーを使うと、`~/.local/opt/agent-fleet/<v>/` に展開し、`~/.local/bin/af` にリンクを張ります。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install.sh | bash
af start            # 初回だけ rootfs（約 200MB）を取得・検証・展開する
# ブラウザで http://localhost:8099 を開く
```

| 環境変数 | 意味 |
|---|---|
| `AF_VERSION` | 入れるバージョン。デフォルトは最新のリリースです |
| `AF_PREFIX` | インストール先の接頭辞。デフォルトは `~/.local` です |
| `AF_NO_AUTOUPDATE` | `1` にすると、毎日の自動更新のタイマーを有効にしません（[ネイティブパッケージを更新する](update.ja.md)） |

tar を直接受け取ったときは、展開してその中の `af` を使います。`<arch>` は `amd64` か `arm64` で、`uname -m` の `x86_64`・`aarch64` に合わせます。

```bash
tar xzf agent-fleet-native-<v>-linux-<arch>.tar.gz
cd agent-fleet-native-<v>-linux-<arch>
./af start          # 初回だけ rootfs（約 200MB）を取得・検証・展開する
# ブラウザで http://localhost:8099 を開く
```

## 2. Agent Fleet を起動して Console を開く

- 初回の `af start` は、`rootfs.json` に書かれた rootfs を URL と sha256 で取得します。**2 回目からはオフラインで起動できます**（展開した rootfs を使い回します）。
- `af start` はフォアグラウンドで動きます。止めるときは Ctrl-C です。サービスとして動かすときは [systemd で Agent Fleet をサービスとして実行する](service.ja.md) を参照してください。
- ブラウザで `http://localhost:8099` を開きます。WSL2 なら、Windows の側のブラウザからそのまま開けます。
- `af status` で、Control Plane とワークスペースが動いているかを確かめられます。

サインインの画面はありません。`AUTH=dev` の固定のユーザー 1 人で動き、そのユーザーはデプロイメント管理者（super_admin）です。
テナント設定の画面にも、`af start` の直後から入れます。
`AUTH=dev` のデプロイメントを Tailscale Funnel などの公開トンネルで公開しないでください。Control Plane は、公開経由と判定したリクエストを拒否します。

### エージェントの CLI

エージェントの CLI はパッケージに入っていません。

| CLI | 入るとき |
|---|---|
| claude・codex・opencode・cursor・copilot・agy・rtk | ワークスペースの初回の起動で、`versions.json` で決まったバージョンを仮想の HOME に入れます。ネットワーク接続はこの処理にのみ必要です |
| kiro（約 855 MB） | 初めて Kiro のセッションを起動したとき |
| Grok Build | 頼むまで入りません。⚙設定 →「エージェント」の専用ページの「**Grok Build を導入**」で、決められたバージョンをホームディレクトリに入れます |
| Muse Code | 頼むまで入りません。⚙設定 →「エージェント」の専用ページの「**Muse Code を導入**」で、決められたバージョンをホームディレクトリに入れます |

## データの置き場所

| 中身 | 場所 |
|---|---|
| すべてのデータ（DB・ワークスペースの home・claude-config・展開した rootfs） | `~/.local/share/agent-fleet`。`WS_DATA` で変えられます |
| パッケージそのもの | 展開したディレクトリ。データは持たないので、消してもかまいません |

- 配置は Docker の形態と同じなので、同じ `WS_DATA` を docker と native の間で移せます。
- Windows のエクスプローラーからは `\\wsl.localhost\<distro>\home\<user>\.local\share\agent-fleet` で見えます。

## リポジトリを OAuth でつなぐ

非公開のリポジトリをクローン・プッシュするには、Console の **設定 → Git ホスティング**から GitHub、Bitbucket、GitLab、Gitea、Forgejo のいずれかをつなぎます。
トークンを貼り付けるだけなら、何も設定しなくても動きます。

ワンクリックの「OAuth で接続」も使いたいときは、OAuth アプリを Console のテナントの設定で登録します（[連携に使う OAuth アプリを選ぶ](../../admin/access/oauth-apps.ja.md)）。環境変数はありません。

| プロバイダー | 設定値 | 設定手順 |
|---|---|---|
| GitHub（デバイスフロー） | `client_id` だけ | GitHub → Settings → Developer settings → OAuth Apps で、**Enable Device Flow をオン**にした OAuth App を作ります。`client_id` はシークレットではありません。デバイスフローはコールバック URL が不要なため、`localhost` でもそのまま動きます |
| Bitbucket（認可コード） | Key と Secret | **Callback URL**が `<PUBLIC_BASE_URL>/api/oauth/bitbucket/callback` と完全に一致する OAuth consumer を作ります。`PUBLIC_BASE_URL` は Console を開く URL（`http://localhost:8099` など）にします。貼り付ける URL は画面に出ます |

シングルユーザー構成のネイティブパッケージでは、コールバック URL を設定せずに GitHub のデバイスフローを利用できます。

## Docker の形態との違い

| 違い | 内容 |
|---|---|
| 1 人だけ | `AUTH=dev` に固定です。コンテナの隔離はなく、すべてのワークスペースが同じ OS ユーザーのまま、bubblewrap のサンドボックスで動きます |
| メモリ制限 | cgroup を使わないので、`WS_MEMORY` は効きません。重いビルドでホストごと落ちることがあります |
| ブラウザペインの Chromium | 決められたバージョンを約 200 MB 取得します。[Chromium のサンドボックス設定](#chromium-のサンドボックスが動かないとき)を参照してください。 |

### Chromium のサンドボックスが動かないとき

bubblewrap の下では SUID のサンドボックスを使えず、環境によっては Chromium の名前空間のサンドボックスも動きません。そのときは次のように起動します。

```bash
WS_ENV=AF_CHROMIUM_NO_SANDBOX=1 af start
```

- この変数は `WS_ENV`（カンマ区切りの `KEY=VAL` の並び）でワークスペースに渡します。`af start` にそのまま付けると、Control Plane にしか届きません。
- ブラウザペインは localhost にしかつながないので、この用途なら許容できるトレードオフです。信頼できないサイトを見るのには使わないでください。

### Git ワークツリー間で Go のビルドキャッシュを共有する

ワークスペースのイメージには `GOFLAGS=-trimpath` が設定されており、パスの異なるワークツリー でも `~/.cache/go-build` のエントリを共有できます（ワークツリーごとにコピーが増えません）。この設定がネイティブのワークスペースに届くかどうかは、Control Plane がワークスペースをどう起動するかで変わります。

- **rootfs あり**（`AF_NATIVE_ROOTFS`。`af start` は常にこちら）: セッションはイメージの環境変数を引き継いで起動します。この設定を含むリリースへ[更新](update.ja.md)して Control Plane を再起動し、動いていたワークスペースを停止してから起動し直すと反映されます。更新前に有効にしたい場合は `WS_ENV` で渡せます。
- **rootfs なし**（`deploy/local/run-dev.sh native` など、ホストの `workspace-agent` とホストの Go を使う形）: イメージの環境変数は使われず、ワークスペースの環境変数は一から組み立てられます。Control Plane を起動するシェルで `GOFLAGS` を export してもセッションには届かないので、`WS_ENV` で渡してください。

```bash
WS_ENV=GOFLAGS=-trimpath af start                          # rootfs あり: 更新前に有効にする／上書きする場合
WS_ENV=GOFLAGS=-trimpath deploy/local/run-dev.sh native    # rootfs なし
```

どちらの方式でも `WS_ENV` が優先されます。rootfs を使用する場合はイメージの値を上書きします。新しいビルドは、`~/.cache/go-build` にある `-trimpath` なしで作成したエントリを再利用しません。Go は使用されていないエントリを 5 日後にクリーンアップします。

ホストのシェルで実行するビルドは、ワークスペースとは別の `~/.cache/go-build` を使用します。ホスト側の Git ワークツリー間でキャッシュを共有するには、ホストのシェルで `GOFLAGS=-trimpath` を export します。

## オプション機能

| 目的 | ページ |
|---|---|
| 返信を読み上げる（VOICEVOX） | [読み上げエンジンを動かす](../engines/read-aloud.ja.md) |
| 自分のネットワークの ComfyUI で画像を生成する | [自前の ComfyUI で画像を生成する](../engines/comfyui.ja.md) |
| AWS の Agent Fleet の推論エンジンを借りる | [別のデプロイメントのエンジンを借りる](../engines/borrow.ja.md) |
| LAN の llama.cpp でチャットする | [LAN の llama.cpp でチャットする](../engines/llama-cpp.ja.md) |

どれも `af start` に環境変数を付けるか、systemd unit の `Environment=` に書きます。`af` はシェルの環境を Control Plane にそのまま渡します。

## トラブルシューティング

| 症状 | 確認項目 |
|---|---|
| `af start` のユーザー名前空間エラー | Ubuntu 23.10 以降なら [AppArmor の設定](#ubuntu-2310-以降で-apparmor-が止めるとき)。カーネルで無効なら Docker の形態を使います |
| ブラウザペインの Chromium の起動失敗 | [Chromium のサンドボックス設定](#chromium-のサンドボックスが動かないとき)を参照してください。 |
| ポート 8099 の使用エラー | 別の `af start` か、systemd のサービスがすでに動いています |

## 関連

- [ネイティブパッケージを更新する](update.ja.md)
- [systemd で Agent Fleet をサービスとして実行する](service.ja.md)
- [リセット・アンインストールする](uninstall.ja.md)
- [WSL2 で Agent Fleet を実行する](../wsl.ja.md)
