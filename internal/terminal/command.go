// Package terminal parses CLI commands and renders plain terminal text.
// It knows the host contract, not the storage format or provider protocols.
package terminal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/mention"
)

const Help = `hive [ディレクトリ | 本文]                対話を開始（/help で操作一覧）
hive -c, --continue [本文]                 このプロジェクトの直近の会話を再開
hive -r, --resume [ID または名前] [本文]    一覧から選択、または直接再開
hive resume [--last] [--all] [ID] [本文]    --all は別プロジェクトを含む
hive fork [--last] [ID] [本文]              以前の会話から分岐
hive -p, --print [本文]                     1回だけ送信。省略時は標準入力
hive exec [resume] [オプション] [本文]     非対話で実行
  -C, --cd パス    -m, --model 名前    --provider codex|claude|agy|pi
  --permission-mode モード            plan で計画を依頼。権限の選択肢は /permissions
  --auto                              Auto モード（自動審査）で起動
  --dangerous, --dangerously-skip-permissions  確認なしで全許可（セッション継続）
  --effort low|medium|high|xhigh|max  推論の強さを指定
  --orch                              ロール別自動モデル選択＆自律委任を有効化
  --file パス[#L開始-L終了]            次の送信に添付。複数指定可
  --history-budget 数値               引き継ぐ履歴の上限（1024〜64000 バイト）
  --mcp                               現在の会話の読み返しを許可
  --verbose                           作業の詳細を標準エラーに表示
  --fork-session   --no-memory         --output-format text|json（-p のみ）
  会話の再開には hive の履歴を使います。各 CLI には毎回新しい会話を渡します。
hive serve [--idle-timeout 30m]           ローカルサーバーを起動
hive serve status | stop                   動作確認・待機中のサーバーを停止
hive providers [--verbose | --json]        CLI のパスと対応機能を表示
hive providers --models [--provider NAME] [--refresh] [--json]
                                          選択できるモデルを表示
hive import --help                        選んだ CLI の過去の会話を取り込む
hive mcp --help                           外部 MCP サーバーの登録と確認
hive upgrade [--dry-run] [--json] [名前...]  CLI を一括・個別に更新
hive thread start [オプション] [パス] 本文
hive thread send  [オプション] ID 本文
hive thread list [--project パス] [--state 状態]
hive thread search [--project パス] [--exact] 検索語
hive thread show ID | context ID | compact ID | clear ID
hive thread follow ID リクエストID         その実行の応答を最後まで表示
hive thread fork [--at 実行ID] [開始オプション] ID 本文
hive thread rewind [--before] [--files] ID 実行ID
hive thread move ID パス                  会話を区切り作業先を変更（ファイルは保持）
hive git status|branches|commits|worktrees ID
hive git diff [--source working|base|commit|turn] [--revision 参照]
              [--path パス] [--search 文字列] [--ignore-space] ID [実行ID]
  --path パス、--search 検索語、--ignore-space で差分を絞り込む
hive thread rename ID タイトル | retitle ID
hive thread pin ID | unpin ID | settle ID | archive ID | restore ID
hive thread snooze ID 期間                例 30m、2h、RFC3339、forever、reset（利用枠）
hive thread undo-state ID                 直前の状態変更を5秒以内に取り消し
hive thread configure [--provider 名前] [--model 名前] ID
hive thread stop ID リクエストID          常駐中のその実行だけを停止
hive thread status ID                      実行ID・追加指示の可否・待機数を表示
hive thread steer [--steer-id 名前] ID リクエストID 本文
                                           実行中の Codex・Pi に追加指示
hive queue add [送信オプション] ID 本文   次のターンに登録（サーバーを自動起動）
hive queue list ID                        未送信の依頼を順に表示
hive queue edit ID リクエストID 本文      未送信の本文を差し替え
hive queue cancel ID リクエストID         未送信の依頼を取り消し
hive queue now ID リクエストID            次に実行。保留中はこの1件だけ
hive queue pause ID | resume ID           待機列を保留・再開
hive usage [ID]                            記録した直近の使用量
hive usage --refresh [--provider 名前 | --all]   会話を始めずに利用枠を取得
hive usage --since 24h|7d|30d|90d [--model 名前] [ID]  期間別集計
hive memory list | show 名前 | search 検索語
hive memory set 名前 本文 | remove 名前 | undo
hive memory auto on|off                   このプロジェクトで自動更新を許可・解除
  --global で全体メモを選択。変更時は --if-revision 番号 で競合を検出

start の作業領域
  --worktree                       専用ブランチ・作業ディレクトリを作成
  --branch 名前 --base 参照         新しいブランチ名と分岐元（既定 HEAD）
  --scratch                        プロジェクトなしの専用ディレクトリを作成
  --checkpoints                    未追跡を含めターン前後を記録（Git 除外は対象外）

start / send のオプション
  --provider codex|claude|agy|pi   初期値 codex。Pi は会話のみ
  --provider CLI[/モデル] を複数指定すると -p または thread start で並行比較
  --model 名前                     Default で CLI の既定に戻す
  --permission-mode モード         plan、default、workspace-write、acceptEdits、auto など
  --file パス[#L開始-L終了]          テキストを添付（キューと新規作業先では利用不可）
  --request-id ID                  同じ操作の再送に使用
  --memory                         プロジェクトメモを共有
  --global-memory                  全体メモを共有（--memory と併用可）
  --no-memory                      この依頼ではメモの共有と自動更新を停止
  --mcp                            hive の道具で現在の会話を参照
  --memory-write                   この依頼だけプロジェクトメモの自動更新を許可
  --read-threads                   同じプロジェクトの他スレッドの読み取りを許可
  --history-budget 数値            引き継ぎ量の上限（1024〜64000、既定16000）
  --detach                         受理直後に戻る（サーバーを自動起動）
  --queue                          send を待機列に登録（--detach と併用不可）
  本文に - を指定すると標準入力を使用。承認要求は対話画面以外では拒否。
thread / queue / usage / memory は --json 対応。オプションは位置引数の前に指定。
list の状態は active、running、pinned、settled、snoozed、archived、all。
memory の対象はカレントディレクトリ。--project パス で変更。
`

// Projects resolves paths in the caller's workspace. IsDir recognizes the
// positional directory shortcut without interpreting other text as a path.
type Projects interface {
	IsDir(path string) bool
	Resolve(path string) (string, error)
}

type Client struct {
	Projects     Projects
	Files        mention.Reader
	ListFiles    func(dir string) []string
	SaveRole     func(ctx context.Context, roleID string, spec *domain.MemberSpec) error
	DefaultOrch  bool
	ANSI         bool
	NoColor      bool
	Raw          func() (func(), error)
	Width        func() int
	Capabilities func(string) agent.Capabilities
	Activity     string
	Verbose      bool
	Settings     func() (domain.Settings, error)
	Connect      func(context.Context, bool) (host.Executor, error)
	API          host.Executor
	In           io.Reader
	Out, Err     io.Writer
	Interactive  bool
}

// Resolve only after parsing. A bad --detach option or a prompt containing
// "--queue" must not start a new process.
func (c *Client) bind(ctx context.Context, persistent bool) error {
	if c.Connect == nil {
		return nil
	}
	server, err := c.Connect(ctx, persistent)
	if err == nil {
		c.API = server
	}
	return err
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func commandFlags(name string, machine *bool) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(machine, "json", false, "")
	return f
}

func parseCommand(projects Projects, in io.Reader, args []string, opts *clientOptions) (host.Request, bool, error) {
	if len(args) > 0 && args[0] == "usage" {
		return usageRequest(args[1:], "", false, "")
	}
	if len(args) < 2 {
		return host.Request{}, false, errLaunch
	}
	group, op, tail := args[0], args[1], args[2:]
	switch group {
	case "providers":
		if op == "--models" {
			return modelRequest(projects, tail)
		}
	case "memory":
		return parseMemory(projects, in, op, tail)
	case "git":
		return parseInspection(op, tail, "")
	case "queue":
		if op == "add" {
			return parseThread(projects, in, "send", tail, true, opts)
		}
		return parseQueue(in, op, tail)
	case "thread":
		return parseThread(projects, in, op, tail, false, opts)
	}
	return host.Request{}, false, errLaunch
}

func (c Client) Run(ctx context.Context, args []string) int {
	var err error
	machine := false
	var q host.Request
	if len(args) == 0 || (args[0] != "thread" && args[0] != "memory" && args[0] != "usage" && args[0] != "queue" && args[0] != "git" && args[0] != "providers") {
		q, machine, err = c.start(ctx, args)
	} else {
		var opts clientOptions
		q, machine, err = parseCommand(c.Projects, c.In, args, &opts)
		c.Verbose = opts.verbose
		if err == nil {
			err = c.bind(ctx, q.Detach || q.Op == host.Enqueue || q.Op == host.ChangeQueue && (q.Change.Action == "now" || q.Change.Action == "resume"))
		}
		if err == nil && len(opts.files) != 0 {
			q.Submit.Files, err = c.threadFiles(ctx, q.Submit, opts.files)
		}
	}
	if err == nil && q.Op == host.Compare {
		var code int
		code, err = c.compare(ctx, q, machine)
		if err == nil {
			return code
		}
	}
	if err == nil && q.Op != "" {
		var r host.Response
		r, err = c.call(ctx, q, machine, nil)
		if err == nil && r.Steered != nil && r.Steered.Delivery != agent.Accepted && r.Steered.Delivery != agent.Queued {
			return 1
		}
		if err == nil && r.Outcome != nil {
			switch r.Outcome.Turn.Status {
			case domain.Interrupted:
				return 130
			case domain.Failed:
				return 1
			}
		}
	}
	if err == nil {
		return 0
	}
	if machine {
		_ = json.NewEncoder(c.Err).Encode(map[string]string{"error": err.Error()})
	} else {
		fmt.Fprintln(c.Err, "hive:", Safe(err.Error()))
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}

func split(s string) (string, string) {
	k, v, _ := strings.Cut(s, " ")
	return k, strings.TrimSpace(v)
}
