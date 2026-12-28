# 開発と検証

[README](../README.md) · [アーキテクチャ](architecture.md) · [CLI を追加するときの観点](adding-a-cli.md)

hive 本体は Go 標準ライブラリだけでビルドします。`go.mod` に `require` はなく、通常のビルドとテストは `CGO_ENABLED=0` です。処理の受理と完了を別々の短いトランザクションに分け、CLI の応答待ちにはトランザクションを保持しません。詳細は [設計と検証範囲](architecture.md) を参照してください。

```sh
make unit           # 保存先はメモリ。CLI を起動せずに判断、ユースケース、通信処理、端末の表示を検証
make pbt            # プロパティベーステストだけを再実行
make contract       # 実ファイルで保存契約とユースケースを検証。サーバーとの連携も確認
make integration    # contract に加え、実際のパス解決、各アダプタ、模擬 CLI と子プロセスを検証
make test           # 外部アカウント不要。プロパティベーステストと結合テストを含む
make coverage-unit  # UT だけの文カバレッジ。全体と各パッケージの下限は 95%
make coverage       # UT と、実際の入出力を含む全体を別々に集計して検査
make stress        # 模擬 CLI 4種類 × 4並列で、再開と更新の排他も確認
make probe         # インストール済みの CLI で一時セッションの挙動を確認
```

[hk](https://hk.jdx.dev) を導入している場合は、[hk.pkl](../hk.pkl) の設定を使えます。`hk check` は変更したファイルに応じて gofmt、`make vet`、`make coverage-unit`、`make pbt` を実行します。`hk install` を実行すると、push の前に `make integration` と `make race` も動きます。どちらも任意です。

`make probe` だけが手元のエージェント CLI を起動します。検査用のホームと作業先を使い、モデルに依頼は送りません。Claude Code は初期化、Pi は一時セッションの状態、Antigravity はセッション作成前の ACP ログの場所を調べます。Codex は一時スレッドの一覧除外、メモリ設定、履歴の差し込み、hive の MCP を使った長文の読み返しまで確認します。Claude Code、Codex、Pi はモデル一覧の取得とキャッシュの再読み込みも検査します。認証のない Pi では候補が0件の場合もあります。Claude Code と Codex は計画モードの準備も検査します。未導入の CLI はスキップします。各 CLI が独自に行う通信は制御しません。

`make check` には Lean 4.36.0 と Lake、[gomutator](https://github.com/Koki-Taniguchi/gomutator) が必要です。ツールのバージョンは [.tool-versions](../.tool-versions) と [Makefile](../Makefile) で管理しています。

```sh
make tools          # 指定版の gomutator を .tools にインストール
make check          # vet、coverage、contract、spec、mutate を実行
make spec           # Lean の証明、Go の判断表、更新ロックの手順を照合
make mutate         # 判断ロジックとサーバーの13パッケージで全件検出を確認
make mutate-unit    # usecase と host のみ。見逃しを調べるための検査
make mutate-all     # UT の対象を全パッケージ単独で検査し、タイムアウトと見逃しを集計
make mutate-review  # 履歴の選択・取り込み、各 CLI の通信処理を追加検査
make fuzz           # 履歴の選択を fuzzing で検証
make race           # race 検出時のみ cgo と C ツールチェーンが必要
```

各変異テストはパッケージごとに gomutator を別々に起動します。例えば、サーバー経由でメモリのバグが見つかっても、メモリ単独のスコアには加算しません。

`make check` に含める `make mutate` の対象は `activity`、`policy`、`upgrade`、`queue`、`catalog`、`memory`、`meter`、`mcpconfig`、`models`、`domain`、`gitview`、`mcp`、`host` です。各 JSON レポートが空の場合、他のパッケージのテストが混じった場合、タイムアウトを含む `Killed` 以外の結果があった場合は失敗します。`Killed` でも検出したテスト名を記録できない場合があり、集計の `without a named test` にその件数が出ます。`coveredBy` は調査の手がかりです。そのテストが検出したことまでは示しません。

`make mutate` は見逃しのあるパッケージがあっても残りを続け、最後に失敗したパッケージ名を表示します。速さだけを確かめるテストは、`-short` を付けて省きます。

`make mutate-all` は実行文を持つ UT 対象を一巡します。インターフェースだけの `domain/repository` とトランザクションの型を定義する `domain/tx`、テスト専用の `teststore` と `testprop`、結合テストは集計の対象外です。`make verify-unit` はコアに追加したパッケージの登録漏れも検出します。

一覧の分母は生成した全変異で、分子は `Killed` の件数です。実行が時間切れになった `timeout`、テストを通過した `survived`、行を通ったテストがない `uncovered` を別々に表示します。`make mutate-all` は見逃しの調査用です。集計には単独での検出を求め、他のパッケージのテストが混じったレポートやコンパイル失敗はエラーにします。

## どのテストを動かすか

たとえば承認待ちに追加指示を送れてしまう不具合は、`host` のUTから調べます。`make unit` は `hiveunit` タグでホストとアプリケーションをつなぐシナリオを外し、ホストのUTがストアに依存すると失敗します。変異テストとUTの集計にも同じタグを使用します。

| 調べたい動作 | コマンド |
| --- | --- |
| 承認中・入力中の状態と追加指示の受付 | `make unit PKG=./internal/host RUN=TestStatusDuringQuestionAndApproval` |
| 同時に届いた追加指示の排他制御 | `make unit PKG=./internal/host RUN=TestSteeringReservesTheChannelUntilTheDriverReplies` |
| 実際のユースケースにつなぎ、メモリ上のストアで検証 | `go test -count=1 -run TestApprovalSuspendsSteering ./internal/host` |
| 同じシナリオを実ファイルで検証 | `make contract PKG=./internal/host RUN=TestApprovalSuspendsSteering` |

`/mention` で選んだファイルが次のターンにも残る場合、次の順で原因を切り分けられます。

| 調べたい動作 | コマンド |
| --- | --- |
| 指定行の取り出し、上限、解除 | `make unit PKG=./internal/mention` |
| 添付を残す操作と外す操作 | `make unit PKG=./internal/terminal RUN=TestMention` |
| 実行結果と再送の判定、履歴への保存 | `make unit PKG=./internal/usecase RUN=TestSnapshotOnlyOnTheSelectedTurn` |
| 同じ判定を実際の保存先で検証 | `make contract PKG=./internal/usecase RUN=TestSnapshotOnlyOnTheSelectedTurn` |
| ファイルの種類、読み取り中の差し替え | `go test ./internal/infra/mentionfs` |
| 模擬 CLI に届く本文と次の会話 | `go test ./cmd/hive -run TestCodexReceivesOnlyTheSelectedLines` |

Git の差分表示も同様に、比較元やファイルの絞り込みは `make unit PKG=./internal/gitview`、作業ツリーや実際の Git コマンドの動作は `go test ./internal/infra/gitwork` で確認できます。

たとえば抽出処理だけを変更したら、`make mutate-unit PKG=./internal/mention` でそのパッケージのテストだけを使って変異を検査できます。

## 同じ入力で失敗を再現する

`testing/quick` を使うテストは名前の末尾を `Property` にそろえ、`internal/testprop` でテストごとに独立した乱数列を作ります。通常の UT と gomutator は各テストの固定シードを使います。失敗したときは `SEED` の値と、失敗した入力を確認できます。追加の入力を試すときは符号付き64ビットの整数を指定してください。

```sh
make pbt SEED=42
make pbt PKG=./internal/usecase SEED=42
go test -count=1 -run '^TestSessionSequenceProperty$' ./internal/usecase -args -hive.seed=42
```

乱数のシードで固定できるのは生成する入力です。マップの走査順や並行処理の順番には依存しないようにテストを組み立ててください。見つかった不具合には、最小の入力で再現する通常の UT も追加します。

## 関数単位で再検査する

例えば追加指示が二重に届く場合、同じ指示 ID の扱いは `domain`、送信前後のコミットは `usecase` で調べます。次の3つはそれぞれ単独で実行できます。

```sh
make unit PKG=./internal/domain RUN='Steer'
make unit PKG=./internal/usecase RUN='^TestSteerWriteBoundaries$/^result_commit_fails$'
make contract PKG=./internal/usecase RUN='^TestSteerFailureAndRecovery$/^after$'
```

まずパッケージの変異を一度すべて調べます。その後、テストを編集しながら `FUNC` で関数名または `型名.メソッド名` を指定できます。ポインタの `*` と型パラメータは省略します。

```sh
make mutate-unit PKG=./internal/domain
make mutate-unit PKG=./internal/domain FUNC=Turn.ReserveSteer
make mutate-unit PKG=./internal/domain FUNC=confirmedDelivery
```

`FUNC` は前回のレポートに記録されたソースを Go の構文木で読み、対象の変異 ID だけを選びます。検査結果のキャッシュは使わず、結果を `replay/mutation.json` に保存します。元のレポートは残ります。対象パッケージの本体を編集したら、1行目から実行してください。`FUNC`、`ONLY`、`SINCE` は併用できません。

`FUNC` と `ONLY` の再検査では、指定した ID がすべて実行されたかを照合し、`killedBy` に記録されたテスト名ごとに検出件数を表示します。例えば `Turn.ReserveSteer` なら、入力検証、件数、バイト数、重複送信を扱うテストがそれぞれ何件を検出したか分かります。対象外の `Pending` は集計から外します。対象の変異が `Pending` のまま残った場合や、指定外の変異が実行された場合は失敗します。

## 1件の変異を調べる

```sh
make mutate-unit PKG=./internal/usecase
make mutate-unit PKG=./internal/usecase ONLY=変異ID
```

`make mutate-unit` で `PKG` を省くと `usecase` と `host` が対象です。

1行目は `usecase` だけを調べ、`.gomutator/unit/usecase/report/mutation.json` に結果を出します。`id` で変異を特定し、`coveredBy` でその行を通ったテスト、`killedBy` で検出したテストを確認できます。2行目の `変異ID` を実際の値または一意な接頭辞に置き換えると、キャッシュを使わずその変異だけを再検査します。再検査結果は `.gomutator/unit/usecase/replay/mutation.json` に分かれます。

終了処理の判定だけを変更した場合は `go test ./internal/domain -run 'Finish|Completion'` と `make mutate-unit PKG=./internal/domain` で調べます。Lean 側のモデルを変更した場合は `make spec` で判断表の差分も確認してください。

例えば依頼の受理に失敗するケースなら、同じパッケージ・同じサブテストをメモリ上と実ファイルで順に実行します。`RUN` の指定は Go の `-run` と同じです。対象のテストやサブテストが1件もないときは `make unit` と `make contract` が失敗します。`contract` の対象は `usecase`、`host`、`teststore` です。

```sh
make unit PKG=./internal/usecase RUN='^TestAdmissionAbortsOnRepositoryFailure$/^saveTurn-1$'
make contract PKG=./internal/usecase RUN='^TestAdmissionAbortsOnRepositoryFailure$/^saveTurn-1$'
```

変更した行の変異だけを調べたいときは `SINCE` に比較元の Git リビジョンを指定します。結果はパッケージ別の `diff/mutation.json` に出ます。`ONLY` と `SINCE` は併用できません。`MIN_SCORE` は必要なときだけ指定する変異スコアの下限です。文カバレッジの下限とは独立しています。gomutator のスコアにはタイムアウトが含まれます。検出数を報告するときは `killed` と `timeout` を分けてください。

```sh
make mutate-unit PKG=./internal/terminal SINCE=HEAD~1
make mutate-unit PKG=./internal/usecase MIN_SCORE=95
```

判断だけを検証できる場合は、対象パッケージに入力と期待値を明記した短いテストを置きます。ユースケースのテストでは、失敗させる Repository と失敗の時点を選び、戻り値、確定したデータ、外部呼び出しの有無を検証します。タイムアウトはアサーションによる検出と分けて確認します。
