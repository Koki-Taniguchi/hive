# hive

Claude Code、Codex、Antigravity、Pi をひとつの端末で使うための CLI です。たとえば、Codex にコードを調べてもらい、同じ会話のまま Claude Code にレビューを頼めます。

[使い方](docs/usage.md) · [開発とテスト](docs/development.md) · [設計](docs/architecture.md) · [BSD-3-Clause](LICENSE)

## セットアップ

macOS と Linux に対応しています。Go 1.27.5、`make`、SHA-256 リポジトリに対応した Git を用意してください。使いたい CLI は個別にインストールし、各 CLI でサインインします。

```sh
git clone https://github.com/Koki-Taniguchi/hive.git
cd hive
make build
export PATH="$PWD/bin:$PATH"
hive providers
```

`hive providers` で CLI のインストール先を確認できます。ビルドした `bin/hive` は単体で動きます。

## 会話を始める

作業するプロジェクトで `hive` を起動します。初期設定は Codex です。[プロジェクトごとに変更](docs/usage.md#cli-とモデルの初期設定)できます。Claude Code で始める場合は `hive --provider claude` を使います。

```text
認証処理がどこから呼ばれているか調べて
/model claude
さっきの調査結果をもとに、認証が抜けている経路をレビューして
/status
```

対話中は [ローカルサーバー](docs/usage.md#並行実行) が自動で起動します。端末を閉じても進行中の処理は続き、`hive -c` で応答を途中から確認できます。

**会話の保存と再開は hive が管理します。** 各 CLI は毎回新しく起動し、続きに必要な履歴を渡します。各 CLI の再開一覧に会話が分散しないよう、[一時セッションと保存先の分離](docs/usage.md#各-cli-の会話はどこに残るか)を使います。送信すると各 CLI の契約に応じて利用量が発生します。

| 操作 | 動作 |
| --- | --- |
| `hive -c` または `hive --continue` | 今のプロジェクトで直近の会話を再開 |
| `hive --resume` または `/resume` | 一覧から選んで再開。ID やタイトルも指定可能 |
| `/clear` | 画面を消し、同じ作業先で新しい会話を開始。前の会話は再開可能 |
| `/compact` | [これまでの会話を短く引き継ぐ](docs/usage.md#履歴を圧縮する)。元の履歴は保持 |
| `/model` | [候補から選択](docs/usage.md#モデルを選ぶ)。`/model --refresh` で更新（固定モデルへ切替） |
| `/orch`・`/team`・`/effort` | [ロール別の自動モデル選択・自律並列委任](docs/usage.md#対話画面の入力と表示機能)（既定 ON、`--no-orch` で無効化）・推論 effort 設定 |
| `/mention src/main.go#L12-L20` | [ファイルの一部を次の依頼に添付](docs/usage.md#ファイルや行にコメントを付けて送る)。後ろに ` -- コメント` を追加可能 |
| `/plan` | [計画を依頼](docs/usage.md#計画を依頼する)（Codex・Claude Code）。`/permissions default` で通常の作業に戻る |
| `/permissions` | [編集やコマンド実行の権限](docs/usage.md#権限を選ぶ)を確認・変更 |
| `/status` | [作業の進み具合](docs/usage.md#作業の進み具合を確認する)、作業先、文脈の使用量を確認 |
| `/usage` | `/usage --refresh` で[利用枠を確認](docs/usage.md#利用枠の確認)。`/usage --all --since 7d` で[全会話の使用量を集計](docs/usage.md#使用量を集計する) |
| `/diff` | [作業先の差分を確認](docs/usage.md#スレッドごとに作業先を分ける)。`--path` でファイル、`--search` で行を絞り込み。実端末では差分を色分け表示 |
| `/draft` | 書きかけの下書きと添付を退避・復元（`/draft save`・`/draft pop`） |
| `/schedule`・`/pr`・`/webhook` | [予約タスク・PR監視・Webhook](docs/usage.md#自動化予約タスクpr監視webhook)の管理 |
| `/help`、`/exit` | 操作の確認、終了 |

以前の会話を引き継ぐには、プロジェクトで `hive import --provider codex --list` を実行し、[取り込む会話を選びます](docs/usage.md#過去の会話を取り込む)。Claude Code と Pi の履歴も選べます。

別の CLI に一部を任せたいときは「`@claude` にテストを依頼して、結果をレビューして」のように入力します。親が委任を提案すると、送信先と依頼文を確認してから実行できます。[委任と作業先の選び方](docs/usage.md#別の-cli-に依頼する)

## プロジェクトのメモ

[全 CLI に共通の指示](docs/usage.md#全-cli-に共通の指示を渡す)は、自分の設定ファイルに書けます。

会話の履歴は自動で保存します。複数の会話や CLI で共有したい決まりごとには、プロジェクトごとのメモを使えます。

```sh
hive memory auto on   # エージェントにメモの読み書きを許可
hive memory list      # 内容と記録元を確認
hive memory undo      # 直前の変更を取り消す
hive memory auto off  # 自動更新を停止
```

自動更新は初期状態では無効です。有効にすると、エージェントが次回も使える決定事項や方針をメモに残せます。エージェントが書き込まなかった場合も、「今後はレビューに行番号を添えて」のような明示的な依頼は、成功したターンの終了時に hive が保存します。[保存条件と取り消し方](docs/usage.md#エージェントにメモを更新させる)を確認できます。

会話やメモは既定で `~/.hive` に平文で残ります。機密情報の取り扱いは[保存先と注意点](docs/usage.md#保存先と注意点)を確認してください。

## ターミナルから実行する

```sh
hive -p 'テストの実行方法を教えて'                # 1回だけ送信
hive -p --file 'main.go#L1-L20' 'この範囲を説明して'   # 選んだ行を添付
hive -c -p '失敗しそうなケースも教えて'            # 前の会話を続ける
hive -p --provider codex --provider claude '改善案を出して'  # モデル別の worktree で比較
hive thread start --worktree '別ブランチで調査して'  # 作業先を分ける
hive service install && hive doctor                # 常駐サービス導入と環境診断
hive up && hive mcp url                            # リモート接続・外部 MCP エンドポイント確認
hive workflow list && hive policy check            # ワークフロー・管理ポリシーの確認
hive upgrade --dry-run                             # 各 CLI の更新方法を確認
```

[会話の引き継ぎ](docs/usage.md#会話を引き継ぐ) · [並行実行とキュー](docs/usage.md#並行実行) · [差分と巻き戻し](docs/usage.md#会話の分岐と巻き戻し) · [CLI の更新](docs/usage.md#cli-の更新)
