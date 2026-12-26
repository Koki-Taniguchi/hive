package host

import (
	"context"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Each group is a consumer-side port. Command routing, observers and queue
// workers can be exercised without the transaction runner or the CLI drivers.
type Turns interface {
	Send(context.Context, usecase.Submit, agent.Hooks) (usecase.Outcome, error)
	Ask(context.Context, usecase.Submit, []usecase.AsideExchange, usecase.Progress, agent.Hooks) (usecase.Aside, error)
	Translate(ctx context.Context, thread, project, language, text string) (usecase.Translation, error)
	PrepareTurn(context.Context, usecase.Submit) error
	PrepareComparison(context.Context, usecase.Submit, []string) (usecase.Comparison, error)
	ObservedTurn(context.Context, domain.Effect) (domain.Turn, error)
	PriorSteer(ctx context.Context, thread, run, key, text string) (agent.Delivery, error)
}

type Queues interface {
	Enqueue(context.Context, usecase.Submit, string) (usecase.EnqueueResult, error)
	Queue(ctx context.Context, thread, server string) (usecase.QueueView, error)
	ChangeQueue(ctx context.Context, thread, server string, change usecase.QueueChange) error
	RunNext(ctx context.Context, thread, server string, hooks agent.Hooks) (usecase.Outcome, error)
	RecoverThread(context.Context, string) error
}

type Threads interface {
	Find(context.Context, catalog.Query) ([]domain.Thread, error)
	Context(context.Context, string) (usecase.Timeline, error)
	Show(context.Context, string) (usecase.Timeline, error)
	Status(ctx context.Context, thread, server string) (usecase.ThreadStatus, error)
	Organize(context.Context, string, usecase.ThreadChange) error
	Compact(context.Context, string) (int, error)
	ClearFor(ctx context.Context, thread, run string) error
	SetGoal(ctx context.Context, thread, text string, expected uint64) error
	ResolveGoal(ctx context.Context, thread string, accept bool, expected uint64) error
	Configure(ctx context.Context, thread, provider, model string) error
}

type Workspaces interface {
	Inspect(ctx context.Context, thread, key string, query domain.Inspection) (string, error)
	Rewind(ctx context.Context, thread, key string, options usecase.Rewind) error
	Move(ctx context.Context, thread, dir string) error
}

type Memory interface {
	ReadNotes(ctx context.Context, project, name, query string) (domain.Memory, error)
	ChangeNote(ctx context.Context, project, name string, text *string, expected *uint64, undo bool) error
	SetAutomatic(ctx context.Context, project string, on bool) error
}

type ModelQueries interface {
	Models(ctx context.Context, project, provider string, refresh bool) (models.Catalog, error)
	CheckModels(ctx context.Context, project, provider string, requested bool) (models.Catalog, error)
}

type UsageQueries interface {
	CheckUsage(ctx context.Context, provider string, refresh bool) ([]usecase.Observation, error)
	Report(ctx context.Context, thread, period, model, group string) (meter.Report, error)
	Usage(context.Context, string) ([]usecase.Observation, error)
}

type Services struct {
	Turns
	Queues
	Threads
	Workspaces
	Memory
	UsageQueries
	ModelQueries
}

// Bind wires all ports to the same application instance.
func Bind(s *usecase.Service) Services {
	return Services{Turns: s, Queues: s, Threads: s, Workspaces: s, Memory: s, UsageQueries: s, ModelQueries: s}
}
