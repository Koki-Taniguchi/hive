package terminal

import (
	"fmt"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Only project the private file onto labels and startup arguments. The
// service rechecks access and chooses the effective mode on every turn.
func (c Client) settings(warn bool) domain.Settings {
	if c.Settings == nil {
		return domain.Settings{}
	}
	cfg, err := c.Settings()
	if err != nil || cfg.Validate() != nil {
		if warn {
			fmt.Fprintln(c.Err, "userdata/settings.json を読み込めません。設定と権限を確認してください。")
		}
		return domain.Settings{}
	}
	return cfg
}

// A scratch project is assigned by the host when the first request is
// admitted. A detached reply carries just the thread and request IDs.
func scratchProject(id string, status *usecase.ThreadStatus) (string, bool) {
	if status == nil || status.Thread.ID != id {
		return "", false
	}
	th := status.Thread
	if !th.Workspace.Scratch || th.Project == "" || th.Workspace.Directory != th.Project {
		return "", false
	}
	return th.Project, true
}

func (c Client) settingsStatus(dir, provider string, budget int, scratch bool) {
	if scratch {
		dir = ""
	}
	cfg := c.settings(true)
	v := cfg.Choose(dir, provider)
	if v.Disabled {
		fmt.Fprintf(c.Out, "このプロジェクトでは %s への送信が無効です\n", field(v.Provider))
	}
	origin := "組み込み"
	if budget != 0 {
		origin = "起動引数"
	} else {
		budget = v.HistoryBudget
		if cfg.Projects[dir].HistoryBudget != 0 {
			origin = "プロジェクト設定"
		} else if budget != 0 {
			origin = "全体設定"
		}
	}
	limit, _ := domain.HistoryBudget(budget)
	fmt.Fprintf(c.Out, "履歴の上限  %d バイト（%s）\n", limit, origin)
	user, project := cfg.Instructions(dir)
	if user != "" {
		fmt.Fprintln(c.Out, "共通指示  全体設定")
	}
	if project != "" {
		fmt.Fprintln(c.Out, "共通指示  プロジェクト設定")
	}
}
