# hive の使い方

[README](../README.md) · [会話を引き継ぐ](#会話を引き継ぐ) · [メモ](#メモの保存と共有) · [並行実行](#並行実行) · [CLI の更新](#cli-の更新) · [保存先](#保存先と注意点)

## CLI の選択

`hive providers` は各 CLI の実行ファイルを探して、見つかったパスを表示します。使う CLI だけをインストールし、認証が必要な場合はその CLI でサインインしてください。ログイン状態は `hive providers` では確認できません。

`hive providers --verbose` は、hive が各 CLI に接続するときに使える機能と権限の一覧も表示します。`--json` では `installed` と `capabilities` を別々に返します。未導入でもアダプタの対応範囲は分かります。どちらも CLI を起動しないため、手元のバージョンが実際に受け付けるかどうかは、実行するときに確認します。

次の表は、確認ありの `default` モードでの動作です。対話セッションは既定で DANGEROUS モードで始まります（[権限を選ぶ](#権限を選ぶ)）。

| CLI | `--provider` の値 | hive からの利用範囲 |
| --- | --- | --- |
| Codex | `codex`（既定） | `read-only` と `on-request` で起動。単発のコマンド実行・差分を確認できた変更を個別に確認 |
| Claude Code | `claude` | `default` モードで起動。ツール使用の問い合わせに個別に回答 |
| Antigravity | `agy` または `antigravity` | ACP で接続。今回限りの許可・拒否に対応 |
| Pi | `pi` | 既定は会話のみ。hive の MCP を選んだ場合も既定では組み込みツール・拡張を無効化 |

### Pi で認証不要のローカルモデルを使う

Pi の `~/.pi/agent/models.json`（`PI_CODING_AGENT_DIR` 指定時はその直下）にカスタムプロバイダを登録します。
次はポート 8080 で動く OpenAI 互換サーバーに接続する例です。
既存の設定がある場合は `providers` に項目を追加し、ポートとモデル ID を実際の値に合わせてください。

```json
{
  "providers": {
    "local": {
      "api": "openai-completions",
      "baseUrl": "http://127.0.0.1:8080/v1",
      "models": [{"id": "demo"}]
    }
  }
}
```

```sh
hive providers --models --provider pi --refresh
hive --provider pi --model local/demo
```

対話中は `/model pi/local/demo` で選択できます。
Pi のモデルを `プロバイダ名/モデルID` で指定した場合は、Pi が同じ組み合わせを返したときだけ本文を送ります。
認証情報のない `localhost`、`127.0.0.1`、`[::1]` 宛てのカスタムプロバイダで、モデルを明示してください。
対象の API は `openai-completions`、`openai-responses`、`anthropic-messages` です。
Pi が空のキーを受け付けないため、一時設定に固定値 `hive-local` を渡します。
サーバーにはこの値が認証ヘッダーとして届く場合があります。
元の認証ファイルは変更しません。
一時設定には Pi の通常の設定ファイルや拡張機能を読み込みません。
拡張機能だけが提供するモデルは一覧に出ません。

### 起動と再開

```sh
hive                          # 今のディレクトリで新しい会話
hive -c                       # このプロジェクトの直近の会話を再開
hive -c --history-budget 32000 # この端末で引き継ぐ履歴の上限を増やす
hive --resume                 # 一覧から番号か ID で選択
hive resume --last            # 直近の会話を再開
hive resume --all             # ほかのプロジェクトも一覧に含める
hive -r auth -p '続けて'       # ID またはタイトルを指定して1回だけ送信
hive --provider claude -m sonnet
git diff | hive -p            # 標準入力を本文として渡す
```

`-c` は `--continue`、`-r` は `--resume`、`-p` は `--print` の短縮形です。`-C パス` で作業先を指定できます。再開の対象は hive で記録した会話です。アーカイブ済みの会話は除き、更新時刻順に並べます。同名の会話は一覧から選びます。非対話時は ID で区別してください。`--fork-session` を再開時に付けると、新しい会話に分岐します。

### モデルを選ぶ

対話中に `/model` を開くと、CLI を横断して候補を検索できます。`carbon`、`Gemini 4 Carbon`、`fable` のように入力し、矢印と Enter で選んでください。Esc で取り消しても現在のモデルと自動振り分けの状態は変わりません。入力補完と `/team set` も同じ一覧を使います。

```text
/model agy/gemini-4-carbon    # Carbon に固定
/effort low                   # モデルを変えずに推論レベルを変更
/model claude/fable           # Claude Code の Fable に固定
/effort                       # 対応レベルの一覧から選択
/effort default               # 手動指定を解除
/team set coding agy/gemini-4-carbon medium
/orch on                      # 自動振り分けを再開
```

モデルだけを指定すると、そのモデルで使える手動設定を引き継ぎます。非対応と分かっているレベルは解除し、画面に通知します。`/model Default` では CLI にモデル名を渡しません。`/model pi/接続先/モデルID` のように一覧にない ID も指定できます。番号入力の端末では 1〜4 で CLI を切り替え、5 でその CLI の既定、6 以降でその CLI のモデルを選びます。10件ずつ `n` と `p` で移動し、空欄で取り消します。

```sh
hive providers --models                           # 今のプロジェクトの既定 CLI
hive providers --models --provider claude          # オフラインで確認
hive providers --models --provider codex --refresh --json
```

対話画面では最初に同じ CLI・プロファイルで前に取得した一覧か、同梱の候補を表示します。以下のタイミングでバックグラウンド更新します。

- 起動時とその後 1 分ごとに、実行ファイルやリンク先の変更と前回の取得時刻を確認します。一覧がない時、変更を検知した時、前回の取得から 1 時間たった時に CLI に問い合わせます。常駐の `hive serve` と `hive up` も既定の設定で確認します。
- `/model`、`/team`、`/team list` を開くと、時間にかかわらず有効な各 CLI に問い合わせます。モデルの直接指定や `/team set`、`/team use` では該当する CLI のみを対象にします。入力中の検索語と、一覧に残っている選択項目を維持します。
- 同じ CLI・プロファイルへの同時の問い合わせはまとめます。取得エラー時は 5 分後、候補が 0 件の場合は 1 時間後に再試行します。CLI 自身が外部に問い合わせることがあります。モデルに依頼は送りません。

`HIVE_MODEL_AUTO_REFRESH=0 hive` で自動更新を止められます。常駐サーバーの自動更新を止める場合も、起動時に同じ環境変数を設定してください。`hive providers --models` は `--refresh` を付けない限り保存済みの一覧か同梱の候補だけを読みます。

最新の結果を待つには `/model --refresh`（現在の CLI）、`/model --refresh agy` や `/model --refresh claude`（指定の CLI）を使います。更新後の選択画面を Esc で閉じれば、一覧だけが更新されます。候補は利用契約や現在のログイン状態を保証しません。

更新できない場合も以前の候補を表示します。`--json` の各候補の `efforts` は選択可能な推論レベルを表します。空配列は調整不可、フィールドの省略は情報なしを意味します。自動処理では `--json` の `refresh` が `updated` か確認してください。`source` は `bundled`（同梱）か `cache`（取得済み）です。ログイン先を同じディレクトリで変更した場合は、一覧を更新してください。

### CLI とモデルの初期設定

[共通指示と同じ設定ファイル](#全-cli-に共通の指示を渡す)に、CLI、モデル、権限、引き継ぐ履歴の上限を指定できます。次の例では通常は Codex を使い、`/absolute/path/to/project` で新しい会話を始めるときだけ Claude Code を選びます。

```json
{
  "defaults": {
    "provider": "codex",
    "history_budget": 16000,
    "providers": {
      "claude": {
        "model": "sonnet",
        "models": { "sonnet": "普段の作業", "opus": "レビュー用" },
        "permission_mode": "default"
      }
    }
  },
  "projects": {
    "/absolute/path/to/project": {
      "provider": "claude",
      "history_budget": 32000,
      "providers": {
        "claude": { "model": "opus" },
        "pi": { "enabled": false }
      }
    }
  }
}
```

- 新規の会話では起動引数、プロジェクト、全体、組み込みの順に各項目を決めます。`providers` のキーは `codex`、`claude`、`agy`、`pi` です。モデルと権限は選んだ CLI の設定だけを使います。`bypassPermissions` は設定ファイルに保存できません。
- `models` には追加したいモデル ID とその表示名を書きます。すでに候補にある ID は表示名だけを上書きします。プロジェクト側の同じ ID の設定を優先します。各スコープで CLI ごとに64件までです。
- 再開時は会話に保存した CLI とモデルを使います。`/new` は今の CLI で新しい会話を開きます。保存した権限は分岐・委任・`/clear` では使わず、プロジェクトで設定した権限にも切り替えません。
- `history_budget` は 1,024〜64,000 バイトです。`/status` に上限と適用元を表示します。`--history-budget` を付けると、その端末での送信に優先します。
- `enabled: false` で、そのプロジェクトの会話から該当の CLI への新しい送信を止めます。待機中の依頼も実行時に再確認します。実行中の依頼は続きます。設定を読み込めないときはすべての項目が初期値に戻るため、端末自体の利用制限には使えません。

### 作業の進み具合を確認する

`hive --verbose` を使うと、作業の開始と結果に加えて、CLI が通知したコマンドや対象パス、コマンドの出力を標準エラーに表示します。`hive --verbose -p 'テストを実行して'` でも同じです。**表示内容に秘密が含まれる場合があります。** 出力は 1 回 4,096 バイト、1 ターン合計 65,536 バイトを上限に切り詰めます。コマンド本文はこの上限に含めず、全文を表示します。通知がない操作は表示できません。

- `/status` と `hive thread status ID` で、同じサーバーが実行している作業の件数や承認待ち・回答待ちを確認できます。
- 対話画面では、実行したコマンドを全文表示します。1 行に収まらないコマンドや複数行のスクリプトは、`● Bash` の下に装飾の `│` を付けず元の改行のまま表示するため、そのままコピーできます。
- `/history` では、各ターンの操作と結果、実行したコマンドの全文、推論の出力を発生順に確認できます。操作の記録は 1 ターン 256 件までです。コマンド以外は `Edit(main.go)`、`hive · memory_read (MCP)` のような短い見出しだけを記録し、ディレクトリ、検索語、ツールの出力は保存しません。
- **コマンドに直接書いたパスワードやトークンも、そのまま `~/.hive` に残ります。** コマンドと推論の保存量は、1 ターンにつきそれぞれ JSON に変換した状態で 1 MiB までです。超えた場合は `/history` に表示します。
- 推論の内容は CLI が返した範囲です。Claude Code と Codex は要約を返し、Codex は見出しだけの場合や何も返さない場合があります。`/thinking off` で、実行中と `/history` の推論を隠せます。隠している間も保存は続きます。
- 推論は段落ごとに空行で区切ります。Claude Code が作業の合間に推論と一緒に返す短い経過報告は、推論と同じ色のまま下線を付けます。装飾のない出力では見出しが `progress` になります。CLI の出力から見分けられない場合は、通常の推論として表示します。
- 委任先のコマンドと推論は、委任先のスレッドの履歴に残ります。`hive thread show --verbose ID` で確認できます。`/context`、別のモデルへの引き継ぎ、リモート接続の応答には、コマンドの全文も推論も含めません。
- この機能より前のターンには、コマンドの全文と推論の記録がありません。
- 以前の履歴で操作名が残っていない場合は、連続した成功を種類別の件数にまとめ、失敗や中断を元の順序で表示します。`hive thread show --verbose ID` では一件ずつ確認できます。
- Hive 内でホイールを上に回すと、直近の出力を色付きで読み返せます。ドラッグした範囲をコピーすると、色の指定を除いた文字だけが入ります。`Esc` で最新の表示に戻ります。端末標準の選択とスクロールを使う場合は `HIVE_COPY_ON_SELECT=0` を指定します。
- `hive -c` で進行中の会話を開いた場合、`--verbose` でも別端末で実行中のコマンド本文や出力は表示しません。`--json` では確定した記録だけを返します。

端末ごとに環境変数 `HIVE_ACTIVITY` で通常の表示量を選べます。色を使える対話画面の既定は `all`、それ以外は `failures` です。`--verbose` が優先します。どの設定でも承認、質問、ターンの失敗は表示します。

| 値 | 送信中の表示 |
| --- | --- |
| `all` | 全作業の種類と状態。対話画面ではコマンドの全文と推論も表示。コマンドの出力は非表示 |
| `failures` | 失敗・拒否・中断・結果不明の作業 |
| `none` | 作業を隠し、応答を逐次表示 |
| `final` | 作業を隠し、応答が確定してから表示。最終回答の範囲を確認できた場合はその部分だけを表示 |

`final` でも、CLI が最終回答の区切りを返さなかった場合や失敗・中断時は応答の全文を表示します。`/history` と `--json` は途中の発言も含む記録を確認できます。

### 推論を翻訳する

`/language ja` を実行すると、次のターンから、実行中に届いた推論を日本語に翻訳して表示します。既定は `none`（翻訳なし）です。`/language` だけを入力すると、現在の設定と選べる言語を表示します。

- 選べる言語は `ja`、`en`、`zh`、`ko`、`es`、`fr`、`de`、`pt` です。選択は[共通指示と同じ設定ファイル](#全-cli-に共通の指示を渡す)の `defaults.language` に保存します。`projects` に `language` を書くと、そのプロジェクトではその値を優先します。`none` も指定できます。
- 翻訳は作業と並行して進みます。原文をすぐに表示し、翻訳ができ次第、その場で原文と置き換えます。
- 原文がすでに画面の外へ流れたときは置き換えられません。その場合と、対話画面以外（`hive "質問"` など）では、翻訳を `thinking (Japanese)` の見出しで後から表示します。画面の幅や高さを変えたとき、承認や質問に文字で答えたときも、それより前の推論は同じ扱いです。
- 後から表示する翻訳は、返答の途中や後ろには出しません。また、ターンが終わると残りの翻訳をやめます。そのため、最後の返答の直前に届いた推論は、原文だけになることがあります。
- 日本語など、文字の種類で見分けられる言語では、すでにその言語で書かれた部分を翻訳しません。スペイン語、フランス語、ドイツ語、ポルトガル語は見分けられないため、すべて翻訳します。
- 翻訳には `fast` ロールのモデル（既定は `claude/haiku`）を使います。`/team set fast codex/gpt-6-luna low` のように変更できます。**作業を担当する CLI とは別のプロバイダに推論を送信する場合があります。** 認証情報を含むと判定した推論は送信しません。手元のモデルで翻訳する方法は[次の節](#手元のモデルで翻訳する)にあります。
- トークンを消費します。使用量は `/usage` に含めません。
- 翻訳に 2 回続けて失敗すると、そのターンでは翻訳をやめ、理由を表示します。
- 常駐サーバーが古い版のままだと設定できません。サーバーは、実行中のターンがなくなった時点で新しい版に切り替わります。
- 履歴には原文だけを保存します。`/history` と、色を使わない出力では翻訳しません。`hive thread send` や `hive -p --resume` のように、プロジェクトを指定せず既存の会話へ送る場合も翻訳しません。

#### 手元のモデルで翻訳する

[PLaMo 3 Translate](https://huggingface.co/pfnet/plamo-3-translate-2b-GGUF) の GGUF ファイルを指定すると、推論を外部に送信せずに翻訳できます。トークンも消費しません。

```sh
brew install llama.cpp
hf download pfnet/plamo-3-translate-2b-GGUF plamo-3-translate-2b-Q4_K_M.gguf --local-dir ~/models
```

```text
/language ja
/language local ~/models/plamo-3-translate-2b-Q4_K_M.gguf
```

- 指定時に短い文を翻訳し、成功した場合だけ保存します。`/language local off` で `fast` ロールに戻ります。`/language local` は現在の設定を表示します。
- 選択は `$HIVE_HOME/userdata/translator.json` に保存し、すべてのプロジェクトに適用します。
- 最初の翻訳で hive が `llama-server` を起動します。通信には利用者だけが開けるディレクトリの Unix ソケットを使い、ネットワークのポートは開きません。5分間使わなければ終了し、次の翻訳で起動し直します（M5 で約2秒）。hive が終了したときも `llama-server` を残しません。
- 手元のモデルで失敗しても、`fast` ロールには切り替えません。原文をそのまま表示します。ターンの途中で `off` にした場合も、そのターンの推論は送信しません。
- `pt` には対応していません。日本語は常体で訳します。
- 2B の Q4_K_M は約1.8GBのファイルで、動作中は約2.5GBのメモリを使います。hive の開発中の推論60件を M5 の MacBook で日本語に訳した比較では、待ち時間は `claude/haiku` と同程度でした（中央値は2.0秒と2.8秒）。一方、意味を取り違えた訳は13件あり、`claude/haiku` の3件より多くなりました。正確さを優先するなら既定のまま使ってください。
- モデルは hive に含まれません。**業務での利用には PFN への事前登録などの条件があります。** [PLaMo Community License](https://plamo.preferredai.jp/info/plamo-community-license-ja) を確認してください。

### 計画を依頼する

Codex と Claude Code では、`/plan` で次の依頼から計画モードを使えます。`/plan 本文` と書けば、そのまま計画を依頼できます。

```text
/plan 読み込みが遅い原因を調べ、変更案を出して
テスト方針も加えて
/permissions default
提案の最初の変更だけ実装して
```

端末からも指定できます。

```sh
hive --provider claude --permission-mode plan -p '検索機能の実装計画を立てて'
hive -c -p '既存データの移行手順は？'
hive -c --permission-mode default -p '計画に沿ってテストを追加して'
```

- `plan` は会話に記録され、再開・分岐・巻き戻し・作業先の移動でも継続します。`/clear` は通常の新しい会話に戻ります。計画だけを扱う間は権限の既定値を引き継ぎません。計画を終えるときは、`/permissions default` などの権限を明示します。いずれの選択も次の送信で記録されます。
- 計画中も質問に回答できます。hive は操作の承認、別の CLI への委任、外部 MCP の中継、依頼によるメモの更新を止めます。読み取りの設定は維持します。キューに入れた依頼で計画を解除することはできません。
- Codex は読み取り専用のサンドボックスと [app-server](https://developers.openai.com/codex/app-server/) の実験用の計画機能を使います。計画の実行中はフック、プラグイン、アプリ、スキルによる MCP の自動導入を無効にし、設定にある外部 MCP をスレッドごとに停止します。CLI から対応を確認できないときは送信しません。Claude Code は [plan モード](https://code.claude.com/docs/en/permission-modes) で組み込みツールを `Read`、`Glob`、`Grep`、`AskUserQuestion` に絞ります。計画モードだけで、端末上のすべての書き込みを防げるわけではありません。

### 権限を選ぶ

対話セッション（`hive`）は、既定でセッション全体が **DANGEROUS モード**（`bypassPermissions`）になり、確認を省いて実行します。次の場合は既定の DANGEROUS になりません。

- 計画モード、または起動時に権限を指定した場合（`--permission-mode default`、`--auto` など）
- `~/.hive/userdata/settings.json` の全体設定かそのプロジェクトの設定で、いずれかの CLI に `permission_mode` を指定している場合（`"default"` を含む）。会話の途中で CLI が切り替わるため、1つでも指定があれば全 CLI に適用します。設定ファイルを読み込めない場合も同じです
- `default` 以外の権限が保存されたスレッドを再開した場合
- `bypassPermissions` に対応していないプロバイダの場合
- 管理ポリシーに `defaults.permission_mode` があるか、`max_permission` が `bypassPermissions` より弱い場合

`hive -p`・`exec`・`thread`・キュー・スケジュール・Webhook・リモートなどの非対話実行は、従来どおり `default` です。

対話中の `/permissions` で現在の選択と使えるモードを確認します。確認ありへ戻すなら `/dangerous off` または `/permissions default`、Codex で作業先の修正を許可するなら `/permissions workspace-write` と入力してから依頼を送ります。起動時や `thread start`・`send` でも指定できます。

```sh
hive --permission-mode default
hive --permission-mode workspace-write
hive --provider claude --permission-mode acceptEdits
hive -c --permission-mode default -p '変更箇所をレビューして'
```

| モード | 選べる CLI | 動作 |
| --- | --- | --- |
| `default` | すべて | 上の表の初期設定に戻す |
| `workspace-write` | Codex | [サンドボックス](https://developers.openai.com/codex/concepts/sandboxing/)内でファイル編集やローカルコマンドを許可。範囲外の要求は手動確認の対象 |
| `acceptEdits` | Claude Code | [作業先の編集などを許可](https://code.claude.com/docs/en/permission-modes)。CLI が確認を求めた操作には個別に回答 |
| `auto` | Codex、Claude Code | 対象になる要求を各 CLI が自動審査。Codex では `workspace-write` と `auto_review` を使用。利用可否は CLI の設定や契約にも依存 |
| `bypassPermissions` | すべて | 確認を省く強い権限を使用（`/permissions bypassPermissions` は**今回の依頼だけ**、DANGEROUS モードはセッション中継続）。Codex はサンドボックスを解除、Claude Code と [Antigravity](https://antigravity.google/docs/cli/permissions/) は確認を省くモードを指定、Pi は組み込みツールを有効化 |

Codex がファイル変更を求めると、同じ実行の差分を `│` 付きで表示します。最新の差分が不明な場合、64 KiB を超える変更通知、作業先の外を指すパス、ディレクトリへの継続的な権限要求は拒否します。パスの判定は文字列上の範囲を確認するもので、シンボリックリンクの先まで調べる機能はありません。

`bypassPermissions` はコマンド実行やファイルの変更を確認なしで許すため、実行環境と依頼内容を信頼できる場合だけ使用してください。プロバイダが追加の確認を求めた場合、hive は自動で許可しません。委任の確認やメモの書き込み権限は別に扱います。

成功した依頼の権限は同じ会話・CLI・設定先で引き継ぎます。単発の `/permissions bypassPermissions`、キューでの実行、失敗や中断の後は `default` に戻ります。一方、セッション全体の DANGEROUS モードが有効な間は、`/new`・`/clear`・`/worktree`・`/scratch`・`/resume`・`/rewind`・`/fork`・`/bg` の後も維持されます（ただし計画モードのスレッド、設定ファイルに権限指定がある新しい会話、非 `default` 権限が保存された再開スレッドには引き継ぎません。`/dangerous off`・`/permissions default`・`Shift+Tab` で解除した後は自動で再有効化しません）。キューの項目は登録時に明示されたモードだけを使い、DANGEROUS モード中でも `bypassPermissions` は付与しません（`/queue add` や `/busy queue` は権限指定なしで登録され、`/steer` は権限を持たずに送信されます）。実行中の入力欄に打ち込んだ依頼はキューの項目ではなく、実行が終わった後にその時点のモードで通常の送信として実行します。単発の `/permissions bypassPermissions` は対話中のキュー・追加指示には適用できません。

### 長い作業の方針を確認する

対話モードでは、最初の依頼から Persistent Guardian が**作業の方針**を作ります。
事前に `/goal` を実行する必要はありません。
後から作業範囲や制約が変わると、理由とともに修正案を表示することがあります。

たとえば、次のように依頼します。

```text
使用量画面の表示崩れを直して。テストも追加して。push は禁止。
```

作業の途中で、次の依頼を追加したとします。

```text
操作ガイドの docs/usage.md も更新して。
```

この場合、修正案の一例は「使用量画面の表示崩れを直し、テストを追加し、操作ガイドも更新する。push は禁止。」です。
新しい依頼はその場で優先されます。
保存した方針は、修正案を採用するまで変わりません。
保留できる修正案は一つです。採用または却下すると、次の依頼から見直しを再開します。

| コマンド | 動作 |
| --- | --- |
| `/goal` または `/goal status` | 現在の方針と保留中の修正案を表示する |
| `/goal accept` | 待機中に修正案を採用する |
| `/goal reject` | 待機中に修正案を取り下げ、現在の方針を維持する |
| `/goal set <方針>` | 初回送信前または待機中に方針を手動で設定する |
| `/goal check` または `/goal check git push` | 直近の手順または指定した作業案を点検する |
| `/goal clear` | 方針と修正案を消し、その会話での自動策定を止める |

方針と保留中の修正案は、`/compact` による文脈の圧縮や `--resume` による会話の再開後も残ります。
会話を新しくしたとき、巻き戻したとき、別のプロジェクトに移したときは引き継ぎません。
分岐先や委任先の会話にもコピーしません。

方針の作成や見直しには、読み取り専用の `planner` が依頼文と現在の方針を使います。
最初の方針は作業と並行して作るため、作業の開始を待たせません。作業が先に終わった場合は、方針ができてからターンを完了します。
作業中に届いた追加指示は、作業を担当するモデルへの配信を確認した時点で見直しを始め、ターンの最後に反映します。
策定者が応答できない場合は、初回だけ依頼文から方針を作ります。長い依頼では冒頭と末尾を使います。
`/orch off` でも別途モデルを呼び出すため、追加のトークンを消費します。
策定者のトークン数を取得できたときは、`/usage` で同じセッション内の別の呼び出しとして集計します。
本体とは別のプロバイダに送信する場合があります。
依頼文や方針は履歴に残るため、認証情報を含めないでください。

エージェントが `update_steps` で計画を更新すると、作業中と未着手の手順を方針と照合します。
たとえば push 禁止の方針に対して `git push` を予定すると警告します。
同じターンで未完了の手順が一覧から消えたときも、計画の変更を確認するよう促します。
日本語と英語の表現やファイル名などを手掛かりにするため、見落としや誤検知があります。
警告や修正案によって作業が止まったり、権限が付与されたりすることはありません。

`/persistent off` と起動時の `--no-persistent` は、方針の自動策定、点検、承認への助言を無効にします。
保存した方針は残るので、`/persistent on` で再開できます。
`/persistent status` で動作状態を確認できます。
通常は承認が必要な操作に対して Guardian が判断の参考を表示します。
起動時に `--persistent` を明示すると、判定できた要求を自動で許可・拒否し、残りを手動承認に回します。
`/persistent rule <指示>` は対話セッション内の承認審査用ルールを追加します。
同じ画面で会話を切り替えてもルールは有効です。
バイナリの自動再読み込み後はルールを復元できないため、Guardian の自動判定も解除します。

### 最初の会話

信頼できるプロジェクトのディレクトリで `hive` を実行します。`hive /path/to/project` で作業先を指定することもできます。**本文を送ると選択中の CLI が実際に動き、契約に応じて利用量が発生します。**

たとえば、次の各行を対話画面で順に入力します。最初の回答を待ってから `/model claude` に切り替えます。

```text
このプロジェクトで、利用者の入力を最初に処理するファイルを教えて。
/model claude
先ほど挙がったファイルを確認し、入力チェックに漏れがないかレビューして。
/usage
/exit
```

回答が長すぎるときは行末まで破棄します。回答待ちの途中で依頼が取り消され、前の入力を破棄する案内が出たときは、Enter を押してから次の入力を始めてください。

対話画面で承認要求が出たときは、内容を確認して `yes` と入力するとその操作だけを許可します。Claude Code の場合、`no` または空欄で拒否します。それ以外の文は拒否の理由として Claude Code に渡します。たとえば「今回は差分を見せるだけにして」と返せます。秘密情報は入力しないでください。非対話・バックグラウンド実行での承認要求は拒否します。CLI 自身の設定で既に許可されている操作は、hive に確認が届かず実行される場合があります。

### 作業中の質問に答える

[Claude Code の AskUserQuestion](https://code.claude.com/docs/en/agent-sdk/user-input) と [Codex の requestUserInput](https://developers.openai.com/codex/app-server/) が届くと、送信した端末に質問と選択肢が表示されます。委任先の質問には依頼先も表示します。

- 選択肢は番号で答えます。複数選べるときは `1,3`、自由記述が選べるときは `=別の案` のように入力します。選択肢がない場合はそのまま入力できます。
- Codex は外部アプリの操作確認にもこの形式を使います。選択後に内容を確認し、送信してよければ `yes` と入力します。秘密入力の指定がある質問と回答待ちを必要としない通知には回答しません。
- 空欄でその組の全質問を辞退します。非対話・バックグラウンド実行・別端末からの閲覧では回答できません。回答は履歴に個別に記録しませんが、CLI が応答に引用すると会話の一部として残ります。

### 対話中の操作

| やりたいこと | 対話画面での操作 |
| --- | --- |
| 新規スレッドで始める | `/new`、`/new pi` |
| 会話を探して開く | `/resume` または `/resume ID` |
| ファイルを添付する | `/mention パス`。`/mention` で一覧、`/mention --show 1` で内容を表示 |
| 履歴や使用量を見る | `/history`、`/usage`、`/usage --refresh --all` |
| 手元でコマンドを実行して結果を添付する | `! git status --short`、`/shell [--show N\|--remove N\|--clear]` |
| 次の発言の送信先を変える | `/model agy`、`/model モデル名`。既定のモデルに戻すには `/model Default` |
| 変更後に自動でチェックする | `/check on`、`/check on make vet`、`/check off`。[詳細](#変更後に自動でチェックする) |
| プロジェクトのメモを確認・共有する | `/memory list`、`/memory on`、`/memory off` |
| 過去の会話を次の発言に含めない | `/clear` で画面を消し、同じ作業先で新しい会話を始めます。以前の会話には `/resume` で戻れます |
| `/` で始まる本文を送る | 先頭にもう一つ `/` を付ける |
| 操作を確認する・終了する | `/help`、`/help all`、`/exit` |

実端末での対話中は、次の入力補助と表示が自動で有効になります（パイプ出力や `NO_COLOR=1` ではカラー装飾を無効化します）。

- **ステータスバー**には、現在の CLI とモデル、権限、ブランチ、コンテキスト使用率、利用枠、添付やメモの件数、送信待ちの件数を表示します。
- **リアルタイム・ポップアップ**: `/` を打つとコマンドと説明の 2 列メニュー、`/mention ` や `@` を打つとワークスペースのファイルと委任先（`@codex`、`@claude`、`@agy`、`@pi` 等）のファジー検索、`Ctrl+R` で履歴のインクリメンタル検索ポップアップが表示されます（`↑` / `↓` で選択、`Tab` / `Enter` で確定、`Esc` で閉じる）。
- **ライン編集と履歴**: `↑` / `↓`（`Ctrl+P` / `Ctrl+N`）で入力履歴や再開したスレッドの過去プロンプトを呼び出せます。`←` / `→`、`Ctrl+A` / `Ctrl+E`、`Alt+B` / `Alt+F`、`Ctrl+W` / `Ctrl+U` / `Ctrl+K`、`Ctrl+L`（画面再描画）に対応しています。
- **複数行入力と長文ペースト**: `Alt+Enter`、`Shift+Enter`、行末の `\` + `Enter` で改行できます。ブラケットペーストで 4 行以上または長文を貼り付けると `[Pasted #1: N lines]` として入力欄をコンパクトに保ち、送信時に全文を展開します。
- **選択オーバーレイ**: 承認要求（`y` / `n` / `r`）や質問（数字キー・`↑` / `↓` + `Enter`）、`/permissions` の権限モード選択をカード型オーバーレイから操作できます。`/resume` と `/model` も `↑` / `↓` と文字入力で絞り込めます。
- **Auto / Dangerous モード**: 対話セッションは既定で DANGEROUS モード（確認プロンプトをスキップ）で起動します。解除は `/dangerous off`・`/permissions default`・`Shift+Tab`（起動時は `--permission-mode default`、恒久的には `~/.hive/userdata/settings.json` の `defaults.providers.<cli>.permission_mode: "default"`）で行えます。`/auto`（または `--auto`）でプロバイダの自動審査モード、`/dangerous`（または `--dangerous` / `--dangerously-skip-permissions`）で DANGEROUS モードを切り替えられ、`Shift+Tab` でも `default → auto → dangerous → plan` を順に巡回できます。なお、DANGEROUS モード中でもキュー項目には `bypassPermissions` は付与されません。
- **Effort（推論の強さ）とロール別オーケストレーション（既定 ON）**:
  - `hive` を `--provider` / `--model` / `--no-orch` なしで起動すると、t3code に倣ったロール別の自動ルーティング＆自律委任が既定で有効になります（`/model` で固定モデルを選んだ場合や `--no-orch` 指定時は固定モードに切り替わります）。
  - `/effort` または `--effort` の手動指定がロールの既定値に優先します。自動振り分けで非対応モデルが選ばれた回は、そのロールの設定を使います。Claude Code は `--effort`、Codex は `turn/start` の `effort`、Pi は `--thinking` を使います。Codex で対応するモデルには `ultra` や `persistent` も表示されます。
  - Antigravity はモデルと推論レベルを別々に指定します。以前の `gemini-4-carbon-high` も `gemini-4-carbon` と `high` として読み込めます。明示した推論レベルが優先されます。
  - 既定の8ロールは `orchestrator`・`compactor`・`planner`・`review` が `codex/gpt-6.3-astra`（xhigh）、`coding` が `agy/gemini-4-neon`（high）、`writer` と `search` が `agy/gemini-4-hydrogen`（それぞれ medium と low）、`fast` が `claude/haiku`（low）です。
    `planner` は既定で `orchestrator` のモデル、推論レベル、フォールバックを継承し、`/team set planner claude/haiku low` のように個別に設定できます。
  - 利用枠が 95% 以上・上限停止中・未導入・無効な CLI は、送信前および実行時に自動でフォールバック先へ切り替わります。
  - 単独の依頼は `delegate_task`、独立した複数の依頼は `spawn_agent` で最大 8 件まで並列に実行できます。
    子ごとに `effort` を指定でき、`worktree: true` で作業ディレクトリを分けられます。
    子の権限は親の権限が上限です。
    `wait_agents` は最長 30 秒で完了分の結果を返します。
    `running` の子については同じ ID で再び `wait_agents` を呼びます。
    実行中の子の数はスピナーで確認できます。
  - `/team` で編成とフォールバックを確認、`/team set <role> <provider[/model]> [effort]` で変更（`~/.hive/userdata/settings.json` へ自動永続化）、`/team reset` で既定値に復元、`/team use <role>` でそのロールのモデルと推論レベルに固定します。`/orch on` で自動振り分けに戻ります。
- **実行中の操作と下書き**: `/bg 本文` でバックグラウンド実行しつつ、`/steer 本文`（実行ID省略可）・`/queue add 本文`・`/follow`（ライブ追従）・`/stop`（実行ID省略可）で制御できます。`/draft save 本文` で本文と `/mention` 添付を退避し、`/draft pop [番号]` で入力欄へ復元できます（最大100件）。
- **Markdown 表示**は応答中も見出し、表、リンク、箇条書き、コードブロックを整形します。
  コードの行頭に装飾用の `│` は付かないので、複数行をまとめてコピーできます。
  差分や利用枠は色分けし、応答待ちの間はスピナーと端末タイトル（OSC 0）を更新します。

### 変更後に自動でチェックする

ファイルが変わったターンの終わりに、[hk](https://hk.jdx.dev) の `check` フックか任意のコマンドを実行できます。失敗すると、その出力を同じ会話に送って修正を依頼します。初期状態では実行しません。プロジェクトごとに一度許可してください。

```text
/check                # 現在の設定と、見つかった hk の設定ファイルを表示
/check on             # hk check を許可
/check on make vet    # hk の代わりに任意のコマンドを許可
/check off            # このプロジェクトでは実行しない
```

hk は別途インストールします（macOS は `brew install hk`）。動作は hk 2.18.0 で確認しています。

- hk には、前回のチェック以降に変わったファイルだけを渡します。hk の自動修正と stash は使わないため、hk 自体は作業ツリーを変更しません。任意のコマンドにはファイルの一覧を渡しません。
- 修正の依頼は最大3回です。修正のターンでファイルが変わらなかったとき、次の指示を入力したとき、`Ctrl+C` でチェックを止めたときは、そこで終了します。
- hk の設定エラーやコマンドが見つからない場合は、端末に表示するだけで修正を依頼しません。
- 対象は、対話画面で完了を待つ通常のターンです。計画モード、`/scratch`、`/bg`、キュー、追加指示、`hive -p`、`hive exec`、予約タスク、Webhook では実行しません。Git の管理外では使えません。

チェックは**利用者自身の権限**で動きます。各 CLI のサンドボックスや承認の対象にはなりません。エージェントが書き換えたテストや Makefile も、確認を挟まずに実行します。

hk の設定ファイルと、リポジトリ内の `.pkl` ファイルが許可した時点から変わると、実行を止めて再度の `/check on` を求めます。Git が無視する `.pkl` は、`hk.local.pkl` を除いて対象外です。DANGEROUS モードのターンが設定を変えた場合は、その旨を表示して新しい内容で実行します。設定から呼び出す Makefile やスクリプト、リポジトリの外にある Pkl モジュールの変更は検出しません。

許可は `~/.hive/userdata/checks.json` に保存します。

### ファイルや行にコメントを付けて送る

`/mention` で次に送るファイルを選びます。各行番号は1から始まり、範囲には両端を含みます。複数の場所にコメントを付けてから、一度にレビューを依頼できます。

```text
/mention src/server.go#L24-L46 -- 接続を閉じる順番を確認して
/mention src/server_test.go#L17 -- このテストで検出できる？
/mention
/mention --show 1
エラーが起きたときの動作と不足しているテストを教えて
```

`/mention --remove 2` は一覧の2件目、`/mention --clear` はすべての添付を外します。選択後のファイル変更は反映されません。更新したいときは一度外して追加してください。受理した依頼の添付は次の依頼に持ち越しません。`/clear`、`/new`、別の会話を開く操作でも選択を解除します。

```sh
hive -p --file 'src/server.go#L24-L46 -- 終了処理' --file src/server_test.go 'レビューして'
hive -c -p --file 'docs/設計 メモ.md' '先ほどの変更と矛盾しないか確認して'
hive thread send --file 'src/server.go#L30' ID 'この行の意図を教えて'
```

- パスは現在の作業先からの相対指定です。会話専用の worktree があるときはその中を参照します。フォルダはパスだけが届きます。`.git`、シンボリックリンク、特殊ファイルには対応していません。
- UTF-8 のテキストを1回100件まで、行番号やコメントなどを含む JSON 全体で64,000バイトまで送れます。長いファイルは行範囲を指定してください。ファイルの大きさは2 GiBまで、コメントは1行4,096バイトまでです。残りの文脈に収まらない場合は送信前にエラーになります。
- キュー、実行中の追加指示、複数モデルの並行比較とは併用できません。新規 worktree や scratch は作業先が決まってから添付してください。
- 選んだテキストは今回の CLI に渡ります。hive は会話にパス・範囲・コメントを記録し、次回の文脈に含めます。添付本文そのものは記録しません。応答やメモが本文を引用した場合は、その引用が残ります。通常のファイル読み取り権限がある CLI は、添付範囲の外も別途読めます。

### ローカルコマンドの結果を次の質問に添付する

待機中に次のように入力すると、hive は作業ディレクトリで非対話の `/bin/sh` を起動します。

```text
! git status --short
この変更のうち、まだ追跡されていないファイルはどれ？
```

1 行目ではコマンドだけを実行し、2 行目の質問に標準出力、標準エラー出力、終了コードを 1 回だけ添付します。
実行時間は最長 2 分です。
`Ctrl+C` で中断すると、結果は添付されません。
長い出力は省略され、形式によっては機密情報がマスクされずに残ることがあります。

- `/shell` で一覧、`/shell --show N` で送信予定の内容を確認できます。
  `/shell --remove N` で 1 件、`/shell --clear` で全件を破棄できます。
- 計画モード中や管理設定で禁止された場合、キューに入れた場合はローカルで実行しません。
- 貼り付けを検出できる端末では、先頭の `!` ごと貼り付けたコマンドを実行しません。
  先に `!` を入力してから本文を貼り付けると、DANGEROUS モードでも実行前に確認します。
- DANGEROUS モード以外では、直接入力したコマンドも実行前に確認します。
- 先頭の `!` を文字として送るには `\!` と入力します。

### 状態と使用量

- `/status` で次の送信先、作業先、実行中の依頼、キューの件数、直近の使用量を確認します。送信前の `/model` の選択と最後に応答したモデルが異なる場合があります。
- ステータスバーには `claude`、`codex`、`agy` の直近の利用枠を表示します。
  5時間枠と週次枠がある場合は両方を表示します。
  表示幅が狭いときは、残りの割合が少ない枠のリセットまでの時間を優先します。
  未取得は `--`、期限切れは `stale` です。
  `/usage --refresh --all` で各 CLI に問い合わせて更新できます。
- `/usage` は開いている会話、`/usage --all` は全体の記録から、CLI と設定ごとに直近の利用量を表示します。新規会話での `/usage` は全体の記録を使います。未取得の値は `?` で表示します。
- 記録には取得時刻を表示します。利用枠が更新されなかった場合は前回の取得時刻を確認してください。
- `/usage` はローカル時刻でリセット時刻を表示し、将来の時刻には残り時間も添えます。
  不明な場合は `unknown` と表示します。
- `agy` は通常の応答で利用枠を返さないため、対話画面で必要に応じてバックグラウンドで問い合わせます。
  自動取得の間隔は最短5分です。
  `HIVE_LIMITS_AUTO_REFRESH=0` で自動取得を止めても、`/usage --refresh --provider agy` で更新できます。

## スレッドを探す・整理する

最初の依頼から端末内で72文字までのタイトルを作ります。一覧の先頭にはピン留めした会話が並びます。通常の一覧は会話本文を読み込みません。

```sh
hive thread list --project .
hive thread list --state running
hive thread search '認可処理'
hive thread search --exact '認可処理の確認'
hive thread rename api-1 '認可処理の確認'
hive thread pin api-1
```

検索は ID、タイトル、プロジェクトのパス、CLI・モデル名、依頼・応答・追加指示の本文を対象にします。通常は大文字小文字を区別しない部分一致です。`--exact` は大文字小文字も含めて1項目の全体が一致する場合に限ります。結果にはスレッドの一覧を返します。`thread retitle ID` で最初の依頼から再生成できます。

| 操作 | 一覧と検索への影響 |
| --- | --- |
| `thread pin ID`、`thread unpin ID` | 先頭に固定、または解除する |
| `thread settle ID` | 通常の一覧から外す。検索に残り、新しい依頼で戻る |
| `thread snooze ID 30m` | 期限まで隠す。RFC3339 の時刻と `forever` も指定可能。作業は続き、新しい依頼・応答・失敗・停止で戻る |
| `thread archive ID` | 通常の一覧と検索から外し、新しい依頼を受け付けない |
| `thread restore ID` | 整理済み・スヌーズ中・アーカイブ中のスレッドを通常の一覧へ戻す |
| `thread undo-state ID` | ピン留め解除・整理済みへの移動・スヌーズ・アーカイブを5秒以内に1回だけ取り消す |

`settle` と `archive` は実行中やキューに依頼が残るスレッドでは使えません。`thread list --state` は `active`、`running`、`pinned`、`settled`、`snoozed`、`archived`、`all` に対応します。対話画面では `/threads archived`、`/search 検索語`、`/rename 新しい名前`、`/snooze 30m` などが使えます。

## 会話を引き継ぐ

**スレッド**は hive が保存する会話です。`hive --continue`、`hive --resume`、対話中の `/resume` はこの会話を開きます。CLI を切り替えても、hive のスレッド ID は変わりません。

```sh
hive thread start --provider codex --request-id review-1 '起動処理を3行で説明して'
hive thread send --provider claude review-1 '説明を検証して、見落としを挙げて'
hive thread show review-1
hive usage review-1
```

`thread start` で指定したリクエスト ID がスレッド ID になります。省略すると自動生成され、`hive thread list` で確認できます。オプションは ID や本文の前に置いてください。

送信後の表示で、今回どの履歴を使ったかが分かります。

| 表示 | 動作 |
| --- | --- |
| `fresh` | 最初の発言、または `/clear` 後の最初の発言として始めます。 |
| `handoff` | 保存した履歴から最初の依頼と直近のやり取りを優先して選び、新しいセッションに渡します。 |

Codex → Claude Code → Codex と戻るときも、途中の会話を含む履歴から引き継ぎます。記録があるターンでは、作業の種類ごとの件数、失敗や中断の件数、最後に開始したコマンドの終了コードも渡します。作業記録からコマンドの中身や出力を送ることはありません。**切り替え先にも過去の発言や回答の一部が送られます。** 共有したくない場合は `/new` でスレッドを分けてください。

- `--history-budget` は引き継ぐ JSON のバイト数の上限です。既定は 16,000、指定範囲は 1,024〜64,000 です。起動時に指定すると、その対話中の送信・分岐・キュー登録に適用します。`/status` で設定を確認できます。モデルの文脈に合わせてさらに減らす場合があります。現在の本文は切り詰めません。直前のやりとりが丸ごと入らないときは、空きがあれば、元の依頼、直前の発言・回答、最後の追加指示の冒頭と末尾を抜粋して渡します。抜粋を使った場合は端末に表示します。`/history` の全文は変わりません。
- `hive usage` は CLI の設定ごとに、最後に終了したターンの使用量と直近で取得できた利用枠を表示します。`?` は未取得です。利用枠が以前の値なら取得時刻を表示します。

### 履歴を圧縮する

会話が長くなったら `/compact` を入力すると、次の送信から、それまでの会話に使う枠を小さくできます。同じ会話・モデル・作業先で続けられます。ターミナルからは `hive thread compact ID` を使います。実行中やキューに待機中の依頼があるときは変更できません。

最初の依頼と直近のやり取りを優先した抜粋を hive が作ります。古い区間の目安は引き継ぎ枠の 4 分の 1 で、上限は 4,096 バイトです。枠が小さいときは、圧縮後に交わした直近のやり取りを優先します。短い会話は全文が入ることもあります。`hive thread compact` と `/compact --boundary` では CLI を起動せず、モデルの利用量は発生しません。対話画面の `/compact` と自動圧縮では、`compactor` ロールのモデルが要約を作ります。

- 対話画面では、文脈の使用率が 80% に達すると、ターンの後に自動で圧縮します。使用率を取得できる Codex、Antigravity、Pi が対象です。圧縮は裏で進むため、その間も次の依頼を入力できます。送信した依頼は圧縮が終わってから始まります。待っている間に `Ctrl+C` を押すと、圧縮を取りやめて依頼を始めます。`/exit` で終了した場合も圧縮を取りやめます。
- `/status` に圧縮の区切りを表示します。何度圧縮しても `/history` には元の履歴が残ります。
- 会話を分岐すると、その区切りを含む場合だけ圧縮位置を引き継ぎます。`/clear`、プロジェクトの移動、巻き戻しの後は解除します。
- 圧縮は古い内容の共有を止める操作には使えません。会話を分ける場合は `/clear` または `/new` を使ってください。

### 過去の会話を取り込む

各 CLI に残っている会話を選んで hive にコピーできます。通常の起動や `/resume` では CLI の履歴を調べません。元のファイルは変更しません。

```sh
hive import --provider codex --list         # 今のプロジェクトの候補
hive import --provider codex ID             # 一覧に出た ID を1つ以上指定
hive --resume ID                           # 出力された hive の会話 ID で再開
hive import --provider claude --recent     # 最近の候補をまとめて取り込み
hive import --provider pi --file /path/to/session.jsonl
```

- `--provider` は必須です。ID、`--file`、`--recent` のどれも指定しなければ一覧を表示します。`--project パス` で作業先を、`--json` で出力形式を指定できます。
- 履歴に記録された作業ディレクトリが、指定したプロジェクトの絶対パスと一致する会話が対象です。一覧では、会話が3件以上ある Git プロジェクトで直近30日に動きがあった候補に「最近」と表示します。取り込みは一度に100会話までです。
- 同じコマンドをもう一度実行すると、元の会話で増えた分だけ追加します。前回分が変更されたり、hive の会話も進んでいたりすると、追加を止めます。`--fork-session` を付けると、現在の元データを別の会話として保存できます。
- 取り込むのは利用者の発言と回答のテキストです。ツール呼び出し、推論、添付は対象外です。初回は冒頭の依頼と直近の発言を合わせて最大200件を選びます。1ファイル4 GiB、10万レコード、改行を除く1行32 MiB、本文と識別子の合計32 MiB、1件の取り込みで選ぶ本文は JSON 化した状態で6 MiB までです。複数の会話は1会話ずつ保存します。
- 本文に含まれるコマンドを実行したり、メモを自動更新したりしません。取り込みだけではモデルを呼びません。**本文は hive の保存先に平文で残り、再開して送信すると選択した CLI に過去の発言が渡ります。**

| CLI | 探す場所と対応範囲 |
| --- | --- |
| [Claude Code](https://code.claude.com/docs/en/sessions) | `~/.claude/projects`。`CLAUDE_CONFIG_DIR` を指定するとその下の `projects`。サブエージェントの個別履歴は除きます。 |
| [Codex](https://github.com/openai/codex/blob/main/codex-rs/protocol/src/protocol.rs) | `~/.codex/sessions`。`CODEX_HOME` を指定するとその下の `sessions`。利用者とエージェントの発言イベントを収録した JSONL が対象です。 |
| [Pi](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/session-format.md) | `~/.pi/agent/sessions`。`PI_CODING_AGENT_SESSION_DIR`、`PI_CODING_AGENT_DIR` 配下の `sessions` の順で優先します。分岐した会話では末尾から親をたどります。 |
| Antigravity | 過去の会話の取り込みには未対応です。hive で始めた会話はそのまま再開できます。 |

### 利用枠の確認

```sh
hive usage --refresh                   # Codex から現在の利用枠を取得
hive usage --refresh --provider agy    # Antigravity を指定
hive usage --refresh --all             # 対応する CLI を並行して確認
hive usage --provider codex --json     # 現在の設定で保存済みの値を表示
```

対話中は `/usage --refresh` で選択中の CLI、`/usage --refresh --all` で全体の利用枠を確認できます。アカウントの情報なので、期間や会話 ID と一緒には指定できません。`--refresh` を付けたときだけ CLI が利用先に問い合わせます。モデルへの発言や会話の作成は行いません。

- Codex は `account/rateLimits/read` を使います。通常利用の可否とリセットクレジット数は、取得できた場合だけ表示します。クレジットは消費しません。
- Claude Code は `get_usage` を使います。新規起動直後は利用枠が空のことがあります。その場合は、最後に会話中に届いた `rate_limit_event` などの記録と取得時刻を表示します。
- Antigravity は `agy usage --json` からモデルグループ別に取得します。Pi は利用枠の取得に未対応です。

使用率は取得時点の値です。リセット時刻を過ぎても残量を推定で戻しません。ログイン先を変えた場合は再取得してください。記録は CLI の起動設定で区別するため、同じ設定でのアカウント変更は自動では判別できません。

### 自動振り分けで利用枠を扱う方法

Hive は、現在の CLI 設定ごとに利用枠の停止を記録します。親のモデル選択と子への委任の両方で、使用率が 95% 以上の枠や停止中の候補を避け、チームに設定した次の候補を使います。会話ごとの予算切れは他の会話に影響しません。

- 解除時刻が分かる枠はその時刻まで待ちます。時刻が不明な場合、短時間のレート制限は 1 分、利用枠の上限は 5 分を再試行の目安にします。期限後に次の依頼で候補に戻ります。待機中の定期問い合わせや、止まった依頼の自動再送は行いません。
- 子の CLI が上限の通知を通常の返答として返すことがあります。自動委任中の親モデルは、子が作業を始められなかったと判断した場合、`report_quota` で報告できます。Hive は実際に委任した子の記録を照合し、ツールを実行していない子のモデルだけを一時的に候補から外します。親モデルの判断は `supervisor report` と表示します。親がいない直接実行ではこの推定を行いません。
- `/usage --provider agy` などで待機期限を確認できます。早めに確認するには `/usage --refresh --provider agy` または `/usage --refresh --all` を使います。新しい測定で空きが確認できれば期限前でも候補に戻ります。取得失敗や空の結果では期限を変えません。

### 上限で止まったとき

`/status` と `/usage` で直前の停止理由を確認します。リセットの予定が届いた場合は、停止時の枠と時刻も表示します。上限は [Codex のエラー情報](https://developers.openai.com/codex/app-server/)、[Claude Code のエラーと利用枠の通知](https://platform.claude.com/docs/en/agent-sdk/typescript)、その他の CLI が明示する HTTP 429 などから判定します。Pi と Antigravity では、利用先のエラーの形式によっては一般の失敗になります。

- `/snooze reset` は上限で止まった会話をリセットまで一覧から隠します。端末では `hive thread snooze ID reset` と入力します。複数の枠が尽きた場合は最後のリセットまで待ちます。時刻が不明な場合は `/snooze 30m` などの期間を指定してください。
- スヌーズは時刻が来ると解除されます。依頼は自動で再送しません。`/resume ID` や `hive --resume ID` で履歴を確認し、残りの作業を依頼してください。すでに一部の操作が実行されている場合があります。失敗時に保留したキューの再開には `/queue resume` を使います。
- `--json` では `turn.status` が `failed`、`turn.reply.usage.limit.kind` が `usage_limit`、`rate_limit`、`spend_limit`、`session_budget` のいずれかになります。リセット時刻は `limit.windows[].resets_at` に入ります。`/usage --refresh` で最新の契約枠を調べても、停止した依頼の記録は変わりません。

### 使用量を集計する

```sh
hive usage --since 24h                    # 全会話の直近24時間
hive usage --since 7d review-1            # 指定した会話の直近7日間
hive usage --since 30d --model example --json
hive usage --since all                    # 全期間の CLI・モデル・設定別の内訳
hive usage --group-by project             # 全期間のプロジェクト別の内訳
hive usage --group-by session --since 7d --json
```

対話中は `/usage --since 7d` で今の会話を、`/usage --all --since 7d` で全会話を集計します。
期間は `24h`、`7d`、`30d`、`90d`、`all` から選べます。
`--group-by` で期間を省略すると全期間になります。
`--model` は `--since` または `--group-by` と一緒に指定します。

`/usage --all --group-by session` は、会話ごとに CLI・モデル・設定別の入力、出力、キャッシュの読み書きを表示します。
`--group-by project` は、実行時のプロジェクトごとにまとめます。
委任先は別の会話として扱い、専用の worktree で実行した分も元のプロジェクトに含めます。
外部から取り込んだ会話、実行中のターン、`/btw` は含めません。
CLI から取得できない値は集計せず、計測できた件数を併記します。

hive で終了したターンの記録を、CLI、モデル、設定別にまとめます。外部の履歴は読みません。入力とキャッシュの重複を除き、総数を計測できたターン数と、内訳まで得られた件数を表示します。ヒット率は入力全体のうちキャッシュから読み込めた割合です。文脈の占有量や過去のセッション累計は足しません。

任意で `~/.hive/pricing.json`（`HIVE_HOME` 指定時はその直下）を作り、`chmod 600` で所有者だけに読み書きを許可します。次は架空の単価の例です。単位は100万トークンあたりの米ドルです。

```json
{
  "models": {
    "codex/example": {"input": 2, "output": 10, "cache_read": 0.5, "cache_write": 2}
  },
  "aliases": {"codex/example-latest": "codex/example"}
}
```

同じ CLI の別名を `aliases` でまとめられます。`--model` に統合先を指定すると別名も含み、別名を指定するとその記録に絞れます。各行の全ターンの内訳と、使用した項目の単価がそろった場合だけ API 換算額を表示します。**換算額は設定した単価による目安です。実際の請求額は各サービスで確認してください。**

### 各 CLI の会話はどこに残るか

再開に使う履歴は hive が保存します。同じ CLI で続ける場合も、質問ごとに新しいセッションを使います。追加の設定は不要です。

| CLI | 1ターンごとの処理 |
| --- | --- |
| Claude Code | `-p --no-session-persistence` と [`CLAUDE_CODE_SKIP_PROMPT_HISTORY=1`](https://code.claude.com/docs/en/cli-reference) を指定します。 |
| Codex | `thread/start` に `ephemeral: true` を指定します。一時スレッドと確認できなければ、履歴も質問も送りません。 |
| Pi | `--no-session` を指定します。`get_state` で保存先がなく、過去の発言や待機メッセージもないことを確認してから送ります。 |
| Antigravity | `agy acp --app-data-dir` で hive 配下の専用ディレクトリを指定し、終了時に削除します。 |

Antigravity は実行中に一時ファイルを作ります。初期化時に専用ディレクトリへの ACP ログの作成を確認できなければ、セッションを作らずに停止します。ログ本文は読みません。通常のプロファイルからサインイン用ファイルだけをリンクします。通常の設定や過去の会話は取り込みません。強制終了で残った一時領域は、MCP の権限ファイルや Pi の一時設定も含め、次のローカル起動時に確認し、使用中のものを除いて回収します。

切り替え前に各 CLI で作った会話は削除しません。各社のサーバー側の保持、診断ログ、作業ファイルは別に管理されます。履歴の再送で入力トークンが増えることがあり、CLI 内部のツールの途中状態は復元しません。

hive から起動する間だけ、[Claude Code の自動メモリ](https://code.claude.com/docs/en/memory)を無効にし、[Codex のメモリ生成・読込とプロンプト履歴の保存](https://developers.openai.com/codex/config-reference/)を停止する設定を渡します。`CLAUDE.md` や `AGENTS.md` などの指示ファイルは引き続き各 CLI のルールに従います。CLI を直接起動したときの設定や既存のメモリは変えません。

### 全 CLI に共通の指示を渡す

所有者だけが読み書きできる `~/.hive/userdata/settings.json` に、利用者が決めた方針を記述できます。`HIVE_HOME` を設定している場合は `$HIVE_HOME/userdata/settings.json` です。ディレクトリには `0700`、ファイルには `0600` を指定してください。

```json
{
  "defaults": {
    "instructions": "回答は日本語で。"
  },
  "projects": {
    "/absolute/path/to/project": {
      "instructions": "修正後は関連するテストを実行し、結果を報告してください。"
    }
  }
}
```

`projects` のキーには `/status` に表示されるプロジェクトの絶対パスを使います。専用 worktree でも元のプロジェクトの設定が適用されます。親ディレクトリの設定は継承しません。全体とプロジェクト別の指示はそれぞれ 8,192 バイトまでです。

送信のたびに全体、プロジェクト、今回の依頼の順で、ユーザーの指示として渡します。CLI 自身が読む指示ファイルはそのままです。`--no-memory` でもこの設定は有効です。メモの道具で設定を書き換えることはできません。形式や権限に問題があれば、設定全体を無視して実行し、警告を表示します。

履歴に記録する依頼文は入力した本文だけです。CLI が回答に引用すれば履歴に残ります。サインイン情報や秘密は書かないでください。

### メモの保存と共有

メモは名前と本文の組です。利用者全体とプロジェクトごとに保存し、同名のメモも別々に扱います。プロジェクトの既定は現在のディレクトリです。別の場所は `--project パス` で指定できます。

```sh
hive memory set review-style 'レビューではファイル名と行番号を添える'
hive memory set --global language '回答は日本語'
hive memory show review-style
hive memory search --global 日本語
hive thread send --memory --global-memory review-1 '修正の優先順位をまとめて'
```

| 範囲 | 保存・確認 | 送信時に共有 | 対話画面で有効にする |
| --- | --- | --- | --- |
| プロジェクト | `hive memory list` | `--memory` | `/memory on` |
| 利用者全体 | `hive memory list --global` | `--global-memory` | `/global-memory on` |

初期状態では両方ともオフです。`/new` と `/resume` で対話画面の選択を解除し、プロジェクトの設定に戻ります。共有時は最新のメモを履歴とともに参考資料として渡します。共有範囲やメモの変更は次の送信から反映します。過去の応答に含まれた内容は共有をオフにしても履歴に残ります。

- `hive memory set design - < design.md` で Markdown などの本文を読み込めます。各範囲に128件まで、名前と本文の合計でプロジェクトは131,072バイト（128 KiB）、利用者全体は8,192バイト（8 KiB）まで保存できます。
- `hive memory remove review-style` で削除し、`hive memory undo` で同じ範囲の直前の変更を1回だけ取り消せます。
- 複数の端末から編集するときは、`memory list` の `rev` を `hive memory set --if-revision 3 review-style '変更後の本文'` のように指定します。版が進んでいたら上書きせず終了します。
- 対話画面でも `/memory search キーワード`、`/memory set 名前 本文`、`/global-memory undo` などが使えます。

### エージェントにメモを更新させる（デフォルト ON）

プロジェクト単位の自動メモリは初回起動時から **デフォルトで有効** です。無効にしたいフォルダでは `hive memory auto off` または対話中の `/memory auto off` を実行してください（無効化したフォルダは以降の起動でも自動的にオンになりません）。

```sh
hive memory list
hive memory auto off   # このフォルダだけ自動更新を停止
hive memory auto on    # 再開
```

### 各 CLI のメモリ・セッションをフォルダ単位で取り込み＆裏どりする

Claude Code / Codex / Antigravity (`agy`) / Pi のプロジェクト別メモリファイル・セッション履歴・指示ファイル（`CLAUDE.md` / `AGENTS.md` / `GEMINI.md` / `.pi/*.md`）を現在のフォルダ単位で収集し、**2 層の裏どり（ローカル実ファイル・Makefile・シンボル照合 ＋ LLM によるコード突合）** を行ってから、検証済みの事実だけを hive のプロジェクトメモリへ保存できます。

```sh
# まずはドライランで候補とローカル裏どり結果を確認（保存なし）
hive memory import --dry-run

# 全 4 CLI から収集し、ローカル + LLM 裏どり後に検証済みメモだけ保存
hive memory import

# 特定の CLI だけを対象にする / LLM を呼ばずローカル照合のみで保存する
hive memory import --provider claude,codex --no-llm

# 対話セッション内からも実行可能
/memory import --dry-run
/memory import
```

取り込んだメモは通常のプロジェクトメモと同様に `/memory list` で確認でき、不要な変更は `/memory undo` で取り消せます。

プロジェクトメモリが有効な間、hive は決定事項や確認済みの事実を作業中に記録するようエージェントに伝えます。
エージェントは `memory_write` の `replaces` に重複した自動メモの名前を指定して、1 件にまとめられます。
手動で作成したメモや取り込んだメモは上書きも削除もできません。
直前の統合は `/memory undo` で取り消せます。
CLI 側の承認設定や MCP の接続状況によっては書き込めない場合があります。

自動更新中は短いプロジェクトメモを履歴と一緒に渡します。JSON にしたメモが引き継ぎ枠の 4 分の 1 を超える場合や、直近のやり取りが収まらなくなる場合は、メモの目次を渡します（ツールを使えない一時実行ではメモを省きます）。エージェントは `memory_search`（空クエリで名前と本文バイト数の一覧、クエリ指定で名前と本文を検索。一致したメモの名前と本文が合計 32 KiB を超えると、名前と本文のバイト数だけを返す）と `memory_read` で必要なメモを読みます。目次も収まらなければ会話を優先します。`--json` の `deferred_notes` は後から読めるようにしたメモの件数です。`--memory`、`--memory-write`、`/memory on` で明示的に共有したメモは全文を今回の文脈に含めるため、引き継ぎ枠（既定は 16,000 バイト）に収まらなければ送信前にエラーになります。メモが多いプロジェクトでは、必要な分だけ読む自動更新を使ってください。

自動更新が有効で、ターンが成功し、エージェントや他の会話がメモを更新していなければ、hive がユーザーの依頼を直接確認します。対象は「今後は」「このプロジェクトでは」「Remember:」などで始まる短い1文です。たとえば「今後はレビューに行番号を添えて」と依頼すると、メモの一覧に「レビューに行番号を添えて」と記録元が表示されます。この判定に別のモデル呼び出しは発生しません。

回答やツールの出力をこの判定に使うことはありません。重複するメモ、引用、複数行の本文や、パスワードなどの形式を検出した場合は保存を見送ります。機密情報を漏れなく検出する保証はありません。保存された本文は次の会話でも参照できるため、ときどき `/memory` で確認してください。

| 目的 | 指定 |
| --- | --- |
| 1回だけ更新を許可する | `thread start` または `thread send` に `--memory-write` |
| 今回は読むだけにする | `--memory` |
| 今回は共有しない | `--no-memory` |
| 対話中にプロジェクト設定を変更する | `/memory auto on`、`/memory auto off` |
| 直前の変更を確認し、必要なら取り消す | `hive memory list`、`hive memory undo --if-revision 番号` |

自動更新の対象はプロジェクトのメモに限ります。複数のセッションで同じ版を編集すると、先に書いた方だけが成功します。保存したCLI・スレッド・実行IDと時刻を確認できます。自動更新をオフにすると、その設定で動いていたエージェントの道具も無効になります。既に渡したメモは回収できません。

`hive -c --mcp` のように起動すると、各 CLI は `thread_read` で現在の会話を読み返せます。抜粋で省いた長い発言も、同じリクエスト ID と発言者を指定し、続きの位置をたどって最後まで取得できます。`--history-budget` は最初に渡す履歴の上限で、この道具で追加取得できる量は別です。

`thread send` などで `--read-threads` を付けた場合だけ、同じプロジェクトのアーカイブ外の別スレッドも参照できます。対象は現在の会話の範囲です。`/clear` 前の会話は別のスレッドとして残るため、`--read-threads` を許可すると読み取れる場合があります。エージェントの操作権限は hive が提供する道具に適用されます。CLI が独自に持つファイルやコマンドへのアクセス権は別です。

### 外部 MCP サーバーを使う

このプロジェクトに外部ツールを登録します。次の例では `my-mcp-server` がインストール済みで、必要な環境変数を起動前に設定してあるものとします。

```sh
hive mcp add local-tools --env API_KEY=MY_TOOL_KEY -- my-mcp-server --stdio
hive mcp add docs --url https://example.com/mcp --bearer-token-env-var DOCS_TOKEN
hive mcp list
hive mcp get docs --json
hive mcp disable docs
hive mcp enable docs
hive mcp remove docs
```

- 引数に入れるのは環境変数の**名前**です。`--env API_KEY=MY_TOOL_KEY` は `MY_TOOL_KEY` の値を子プロセスの `API_KEY` に渡します。`${NAME}`、`${env:NAME}`、`${NAME:-default}` も使えます。既定値は設定ファイルに残ります。秘密の値を既定値やコマンド引数に指定しないでください。
- `--scope user` で全プロジェクトに登録できます。同名のプロジェクト設定を優先します。`disable` はこのプロジェクトだけで全体設定を止める場合にも使えます。コマンドはシェルを介さず、対象スレッドの作業先で起動します。信頼できる実行ファイルと接続先だけを登録してください。
- 設定は `$HIVE_HOME/mcp.json` に置きます。変更は次の送信から有効です。`hive serve` の場合はサーバー起動時の環境変数を参照します。変数が不足しているサーバーは除外し、その名前を表示します。一覧は設定を検査するだけで、接続は行いません。
- HTTP は Streamable HTTP の JSON 応答と SSE に対応しています。HTTPS を使い、ローカルのループバックだけ HTTP も許可します。CLI からは一時的な stdio の中継コマンドが見えます。Bearer トークンは hive が上流への HTTP リクエストに付けます。
- 登録した外部ツールは通常の送信に自動で追加されます。委任先には引き継ぎません。CLI 独自の設定やアクセス権は引き続き別に管理されます。

#### OAuth でサインインする

```sh
hive mcp add reports --url https://example.com/mcp --oauth
hive mcp login reports
hive mcp get reports
hive mcp logout reports
```

- サーバーの認可情報を取得し、既定のブラウザで認可ページを開きます。サーバーが動的登録に対応していない場合は `add` に `--client-id ID` と、必要に応じて `--client-secret-env-var 変数名` を渡してください。`--oauth-scope read` のように権限も指定できます。
- ブラウザのない環境では `hive mcp login reports --no-browser` で認可ページの URL を表示します。別の端末で開いたら、認可後にブラウザが移動した `http://127.0.0.1:…/callback?…` の URL 全体を元の端末に貼り付けます。URL には一時コードが含まれます。他人に共有しないでください。固定のポートが必要なら `--callback-port` を指定できます。
- `login_required` はローカルでのサインインが必要な状態、`authorized` は認証ファイルがある状態です。利用時に失効していれば、更新用のトークンがある場合に有効期限を確認して更新します。サーバーがアクセスを拒否したときは、権限を確認して再ログインしてください。
- OAuth のトークンは `mcp.json` とは別の所有者限定ファイルに平文で保存します。`logout` は該当設定のローカル認証を削除します。サービス側の認可を取り消すには、そのサービスのアカウント設定を使います。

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

複数の端末で `hive` を開き、別々のスレッドで同じ CLI を同時に使えます。1つのスレッドでは1件ずつ実行します。複数のスレッドで同じファイルを編集する場合、変更の競合には注意してください。

対話モードと `--detach`、`--queue`、`queue add`・`resume`・`now` は、同じ `HIVE_HOME` のローカルサーバーを自動で起動して共有します。端末を閉じても実行は続きます。処理と通信がなくなってから30分で終了し、次の操作で必要なら再起動します。状態の問い合わせだけでは待機時間は延びません。

通常の `hive -p` や `thread list` は既に動いているサーバーを使い、停止中なら直接実行します。サーバーに接続せずに対話するには `HIVE_NO_SERVER=1 hive` を使います。この場合、端末を閉じると処理も終了し、バックグラウンド送信とキューの実行は使えません。

OS の制限やパス長のため Unix ソケットを作成できなかった場合も、警告を表示して直接実行します。既存サーバーの認証失敗や送信後の切断では、この切り替えは行いません。

手動で常駐させるには専用の端末で `hive serve` を実行し、起動したままにしてください。

`hive serve status` はサーバーの PID、実行数、キューの処理数を表示します。`hive serve stop` は処理中の依頼がなければ停止を要求します。`hive serve --idle-timeout 30m` と指定すると、処理がなくなってから一定時間で終了します。

サーバーは起動時の `PATH` と認証設定を使います。端末とサーバーで `HOME` や `CODEX_HOME`、`CLAUDE_CONFIG_DIR`、`PI_CODING_AGENT_DIR` などの設定先が違う場合は接続を断ります。別々の構成で同時に使う場合は `HIVE_HOME` を分けます。設定先が同じでも、ログインしたアカウントの変更までは検出できません。

同じ保存先で、2つの依頼を並行して実行できます。

```sh
hive thread start --detach --provider codex --request-id api-1 'API の入口を調べて'
hive thread start --detach --provider claude --request-id cli-1 'CLI の引数処理を調べて'
hive thread list
hive thread show api-1
```

`--detach` と対話画面の `/bg 本文` は、サーバーが依頼を受理した時点で戻ります。実行が完了したかは `thread show` で確認します。

`hive -c`、`hive --resume api-1`、対話中の `/resume api-1` でサーバー上の実行中の会話を開くと、応答を先頭から表示し、完了後に次の入力を受け付けます。特定の実行だけを追うには `hive thread follow api-1 api-1` を使います。引数はスレッド ID とリクエスト ID です。`--json` では完了時に結果をまとめて返します。

表示中の Ctrl+C は閲覧側を閉じます。依頼をもう一度実行することはありません。承認に答えられるのは送信した対話端末だけです。切断後や `--detach` での承認要求は拒否します。

実行中の依頼を停止するには、`thread list` のスレッド ID と `request=` の値を順に指定します。最初の依頼なら `hive thread stop api-1 api-1`、対話画面で該当スレッドを開いているなら `/stop api-1` です。サーバーを使わず直接実行している場合は、その端末で Ctrl+C を押します。

### 複数モデルで同じ依頼を試す

Git リポジトリのルートで、`--provider` を2〜8件指定します。モデルを選ぶには `CLI/モデル名` と書きます。

```sh
hive -p --provider codex --provider claude/sonnet '検索機能を改善して'
hive thread start --provider codex --provider claude --provider pi \
  --request-id search --base main --json '検索が遅い原因を調べて'
hive git diff --source turn search-1 search-1
hive --resume search-2
```

- 全員が同じコミットから始めます。既定の基準は `HEAD` です。コミットしていない変更は含まれません。指定順に `search-1`、`search-2`、`search-3` という独立した会話と `hive/search-1` などのブランチを作り、別々の worktree で同時に実行します。元の作業先へのマージは行いません。
- 送信前に CLI の導入状況、モデル指定の重複、権限設定を確認します。ログイン状態やモデルの提供状況は各 CLI での実行時に分かります。利用量はそれぞれ発生します。モデル名を省くとプロジェクト・全体・CLI 自身の既定値が使われます。比較時の権限は明示しなければ `default` です。`--permission-mode plan` を使う場合は全員が計画に対応している必要があります。
- 出力は指定順に並びます。`--json` では基準の `base` と、各会話の `members[].key`、`outcome`、`error` を確認できます。1件が失敗しても他の実行は続きます。`thread start --detach` で受理されたら `accepted` を返します。
- 同じ `--request-id` と引数で再送すると、基準ブランチが進んでも最初のコミットを使用します。すでに受理された実行は同じ ID で再実行しません。失敗した会話で作業を続けるには個別に `--resume` を使います。メモはプロジェクトで共有されるため、比較中に自動メモを使わない場合は `--no-memory` を付けます。

### 別の CLI に依頼する

対話中、依頼先を `@` で指定すると、そのターンで使える委任先に加わります。たとえば Codex と会話中に次のように入力します。

```text
@claude に入力チェックのテストを別の worktree で書くよう依頼して。結果をレビューして。
```

- `@codex`、`@claude`、`@agy`、`@pi` で CLI を、`@claude/opus` などでモデルも指定できます。`@opus`、`@fable`、`@sonnet`、`@haiku` は Claude Code を選びます。宛先の前後には空白を入れてください。
- 親のエージェントが `delegate_task` を呼ぶと、送信先、ID、作業場所、渡す本文が表示されます。内容を確認して `yes` と入力した場合だけ別の CLI を起動します。各 CLI の契約に応じて利用量が発生します。
- 子の会話は委任された本文から始まります。親の会話ログや hive の共有メモを自動で渡すことはありません。子の CLI も作業先のファイルや自身の設定を参照できるため、送る前に内容を確認してください。
- 通常は同じ作業ディレクトリを使います。専用 worktree の指定がある場合や、親がチェックポイントを記録している場合は別の worktree で始めます。未コミットの変更は引き継ぎません。
- 子の承認確認は親の画面に表示されます。子の実行結果が親に返るまで待ちます。親を停止すると実行中の子も中断します。後から `/resume` で子の履歴を開いて続けられます。
- `@` が使えるのは対話中の通常の送信です。モデルが委任用の MCP ツールを使える必要があります。`-p` やキューの入力で自動的に別の CLI を起動することはありません。

### スレッドごとに作業先を分ける

Git リポジトリのルートで `--worktree` を指定すると、専用のブランチと作業ディレクトリを作ります。既定では現在の HEAD から `hive/スレッドID` を作ります。元の作業ディレクトリにある未コミットの変更はコピーしません。メモは元のプロジェクトと共有できます。

```sh
hive thread start --worktree --base main --branch feature/mail --request-id mail 'メール送信処理のテストを追加して'
hive git status mail
hive git diff mail mail
hive git diff --source base --path internal mail
hive git commits mail
hive git branches mail
hive git worktrees mail
```

`git diff ID` では HEAD からの未コミット差分、`git diff ID リクエストID` ではそのターンの開始前と終了後の差分を表示します。`--source commit --revision 参照` ではコミットの変更、`--source base --revision main` では分岐点からの変更を確認できます。`--search 文字列` と `--ignore-space` で絞り込めます。ターン中に HEAD が動いた場合、別の変更が混ざるのを防ぐためターン差分の表示を中止します。

- 専用 worktree では各ターンの前後に Git 追跡中のファイルを記録します。保存先は `refs/hive/checkpoints/` です。ブランチの履歴と手元のステージは維持します。
- **`--checkpoints` を指定すると、Git が無視するファイルを除き、新規ファイルも Git オブジェクトに残ります。** 秘密情報や大きなファイルの除外設定を先に確認してください。通常のリポジトリでもこのオプションで記録を有効化できます。記録中は同じ作業先での別ターンを受け付けません。
- `hive thread start --scratch 'アイデアを整理して'` で空の専用ディレクトリを用意します。`--provider` を省略すると全体設定の CLI を使い、モデルと権限は明示したときだけ指定します。`hive thread move ID パス` で待機列が空の停止中スレッドを新しい作業先に切り替えられます。ファイルは元の場所に残り、会話は新しい区切りから始まります。
- 対話画面では `/worktree main`、`/scratch`、`/git`、`/diff`、`/diff リクエストID` が使えます。専用ディレクトリは `HIVE_HOME` 配下に残ります。
- `/scratch` の作業先は最初の依頼を受理したときに決まります。それまでは直前のプロジェクトのメモを表示・更新しません。`/memory on` と `/memory off` で次の送信時の共有を選ぶことはできます。`/bg` の後で作業先が未確定のときは `/status` で再確認できます。

対話中の `/diff` は開いている会話の作業先を使います。オプションは `hive git diff` と同じ順序で実行 ID の前に置き、スレッド ID は省略します。空白を含むパスや検索語は二重引用符で囲んでください。二重引用符そのものは `""` と書きます。シェルによる変数やワイルドカードの展開は行いません。

```text
/diff --path "src/file name.go" --ignore-space
/diff --source base --revision main --search "func main"
/diff --source commit --revision HEAD~1
/diff --path tracked mail
```

`--json` はコマンドライン専用です。`--source commit` では `--revision` が必要です。`--source base` で `--revision` を省略すると worktree 作成時のベース指定を使います。

### 会話の分岐と巻き戻し

対話画面の `/fork 別の方針で試して` で新しいスレッドに切り替わります。`/context` で現在の会話の範囲を確認し、`/rewind 実行ID` で指定ターンの直後まで戻れます。元の記録は `/history` で確認できます。

```sh
hive thread fork --at mail --worktree --provider claude mail '別の実装方針を検討して'
hive thread context mail
hive thread rewind --before mail mail
```

分岐は完了したターンまでの会話を固定します。既定では作業先を共有するため、ファイルの変更を分ける場合は `--worktree` も付けてください。分岐先のファイルは Git の分岐元から作ります。

分岐と巻き戻しで過去の会話をたどれる深さは 128 段までです。上限では今の会話をそのまま続けられます。さらに分岐するには `--at` で浅い位置を選びます。

巻き戻しは会話が対象です。専用の worktree で他のスレッドと作業先を共有していない場合は、`--files` でチェックポイントを新しい worktree に復元し、そちらに切り替えられます。元のディレクトリとブランチは残ります。保存対象外のファイルは復元先には移りません。

### 後続の依頼をキューに入れる

前の回答を待たずに次の依頼を登録できます。既存スレッドが空いていればすぐ実行し、作業中なら直前の結果を履歴に反映してから実行します。次の例では Codex の調査が済んでから Claude Code に引き継ぎます。

```sh
hive thread start --detach --request-id audit '認可処理の入口を調べて'
hive queue add --provider claude --request-id audit-check audit '調査結果をレビューして'
hive thread send --queue --request-id audit-tests audit '境界値のテスト案をまとめて'
hive queue list --json audit
hive thread show audit
```

`queue add` と `thread send --queue` は同じ動作です。登録時にリクエスト ID が返ります。送信先の省略時は実行時点のスレッド設定を使います。`--memory` を指定した場合も、実行時に最新のメモを読みます。各スレッドで100件まで待機できます。

| 操作 | CLI | 対話画面 |
| --- | --- | --- |
| 登録・一覧 | `hive queue add ID 本文`、`hive queue list ID` | `/queue add 本文`、`/queue` |
| 本文を変更 | `hive queue edit ID リクエストID 本文` | `/queue edit リクエストID 本文` |
| 未送信の依頼を取り消す | `hive queue cancel ID リクエストID` | `/queue cancel リクエストID` |
| 次に実行する | `hive queue now ID リクエストID` | `/queue now リクエストID` |
| 保留・再開 | `hive queue pause ID`、`hive queue resume ID` | `/queue pause`、`/queue resume` |

- `pause` は実行中のターンを止めません。`now` は指定した依頼を先頭に移し、保留中ならその1件だけを実行します。実行中のターンがある場合はその完了を待ちます。
- 停止・失敗・サーバー再起動の後は未送信の依頼を順番どおりに保留します。`thread show` と `queue list` で状態を確認してから `resume` してください。サーバー停止中も一覧・編集・取消ができます。
- 未送信の依頼が残っている間は、通常送信、`thread configure`、`thread clear` を受け付けません。取消済みのリクエスト ID は再利用できません。キュー経由の承認要求は拒否します。

### 実行中に追加指示を送る

Codex と Pi には、サーバー経由で実行中のターンに追加指示を送れます。`thread status` の `request=` で現在のリクエスト ID と「追加指示可」の表示を確認します。たとえばスレッド `audit` で `request=audit` が動作中なら、次のように指定します。

```sh
hive thread status audit
hive thread steer --steer-id focus-1 audit audit '外部から呼べる経路を優先して'
hive thread show audit
```

`--steer-id` は同じ実行内での再送に使います。省略時は自動生成します。履歴には元の依頼、追加指示、各指示の受付結果、回答が残ります。

| 結果 | 意味 |
| --- | --- |
| `accepted` | Codex が対象のターン ID で受理した |
| `queued` | Pi が追加指示を登録した。モデルへの反映は未確認 |
| `rejected` | CLI が追加指示を受け付けなかった |
| `pending`、`unknown` | 応答待ち、または受理されたか確認できない。自動再送しない |

応答中に通常のメッセージを入力して `Enter` を押すと、約 1 秒後に実行中の Codex や Pi に追加指示を送ります。
送信前は `↑` で直近のメッセージを編集できます。
非対応の CLI や `/busy queue` を指定した場合は、次のターンに送ります。
受け付けたか確認できなかったメッセージは、自動で再送しません。

バックグラウンドで実行中の会話に通常の入力を送った場合は、`/busy reject`（既定）で拒否、`/busy queue` で次のターンに登録、`/busy steer` で実行中のターンに送信します。
この設定は今の対話画面でのみ有効です。
個別に送り先を選ぶには `/steer 本文` または `/queue add 本文` を使います。
`/status` で実行 ID を確認し、`/steer リクエストID 本文` で明示することもできます。

作業を止めずに様子を確認するには、`/btw 質問` を使います。

```text
/btw 今どこまで進んだ？
```

- 応答中に入力しても、送信待ちや追加指示にはなりません。回答は、でき次第、実行中の表示の上に出ます。
- 会話と同じ CLI とモデルを別のプロセスで起動します。待機中に `/model` で選び直した場合は、そのモデルを使います。
- 回答の材料は、`AGENTS.md` などの指示、会話の履歴、実行中の依頼、経過時間、作業の一覧、直近 40 件の操作名、途中までの返答の末尾 8 KiB です。委任した作業は、担当と依頼の冒頭も渡します。実行中のコマンドの出力や推論は渡しません。
- Claude と Codex は、必要に応じて作業ディレクトリのファイルも読みます。Pi はツールなし、Antigravity は空の一時ディレクトリで動くため、上の材料だけで答えます。
- 読み取り専用です。DANGEROUS モードでも、承認が必要な操作はすべて拒否します。メモリ、MCP、委任も使いません。ただし Codex では、`~/.codex/rules` などで常に許可しているコマンドは、計画モードと同じく承認なしで実行できます。
- 質問と回答は履歴に保存しません。後のターンにも引き継がれません。
- トークンは消費します。使用量は `/usage` に含めず、CLI から取得できた場合に回答の下へ表示します。
- 承認や質問への回答を求められている間は使えません。先に回答してください。選択画面で `/` から入力した場合や、入力の途中で選択画面が開いた場合は、続く文字を選択として扱いません。`Enter` を押すと選択できるようになります。
- 先にターンが終わった場合は、回答を待ってから入力欄に戻ります。`Ctrl+C` で待つのをやめられます。送信待ちのメッセージがあれば、回答を待たずに次のターンを始めます。
- 常駐サーバーが古い版のままだと使えません。サーバーは、実行中のターンがなくなった時点で新しい版に切り替わります。

起動直後、承認待ち、追加指示の応答待ちには、新たな追加指示は送れません。停止を受け付けた時点や、追加指示の応答がタイムアウトした時点で、そのターンへの追加指示の受付を終了します。同じ ID と本文で再送すると、保存済みの受付結果を確認できます。1ターンの追加指示は32件、本文の合計は512 KiBまでです。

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

## 自動化（予約タスク・PR監視・Webhook）

`hive serve` はバックグラウンドで予約タスクのスケジューラ、2分間隔の PR 監視ポーラー、Webhook のまとめ・オフライン再送ループを動かします。対話画面からも `/schedule`・`/pr`・`/webhook` で操作できます。

### 予約タスク（`hive schedule`）

定期実行（5フィールド cron・`@hourly`/`@daily`/`@weekly`・`--interval`）と 1 回実行（`--at RFC3339`）に対応します。送り先は `new_thread`（毎回新規スレッド）、`reuse_thread`（同一スレッドで継続）、`fresh_session`（同一スレッドで毎回新しいセッション）の 3 種類、届け方は `queue` または `steer_or_start` を選べます。応答が空の成功時は通知せずに settle します（`--silent=true`）。

```sh
hive schedule add --name 'Daily triage' --cron '0 9 * * 1-5' --prompt 'Review open PRs' --target reuse_thread
hive schedule list
hive schedule show <id>
hive schedule edit <id> --interval 30m
hive schedule pause <id> && hive schedule resume <id>
hive schedule run <id>
hive schedule delete <id>
```

### PR 監視と操作（`hive pr`）

GitHub・GitLab・Forgejo・Gitea・Bitbucket の PR URL に対応します（GitHub は `gh` CLI および REST API フォールバック）。サーバーは 2 分ごとに監視対象を確認し、CI 失敗・必須チェック通過・他者のコメント/レビュー・コンフリクト・マージキュー脱落・マージ/クローズで対象スレッドを起こします。マージ/クローズ、スレッドの settle/archive、コメントだけの起床 10 回連続、読み取り失敗 8 回連続で自動停止します。サブエージェントによる PR 監視は拒否されます（親スレッドが監視します）。

```sh
hive pr watch https://github.com/OWNER/REPO/pull/123 --thread <thread-id>
hive pr list
hive pr status <watch-id-or-url>
hive pr check <watch-id>
hive pr create --title 'Add feature' --body 'Summary' --thread <thread-id> --watch
hive pr comment https://github.com/OWNER/REPO/pull/123 --body 'LGTM'
hive pr merge https://github.com/OWNER/REPO/pull/123 --method squash
hive pr unwatch <watch-id-or-url>
```

`hive pr merge` および MCP ツール `pr_merge` は、最後に読み取った先頭コミット（HEAD SHA）から動いていた場合にマージを拒否します。

### Webhook（`hive webhook`）

HMAC-SHA256 署名検証、JSON パスによるフィルタ、7 日間の重複排除、毎分 60 件（既定）の流量制限、10〜3,600 秒のまとめ（coalescing）、オフライン時の保持と自動再送、配達履歴の記録を備えています。プロンプトへ埋め込んだペイロード値は `<webhook_data>` タグで保護し、`$`・`@`・行頭の `/` を無害化します。シークレットは設定本体と分離して `~/.hive/userdata/webhook_secrets.json`（`0600`）に保存します。

```sh
hive webhook add --name 'Issue triage' --prompt 'Triage {{event}}: {{issue.title}}' --filter 'action:equals:opened' --coalesce 30
hive webhook list
hive webhook show <id>
hive webhook test <id> --event issues --payload '{"action":"opened","issue":{"title":"Bug"}}'
hive webhook deliveries <id>
hive serve --webhook-listen 127.0.0.1:8787
```

## リモート接続・外部エージェント連携・常駐サービス

`hive up`（または `hive serve --remote-listen 127.0.0.1:8788`）は、ローカルホスト既定で認証付き HTTP RPC（`/api/v1/rpc`）と外部エージェント向け MCP サーバー（`/mcp`, `/mcp/events`）を待ち受けます。外部公開が必要な場合は Tailscale HTTPS / Tailscale Funnel や SSH ポート転送と組み合わせて使います。

### ペアリング・トークン・環境のリンク

1回限りのペアリングコードとスコープ付きセッション（30日未使用で自動失効）、片方向の環境リンク（`read_only` / `standard` / `full_access`、リンク先での権限上限を強制）を管理します。トークンは `userdata/remote_secrets.json`（`0600`）に分離保存し、発行側のセッションには SHA-256 ハッシュのみ保持します。

```sh
hive up --listen 127.0.0.1:8788
hive status
hive pair --label laptop --level standard --scopes read,write
hive auth pairing list | hive auth pairing revoke <id>
hive auth session list | hive auth session revoke <id>
hive auth token create --label claude-ext --level read_only
hive environment name workstation
hive environment link add --name buildbox --url https://buildbox.tail.ts.net --token <token> --level read_only
hive environment link test buildbox
hive mcp url
```

### 常駐サービスと診断（`hive service`・`hive doctor`）

macOS（`launchd` LaunchAgent）と Linux（`systemd --user`）の常駐サービス導入・状態確認・再起動・削除・メモリ保護設定（`MemoryHigh`/`MemoryMax`/`GOMEMLIMIT`）と、設定・権限・ジャーナル・CLI 導入状況・クライアント/サーバー版差分の診断に対応します。

```sh
hive service install --remote-listen 127.0.0.1:8788
hive service status
hive service protect --mem-high-mb 2048 --mem-max-mb 4096
hive service restart
hive service uninstall
hive doctor [--json]
```

## ワークフロー・管理ポリシー・汎用 ACP エージェント

### ワークフロー（`hive workflow`）

エージェント実行（`agent`）、JSON 入出力のコード実行（`code`）、人の承認・質問待ち（`approval`）を組み合わせた多段階ワークフローを JSON で定義し、段階ごとに永続化します。サーバー再起動後は最後の確定段階から自動で再開します。

```sh
hive workflow add --file workflow.json
hive workflow list
hive workflow run <workflow-id> [--target NAME] [--state '{"env":"staging"}']
hive workflow runs [workflow-id]
hive workflow status <run-id>
hive workflow approve <run-id> [--reject] [--answer TEXT]
hive workflow pause <run-id> | resume <run-id> | cancel <run-id>
```

### 管理ポリシー（`hive policy`）

管理者が既定値、変更禁止項目（`locked`）、上限（`max_permission`、Webhook・中継・worktree コマンド・テレメトリ・更新の可否、プロバイダ許可/拒否リスト）を JSON で定義できます。`HIVE_MANAGED_POLICY`、`~/.hive/managed-policy.json`、`/etc/hive/managed-policy.json` の順に探索し、読めない・壊れたポリシーが存在する場合は起動を拒否します（fail-closed）。

```sh
hive policy templates strict > ~/.hive/managed-policy.json
hive policy check
hive policy show
hive policy settings
```

### 汎用 ACP エージェント（`hive providers acp`）

内蔵の 4 CLI（Claude Code・Codex・Antigravity・Pi）に加えて、ACP Registry のエージェント（Kiro・OpenCode 等）や手元の ACP 対応コマンドをシェル展開なしで登録できます（SHA-256 検証、ACP v2-preview → v1 ネゴシエーション、権限モードに応じた自動承認判定）。

```sh
hive providers acp registry
hive providers acp add --from-registry kiro
hive providers acp add --id custom-acp --name "Custom ACP" --command /usr/local/bin/my-agent --arg acp
hive providers acp list
hive providers acp remove custom-acp
```

## 保存先と注意点

- 既定の保存先は `~/.hive` です。変更する場合は `HIVE_HOME` に専用ディレクトリの絶対パスを設定します。サーバーとクライアントは同じ保存先を使ってください。別の保存先や hive の外で動く CLI には更新時のロックが及びません。
- ディレクトリは `0700`、データファイルは `0600` で作成します。ファイルロックが機能するローカルディスクを使ってください。`transactions.jsonl` には本文・応答・メモ・スレッド ID が**平文**で残ります。`/clear` と `memory remove` の実行後やキューの編集・取消後も、元の記録は残ります。
- プロセスの異常終了後、実行結果が不明な依頼は回復時に `interrupted` として記録します。自動再送は行いません。新しい ID での再試行前に、ファイル変更などが既に反映されていないか確認してください。
