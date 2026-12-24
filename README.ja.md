# hive

[![CI](https://github.com/Koki-Taniguchi/hive/actions/workflows/ci.yml/badge.svg)](https://github.com/Koki-Taniguchi/hive/actions/workflows/ci.yml)

**外部依存ゼロ・単一 Go バイナリで動くマルチ CLI エージェント・オーケストレーター**

**Claude Code**、**Codex**、**Antigravity**、**Pi** を 1 つの端末から統合操作できます。ロール別の自動モデルルーティング、会話履歴とコンテキスト圧縮の統一管理、2 層裏どり付きの共有プロジェクトメモリ、Git worktree 分離、MCP 中継、各種自動化機能を備えています。

[English README](README.md) · [使い方](docs/usage.md) · [設計](docs/architecture.md) · [開発とテスト](docs/development.md) · [BSD-3-Clause](LICENSE)

---

## hive の特徴

コーディング CLI やモデルにはそれぞれ得意領域（設計・レビュー向けの推論モデル、実装向けのコーディングモデル、調査向けの高速モデル、文章構成に強いモデルなど）がありますが、ツールを行き来すると会話履歴・セッション・メモリがバラバラに分断されます。

**hive は会話・セッション・メモリの正本を一元管理**し、裏側でインストール済みの各 CLI を自在にオーケストレーションします。

- **ロール別オーケストレーション（デフォルト ON）** — 依頼内容に応じて最適なロール（`orchestrator`, `coding`, `review`, `writer`, `search`, `fast`）へ自動ルーティングし、自律的なサブエージェント並列委任・推論 effort 設定・利用枠枯渇時の自動フォールバックを行います。
- **セッション統一管理 ＆ コンテキスト圧縮** — 同じスレッドのまま途中で別 CLI へ切り替え可能。終了時に再開コマンド（`hive --resume <id>`）を表示し、`/compact` では `compactor` ロール（デフォルトは `orchestrator` と連動）による構造化要約を保存します。
- **実行中の追加指示とローカルコマンド** — 応答中は追加の指示を送れます。待機中は `! <command>` で手元のコマンドを実行し、結果を次の質問に添付できます。
- **共有プロジェクトメモリ ＆ 4 CLI 裏どりインポート** — フォルダごとの自動メモリがデフォルト ON（不要なフォルダは `/memory auto off` で恒久無効化）。Claude Code / Codex / Antigravity / Pi のメモリ・セッション・指示ファイル（`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`, `.pi/*.md`）をフォルダ単位で収集し、**1 層目（実ファイル・Makefile・シンボル照合）＋ 2 層目（LLM によるコード突合）**で裏どり済みの事実だけを取り込めます。
- **Git Worktree・差分・チェックポイント・巻き戻し** — スレッドごとの専用ブランチ分離、複数モデルの並列 worktree 比較、色分け差分表示、ターン／ファイルの安全な巻き戻しに対応。
- **hk による変更後のチェック** — ファイルが変わったターンの終わりに [hk](https://hk.jdx.dev) か任意のコマンドを実行します。失敗した結果は同じ会話に送り、最大3回まで修正を依頼します。プロジェクトごとに `/check on` で許可してください。
- **MCP ゲートウェイ・自動化・リモート接続** — 上流 MCP サーバーの集中管理（各 CLI 自身の MCP 設定は読み込みません）、`/mcp` で許可した Claude のコネクタと Codex のアプリの全 CLI での利用、外部エージェント向け MCP HTTP/SSE 公開、予約タスク、PR 監視、HMAC 検証付き Webhook、再起動耐性のあるマルチステップワークフロー、Fail-closed 管理ポリシー（[実際に効く範囲](docs/usage.md#管理ポリシーhive-policy)）、`launchd` / `systemd` 常駐サービスに対応。
- **オープン標準対応（`AGENTS.md` ＆ Agent Skills）** — リポジトリ階層の `AGENTS.md` / `AGENTS.override.md` を自動読み込みし、`.agents/skills`・`.hive/skills`・`.claude/skills` と、ホームの同じ 3 か所および `~/.codex/skills` の **Agent Skills（`SKILL.md`）** を全 CLI 横断で共有（`hive skills enable|disable` で切り替え、プログレッシブ開示 ＋ `$skill-name` / `/skill <name>` 明示呼び出し）。
- **Rex ネイティブ連携（`OSC 7501` / `OSC 7577` ＆ `hive rex`）** — Program Status Protocol（`OSC 7501`）による実行状態・ステップ進捗・承認待ち・並列ワーカー状態のリアルタイム通知、Program Resume Protocol（`OSC 7577`）による再起動後の自動復帰、`hive rex install --init` による `init.lua` カスタムアクション／スレッドピッカー／専用 Key Mode の一括導入に対応。
- **完全ゼロ外部依存** — **Go 1.27.5 標準ライブラリのみ**で実装（`go.mod` に外部パッケージなし、単体バイナリで動作）。

---

## セットアップ

**macOS** および **Linux** に対応しています。
使用する CLI（`claude`、`codex`、`agy`、`pi`）をインストールし、認証が必要な場合はサインインしてください。
Pi では[認証不要のローカルモデル](docs/usage.md#pi-で認証不要のローカルモデルを使う)も使えます。

### Homebrew（おすすめ）

```sh
brew install Koki-Taniguchi/tap/hive
```

### `go install`

```sh
go install github.com/Koki-Taniguchi/hive/cmd/hive@latest
```

### ソースからビルド

Go 1.27.5、`make`、SHA-256 リポジトリ対応の Git が必要です：

```sh
git clone https://github.com/Koki-Taniguchi/hive.git
cd hive
make build
ln -sfn "$PWD/bin/hive" ~/.local/bin/hive
```

インストール済み CLI とスキルを確認：

```sh
hive providers
hive skills list
```

---

## クイックスタート

作業したいプロジェクトディレクトリで `hive` を起動します。

```sh
cd /path/to/your/project
hive
```

初期状態の対話セッションでは、**ロール別オーケストレーション（`✦ orch`）**・**プロジェクト自動メモリ**・**DANGEROUS モード**（すべての承認プロンプトをスキップ）が有効です（`hive -p`・`hive exec`・`hive thread`・キュー・スケジュール・Webhook などの非対話実行は従来どおり標準の権限で動作します）。対話セッションで DANGEROUS モードを使わない場合は、`hive --permission-mode default` で起動するか、セッション中に `/dangerous off` を実行するか、`~/.hive/userdata/settings.json` の `defaults.providers.<cli>` でいずれかの CLI に `"permission_mode": "default"` を設定してください。特定の CLI / モデルに固定したい場合は `--provider`・`-m`・`/model` を指定します。

```sh
hive --provider agy -m gemini-4-carbon --effort low
hive --provider claude -m fable --effort high
hive --provider claude -m opus      # Claude Opus に固定して起動
hive --no-orch                      # オーケストレーション無効で起動
hive -c                             # このフォルダの直近スレッドを再開
hive --resume <thread-id>           # スレッド ID を指定して復帰
hive --permission-mode default      # 承認プロンプトありで起動（DANGEROUS を無効化）
hive --auto                         # Auto 権限モードで起動
hive --no-persistent                # 方針チェックと承認の助言を無効化
hive --persistent                   # 明確な承認要求の許可・拒否も Guardian に任せる
hive -p --dangerous 'テストを実行して' # 非対話の単発実行で承認プロンプトをスキップ
```

`/model` を開いて `carbon` や `fable` を検索し、`/effort` で推論レベルを選べます。入力補完と `/team set` にも同じ候補が表示されます。

モデル一覧は CLI の更新を検知した時と前回の取得から 1 時間後に自動更新します。`/model` や `/team` を開いた時も、直前の一覧を表示しながら裏で取り直します。特定の CLI の更新結果を待つには `/model --refresh agy` などを使います。`HIVE_MODEL_AUTO_REFRESH=0` で自動更新を停止できます。

セッション終了時（待機中の `Ctrl+C` または `/exit`）には、再開コマンドが表示されます。

```text
Resume this session with:
hive --resume <thread-id>
```

---

## ロール構成とコンテキスト圧縮（`/team`・`/compact`）

`/team` でロールごとの担当モデル・effort・フォールバックを確認・編集できます。

| ロール | 既定の担当モデル | 既定 Effort | 用途 |
| --- | --- | --- | --- |
| `orchestrator` | `codex/gpt-6.3-astra` | `xhigh` | 計画立案・タスク分解・専門モデルへの委任・最終統合 |
| `compactor` | *（`orchestrator` を自動継承）* | `xhigh` | `/compact` 時のコンテキスト要約生成 |
| `planner` | *（`orchestrator` を自動継承）* | `xhigh` | 会話の方針を作成し、修正を提案（読み取り専用） |
| `coding` | `agy/gemini-4-neon` | `high` | 機能実装・リファクタリング・デバッグ・テスト作成 |
| `review` | `codex/gpt-6.3-astra` | `xhigh` | 差分レビュー・バグ検出・セキュリティ／設計監査 |
| `writer` | `agy/gemini-4-hydrogen` | `medium` | README・設計書・報告書・日本語／英語ドキュメント |
| `search` | `agy/gemini-4-hydrogen` | `low` | Web 検索・公式ドキュメント調査・軽量リサーチ |
| `fast` | `claude/haiku` | `low` | 短い質問・簡単な変換・低レイテンシ処理 |

```text
/team                                      # ロール一覧とフォールバックを確認
/team set coding claude/opus high          # ロールのモデルと effort を変更・保存
/team set orchestrator claude/opus xhigh   # 個別未設定なら compactor と planner も自動追従
/team set compactor claude/haiku low       # 圧縮専用モデルを個別に設定
/team set planner claude/haiku low         # 方針を作るモデルを個別に設定
/compact                                   # compactor ロールで履歴を要約圧縮
/compact --boundary                        # LLM を使わない境界圧縮のみ実行
/compact auto on|off [50-99]               # 自動圧縮の ON/OFF・しきい値設定（既定 ON・80%）
/orch on | off                             # 自動ルーティング＆委任の ON/OFF
/effort                                    # 対応する推論レベルから選択
```

対話モードでは、最初の依頼から Persistent Guardian が作業の方針を作ります。
後から作業範囲が変わると、理由を添えて方針の修正を提案することがあります。
`/goal` で内容を確認し、待機中に `/goal accept` で採用するか、`/goal reject` で見送れます。

読み取り専用の `planner` は、依頼文と現在の方針を受け取ります。
`/orch off` でも別途モデルを呼び出すため、追加のトークンを消費します。
作業を担当するモデルとプロバイダが異なる場合もあります。
この会話での自動策定を止めるには `/goal clear`、起動時から自動点検を無効にするには `--no-persistent` を使います。

---

## 対話コマンド一覧

| コマンド | 内容 |
| --- | --- |
| `/resume [id\|title]` | 会話を選んで再開（`--all` で他プロジェクトも対象） |
| `/model [cli/model]` | 全 CLI のモデルを検索・選択（`/model --refresh agy` で agy の一覧を更新） |
| `/orch` · `/team` · `/effort` | オーケストレーション・ロール構成・推論 effort の管理 |
| `/compact [--boundary]` | 会話履歴を要約して引き継ぎ枠を圧縮 |
| `/clear` · `/new` · `/worktree` | 新しい会話や専用 Git worktree ブランチを開始 |
| `/mention path[#Lstart-Lend]` | ファイルまたは指定行範囲を次の依頼に添付 |
| `/permissions` · `/auto` · `/dangerous` | 権限モード変更（`Shift+Tab` で順番に切替） |
| `/persistent [on\|off\|status\|rule <text>]` | 方針チェックと承認の助言を切り替える（既定は有効）。自動判定は起動時に `--persistent` を指定した場合のみ |
| `/goal [status\|accept\|reject\|set <方針>\|check\|clear]` | 会話の方針を確認、変更し、修正案を採用するかどうかを選ぶ。方針と検討中の修正案は、圧縮や再開の後も残る |
| `/plan [text]` | 読み取り専用の計画モードへ切替 |
| `/memory [list\|auto on\|off\|import\|undo]` | プロジェクトメモリの確認・設定・裏どり取り込み・取り消し |
| `/mcp [login\|enable\|disable\|add] …` | MCP サーバーを選んでサインイン・サインアウト・有効化・無効化、Claude のコネクタと Codex のアプリの許可 |
| `/skills [list\|show\|check\|agents]` · `/skill <name>` | `AGENTS.md`・Agent Skills の確認・呼び出し（`$name`） |
| `/diff` · `/git` · `/fork` · `/rewind` | 差分表示・ブランチ分岐・ターン／ファイルの巻き戻し |
| `/check [on [command]\|off]` | ファイルが変わったターンの後に `hk check` か任意のコマンドを実行 |
| `/status` · `/usage` | 実行状態、コンテキスト残量、モデル別の累計トークン数（24 時間、7 日、30 日）を確認。Claude、Codex、Antigravity の利用枠は `/usage --refresh --all` で更新 |
| `/draft save\|pop` | 入力中の下書きと添付ファイルを退避・復元 |
| `/bg` · `/follow` · `/stop` · `/steer` · `/queue` · `/busy` | バックグラウンド実行・軌道修正・送信キュー操作・実行中入力モードの設定 |
| `! <command>` · `/shell [--show N\|--remove N\|--clear]` | 作業ディレクトリで非対話 `/bin/sh`（2分制限・`Ctrl+C` 中断）を実行し、結果を次の質問に 1 回添付 |
| `/language [code\|none]` | 実行中の推論を `fast` ロールで翻訳し、でき次第その場で置き換える。画面の外へ流れた後やターンの終了後も対象（既定はオフ） |
| `/btw [質問]` | 実行中の作業を止めずに、会話や進み具合について質問。質問を省くと最後の回答を再表示 |
| `/schedule` · `/pr` · `/webhook` | 予約タスク・PR 監視・Webhook の管理 |
| `/help [all]` · `/exit` | コマンド一覧の表示・終了 |

リセット時刻が分かる利用枠は、画面の幅に応じてステータスバーに残り時間を表示します。
`/usage` ではリセット時刻と残り時間の両方を確認できます。
Antigravity の利用枠の自動取得を止める場合は `HIVE_LIMITS_AUTO_REFRESH=0` を指定します。

`hive usage --since all` で CLI・モデル・設定別のトークン数を集計できます。
プロジェクト別には `--group-by project`、会話別には `--group-by session`、JSON 出力には `--json` を指定します。

応答中に `Enter` を押すと、約 1 秒後に実行中の Codex や Pi に追加指示を送ります。
追加指示に対応していない CLI や、`/busy queue` を指定した場合は、次のターンにまとめて送ります。
届いたかどうか分からない指示は、自動では再送しません。
入力欄の先頭行で `↑` を押すと、送信待ちの指示をすべて 1 つの文章として編集できます。`Enter` で再登録し、`Esc` で破棄します。
先頭行以外の `↑` は、カーソルを上の行に移します。
`Ctrl+C` を押すと、現在の処理を止めて残りの指示をまとめて送ります。

`/btw 質問` は、応答中でも次のターンを待たずに答えます。
入力欄の場所にカードを開き、書きかけの回答から順に表示します。その間も作業は進みます。
`Esc` で閉じ、`↑` `↓` でスクロール、`←` `→` で前後の回答を表示、`c` でコピー、`f` で同じ質問を会話に送ります。
同じモデルを読み取り専用で別に起動し、会話の履歴、作業の一覧、直近の操作、途中までの返答、これまでの `/btw` をもとに答えます。
実行中のターンを止めたり、追加指示を送ったりはしません。
Claude と Codex は作業ディレクトリのファイルも読めます。
質問と回答は会話に残らず、使用したトークンは `/usage` に含まれません。
承認や質問への回答を求められているときは、先にそちらへ答えてください。

Claude、Codex、Pi のネットワーク接続が切れた場合は、ターンを終了せずに自動で再接続します。
待ち時間は 2 秒から始めて 5 分まで倍に延ばし、進展がないまま 2 時間たつと終了します。
途中まで作業していた場合は、実施済みの内容を添えて新しい CLI セッションで続けます。
待つのをやめるには `Ctrl+C` を押します。
依頼を受け取る前の起動中に CLI が内部エラーを返した場合は、0.5 秒後と 2 秒後に新しいプロセスでやり直します。

待機中に `! git status --short` と入力すると、現在の作業ディレクトリでコマンドを実行します。
実行時にはモデルを呼び出さず、次の質問に標準出力、標準エラー出力、終了コードを 1 回だけ添付します。
機密情報のマスクには限界があるため、送信前に `/shell --show 1` で結果を確認し、不要なら `/shell --clear` で破棄してください。

コマンドを貼り付けるときは、先に `!` を自分で入力してください。
DANGEROUS モード以外では、実行前に確認します。本文を貼り付けた場合は、DANGEROUS モードでも確認します。
計画モード中や管理設定で禁止されている場合、キューに入れた場合は実行しません。
先頭の `!` を文字として送るには `\!` と入力します。

OSC 52 に対応した端末では、Hive 内の文字をドラッグして離すと選択範囲をコピーします。ホイールで前の出力を確認し、`Esc` で最新の表示に戻れます。端末標準の選択とスクロールを使う場合は `HIVE_COPY_ON_SELECT=0` を設定してください。端末全体の設定は変更しません。

---

## 共有メモリと 4 CLI からの裏どり取り込み

対話セッションでは、プロジェクトごとの自動メモリが既定で有効です。
エージェントは作業中にも `~/.hive` の自動メモを更新し、重複をまとめられます。
手動で作成したメモや取り込んだメモは自動整理の対象外です。
直前の変更は `/memory undo` で取り消せます。
このプロジェクトの自動更新を止めるには `/memory auto off` を実行します。

Claude Code / Codex / Antigravity / Pi に蓄積されたメモリ・セッション・指示ファイルを、**現在のコードベースと 2 層で裏どり**しながら hive へ取り込めます。

```sh
# まずはドライランで候補とローカル裏どり結果を確認（保存なし）
hive memory import --dry-run

# 全 4 CLI から収集し、ローカル照合 ＋ LLM コード突合で検証済みの事実だけ保存
hive memory import

# 特定 CLI のみ対象にする / ローカル照合のみで保存する
hive memory import --provider claude,codex --no-llm

# 確認・直前の取り消し
hive memory list
hive memory undo
```

---

## CLI・自動化コマンド

```sh
# 非対話での単発実行・複数モデル比較
hive -p '単体テストの実行方法を教えて'
hive -p --file 'main.go#L1-L40' 'このエントリポイントを説明して'
hive -p --provider codex --provider claude 'リファクタリング案を比較して'

# Worktree 分離・過去セッションの取り込み
hive thread start --worktree '別ブランチで不安定なテストを調査して'
hive import --provider codex --list

# 自動化：予約タスク・PR 監視・Webhook・永続ワークフロー
hive schedule list
hive pr watch https://github.com/owner/repo/pull/123 --thread THREAD_ID
hive webhook add --name ci --prompt 'CI 失敗を調査して'
hive workflow list

# 常駐サービス・リモート接続・外部 MCP・管理ポリシー・環境診断
hive service install && hive doctor
hive rex install --init && rex config check && rex config reload
hive up && hive pair --level standard && hive mcp url
hive policy check
hive upgrade --dry-run
```

---

## Rex 連携

`hive` は [Rex](https://www.superlogical.com/rex/docs) のプロトコルおよび Lua カスタマイズと直接連携します。

- **Program Status Protocol（`OSC 7501`）** — 実行中（`working`・ステップ進捗率付き）、承認／質問待ち（`blocked` / `kind=permission`・`question`）、完了（`done`）、エラー（`error`）、待機（`idle`）を Rex のタブ・セッションピッカー・Activity サイドバー（`Cmd+.`）へ自動通知します。並列サブエージェント実行中はワーカーごとの子レコード（`id=worker/<n>`）も出力します。
- **Program Resume Protocol（`OSC 7577`）** — `OSC7577_TOKEN` がある環境で認証済みの `hive --resume <thread-id>` と `cwd` を自動報告します。トークンは子プロセスへ継承しないよう即座に除去し、明示的な終了（`/exit`・待機中 `Ctrl+C`・`EOF`）でのみ `clear=1` を送信するため、Rex や OS の再起動後もスレッドをそのまま自動復帰できます。
- **Rex 用 Lua モジュール（`hive rex`）** — `~/.config/rex/hive.lua` を生成・配置できます：

```sh
# 生成される Lua モジュールを確認
hive rex config

# ~/.config/rex/hive.lua を配置し ~/.config/rex/init.lua に require("hive") を追記
hive rex install --init
rex config check && rex config reload
```

導入される設定：
- `resume.trust.hive` / `resume.trust.hive_idle`（`HIVE_HOME` と安全なフラグを保持）
- コマンドパレットアクション：**Hive: Open Split Pane**（`hive_split`）、**Hive: Resume Thread…**（`rex.ui.pick` によるスレッド選択 `hive_resume`）、**Hive: Open Workspace Tab**（`hive_workspace`）、**Hive: New Worktree Session…**（`hive_worktree`）、**Hive: Ask About Focused Pane…**（`hive_ask_pane`）
- `Option+Cmd+H` で入るワンショット Key Mode `hive`（`n` 分割起動、`r` スレッド再開ピッカー、`w` ワークスペースタブ、`t` worktree、`a` フォーカス中ペインについて質問、`q`/`Esc` 終了）

### CI 失敗やレビュー指摘を担当に戻す

PR のブランチで会話を始めた後に `/pr watch --fix` を実行すると、対象の PR を自動検出し、現在のスレッドに修正を依頼します。同じプロジェクトの別の担当に送る場合は `/pr watch PR_URL --fix --owner THREAD_ID --max-attempts 2` を使います。監視は親スレッドが行い、親が委任した子にも修正を依頼できます。

Hive は担当の作業先のブランチとコミットが PR の先頭と一致することを確認し、失敗したチェックや未解決の指摘を渡します。担当が処理中なら次の確認まで待ちます。解決済みや古くなった行コメントは除外します。担当にはローカルでの修正とテストを依頼し、以降の確認で CI の成功を記録します。修正依頼は既定で 3 回までです。監視によって公開やマージの権限が追加されることはありません。

`/pr check WATCH_ID` ですぐに確認し、`/pr status WATCH_ID` で担当・試行回数・検証結果を表示します。停止は `/pr unwatch WATCH_ID` です。修正モードには、CI とレビューを読み取れる認証済みの `gh` が必要です。`--fix` を省くと通常の通知になります。

サーバーは `HIVE_HOME`（既定は `~/.hive`）ごとに 1 つで、起動中は 2 分ごとに確認します。自動起動したサーバーは待機時間が 30 分に達すると終了します。継続監視には `hive serve` または常駐サービスを使います。`HIVE_NO_SERVER=1` の場合は手動で確認してください。

---

## アーキテクチャと品質基準

- **Go 1.27.5 標準ライブラリのみ**：[`internal/architecture/boundary_test.go`](internal/architecture/boundary_test.go) によりレイヤー依存方向と外部依存ゼロをテストで強制。
- **検証体制**：
  - `make unit` / `make coverage-unit`：コアパッケージの全体と個別の両方で **95% 以上のステートメントカバレッジ**を必須化。
  - `make contract`：インメモリ実装と永続ディスクジャーナル実装の双方で契約テストを実行。
  - `make race`：全テストを race detector 付きで実行。
  - `make vet && make build`：警告ゼロ・単一バイナリ（`CGO_ENABLED=0`）。

---

## ライセンス

[BSD-3-Clause](LICENSE)
