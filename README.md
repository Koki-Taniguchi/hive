# hive

hive は、Claude Code・Codex・Antigravity・Pi の会話をひとつの端末で管理する CLI です。Codex に調査を頼み、その結果を同じスレッドで Claude Code にレビューしてもらえます。別のスレッドでは、同時に別の作業を進められます。

[はじめに](#はじめに) · [会話を引き継ぐ](#会話を引き継ぐ) · [並行実行](#並行実行) · [CLI の更新](#cli-の更新) · [開発と検証](#開発と検証)

## はじめに

ビルドには **Go 1.27.5** と `make` を使います。対象は macOS と Linux です。このリポジトリは [Git の SHA-256 形式](https://docs.github.com/en/repositories/creating-and-managing-repositories/about-repositories#about-sha-256-repositories) を使うため、Git 2.30 以降を用意してください。

```sh
git clone https://github.com/Koki-Taniguchi/hive.git
cd hive
git rev-parse --show-object-format  # sha256
make build
export PATH="$PWD/bin:$PATH"
hive --version
hive providers
```

`make build` は `bin/hive` を生成します。上の `export` は今のシェルで有効です。別の端末でも使う場合は、`bin/hive` を `PATH` 上のディレクトリに置いてください。

`hive providers` は各 CLI の実行ファイルを探して、見つかったパスを表示します。使う CLI だけをインストールし、その CLI でサインインを済ませてください。ログイン状態は `hive providers` では確認できません。

| CLI | `--provider` の値 | hive からの利用範囲 |
| --- | --- | --- |
| Codex | `codex`（既定） | `read-only` と `on-request` で起動。単発のコマンド実行を確認 |
| Claude Code | `claude` | `default` モードで起動。ツール使用の問い合わせに個別に回答 |
| Antigravity | `agy` または `antigravity` | ACP で接続。今回限りの許可・拒否に対応 |
| Pi | `pi` | 会話のみ。ツール、拡張、MCP は無効 |

### 最初の会話

信頼できるプロジェクトのディレクトリで `hive` を実行します。`hive /path/to/project` で作業先を指定することもできます。**本文を送ると選択中の CLI が実際に動き、契約に応じて利用量が発生します。**

たとえば、次の各行を対話画面で順に入力します。最初の回答を待ってから `/provider claude` に切り替えます。

```text
このプロジェクトで、利用者の入力を最初に処理するファイルを教えて。
/provider claude
先ほど挙がったファイルを確認し、入力チェックに漏れがないかレビューして。
/usage
/quit
```

対話画面で承認要求が出たときは、内容を確認して `yes` と入力するとその操作だけを許可します。ほかの入力や、非対話・バックグラウンド実行での承認要求は拒否します。CLI 自身の設定で既に許可されている操作は、hive に確認が届かず実行される場合があります。

| やりたいこと | 対話画面での操作 |
| --- | --- |
| 新規スレッドで始める | `/new`、`/new pi` |
| 会話を探して開く | `/threads` → `/open ID` |
| 履歴や使用量を見る | `/history`、`/usage` |
| 次の発言の送信先を変える | `/provider agy`、`/model モデル名`。既定のモデルに戻すには `/model Default` |
| プロジェクトのメモを確認・共有する | `/memory list`、`/memory on`、`/memory off` |
| 過去の会話を次の発言に含めない | `/clear`。履歴は残ります |
| `/` で始まる本文を送る | 先頭にもう一つ `/` を付ける |
| 操作を確認する・終了する | `/help`、`/quit` |

## 会話を引き継ぐ

**スレッド**は hive が保存する会話です。**セッション**は各 CLI が管理する会話です。CLI を切り替えても、hive のスレッド ID は変わりません。

```sh
hive thread start --provider codex --request-id review-1 '起動処理を3行で説明して'
hive thread send --provider claude review-1 '説明を検証して、見落としを挙げて'
hive thread show review-1
hive usage review-1
```

`thread start` で指定したリクエスト ID がスレッド ID になります。省略すると自動生成され、`hive thread list` で確認できます。オプションは ID や本文の前に置いてください。

送信後に表示される `fresh`、`resume`、`handoff` は、今回の会話をどう始めたかを表します。

| 表示 | 動作 |
| --- | --- |
| `fresh` | 最初の発言、または `/clear` 後の最初の発言として始めます。 |
| `resume` | 作業先、モデル、CLI の設定、履歴の位置、メモの版などが一致したときに、CLI のセッションを再開します。 |
| `handoff` | 保存した履歴から最初の依頼と直近のやり取りを優先して選び、新しいセッションに渡します。 |

Codex → Claude Code → Codex と戻るときも、途中の会話を含む履歴から引き継ぎます。**切り替え先にも過去の発言や回答の一部が送られます。** 共有したくない場合は `/new` でスレッドを分けてください。

- `--handoff` を付けると、保存した履歴から明示的に再構成できます。`--history-budget` は引き継ぐ JSON のバイト数の上限です。既定は 16,000、指定範囲は 1,024〜64,000 です。モデルの文脈に合わせてさらに減らす場合があります。現在の本文は切り詰めません。
- `hive usage` は CLI の設定ごとに、最後に終了したターンの使用量と直近で取得できた利用枠を表示します。`?` は未取得です。利用枠が以前の値なら取得時刻を表示します。

### プロジェクトのメモ

```sh
hive memory set review-style 'レビューではファイル名と行番号を添えてください'
hive memory list
hive thread send --memory review-1 '修正の優先順位をまとめて'
hive memory remove review-style
```

メモはプロジェクト単位で保存します。`memory` コマンドは現在のディレクトリが対象です。別の場所を指定するには `hive memory list --project /path/to/project` のように指定します。送信時に `--memory` または対話画面の `/memory on` で共有を選べます。`/new` と `/open` で共有はオフに戻ります。

### 標準入力・JSON・再送

```sh
hive thread configure --provider codex --model Default review-1
printf '%s\n' 'テストすべき境界値を3つ挙げて' |
  hive thread send --json --request-id review-2 review-1 -
hive thread show --json review-1
```

本文に `-` を指定すると標準入力を読みます。`--json` で通常の送信結果を受け取った場合は、`turn.status` で状態、`turn.reply.text` で回答を確認できます。失敗したターンの終了コードは `1`、中断は `130` です。

通信が途切れた場合は、まず `thread show` で状態を確認してください。同じリクエスト ID と同じ送信内容で再送すると、保存済みの状態が返り、CLI は二重に起動しません。処理中なら `running` が返ります。別の依頼には新しいリクエスト ID を使います。

## 並行実行

複数の端末で `hive` を開き、別々のスレッドで同じ CLI を同時に使えます。同じスレッドへの同時送信はできません。複数のスレッドで同じファイルを編集する場合、変更の競合には注意してください。

端末を閉じても作業を続けたい場合は、1つの端末でサーバーを起動したままにします。

```sh
hive serve
```

もう1つの端末から、同じ保存先を使って依頼します。

```sh
hive thread start --detach --provider codex --request-id api-1 'API の入口を調べて'
hive thread start --detach --provider claude --request-id cli-1 'CLI の引数処理を調べて'
hive thread list
hive thread show api-1
```

`--detach` と対話画面の `/bg 本文` は、サーバーが依頼を受理した時点で戻ります。実行が完了したかは `thread show` で確認します。

実行中の依頼を停止するには、`thread list` のスレッド ID と `request=` の値を順に指定します。最初の依頼なら `hive thread stop api-1 api-1`、対話画面で該当スレッドを開いているなら `/stop api-1` です。サーバーを使わず直接実行している場合は、その端末で Ctrl+C を押します。

## CLI の更新

```sh
hive upgrade --dry-run          # 更新方法を確認
hive upgrade --dry-run --json   # 実行ファイルのパスと引数も確認
hive upgrade codex pi           # 選んだ CLI を更新
hive upgrade                    # 4つを順番に更新
```

`hive upgrade` は呼び出し元の `PATH` と実行ファイルの配置を確認し、導入方法に応じて更新コマンドを選びます。hive 本体は対象外です。

| 導入例 | 実行するコマンド |
| --- | --- |
| [Claude Code のネイティブ版](https://code.claude.com/docs/en/setup) | `claude update` |
| [Codex の Homebrew Cask](https://formulae.brew.sh/cask/codex) | `brew upgrade --cask codex` |
| 書き込み可能な `~/.local/bin/codex` の単体バイナリ | `codex update` |
| [Antigravity](https://antigravity.google/docs/cli/reference/) の書き込み可能な `~/.local/bin/agy` の単体バイナリ | `agy update` |
| [Pi のインストーラ管理版](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/cli.md) | `pi update --self --no-approve` |

Claude Code の Cask と、導入先を特定できる Claude Code・Codex・Pi の npm グローバル版にも対応します。Pi の拡張は更新しません。

`--dry-run` の `planned` は更新方法を特定できた状態です。実行時に同じ `HIVE_HOME` で使用中・更新中の CLI は `busy` になります。未導入は `missing`、導入元が不明なら `unsupported`、確認や更新に失敗すると `failed` です。残りの CLI は順に処理し、未完了があれば終了コード `1` を返します。`ok` は更新コマンドの正常終了を表し、既に最新版の場合も含みます。

## 保存先と注意点

- 既定の保存先は `~/.hive` です。変更する場合は `HIVE_HOME` に専用ディレクトリの絶対パスを設定します。サーバーとクライアントは同じ保存先を使ってください。別の保存先や hive の外で動く CLI には更新時のロックが及びません。
- ディレクトリは `0700`、データファイルは `0600` で作成します。ファイルロックが機能するローカルディスクを使ってください。`transactions.jsonl` には本文・応答・メモ・セッション ID が**平文**で残ります。`/clear` と `memory remove` を実行した後も過去の記録は残ります。
- プロセスの異常終了後、実行結果が不明な依頼は回復時に `interrupted` として記録します。自動再送は行いません。新しい ID での再試行前に、ファイル変更などが既に反映されていないか確認してください。

## 開発と検証

hive 本体は Go 標準ライブラリだけでビルドします。`go.mod` に `require` はなく、通常のビルドとテストは `CGO_ENABLED=0` です。処理の受理と完了を別々の短いトランザクションに分け、CLI の応答待ちにはトランザクションを保持しません。詳細は [設計と検証範囲](docs/architecture.md) を参照してください。

```sh
make test          # 外部アカウント不要。プロパティベーステストを含む
make coverage      # 全体の文カバレッジが 95% 未満なら失敗
make stress        # 模擬 CLI 4種類 × 4並列で、再開と更新の排他も確認
```

`make check` には Lean 4.36.0 と Lake、[gomutator](https://github.com/Koki-Taniguchi/gomutator) が必要です。ツールのバージョンは [.tool-versions](.tool-versions) と [Makefile](Makefile) で管理しています。

```sh
make tools          # 指定版の gomutator を .tools にインストール
make check          # vet、coverage、spec、mutate を実行
make spec           # Lean の証明と Go の判断表を照合
make mutate         # セッション・承認の判断と更新処理の変異テスト
make mutate-review  # 履歴の選択と各 CLI の通信処理を追加検査
make fuzz           # 履歴の選択を fuzzing で検証
make race           # race 検出時のみ cgo と C ツールチェーンが必要
```

現在は開発版です。サーバーの自動起動、ターン途中の再接続、Git worktree の管理、MCP 中継、リモート接続、CLI の自動更新は未実装です。
