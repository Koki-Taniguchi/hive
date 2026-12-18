package terminal

import (
	"context"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Client options stay local. In particular, an IPC peer never interprets
// --file arguments as instructions to read from its own filesystem.
type clientOptions struct {
	verbose bool
	files   fileFlags
}

type fileFlags []string

func (f *fileFlags) add(arg string) error {
	if len(*f) >= mention.MaxFiles {
		return mention.ErrLimit
	}
	if _, _, err := mention.Parse(arg); err != nil {
		return err
	}
	*f = append(*f, arg)
	return nil
}

func (f fileFlags) read(ctx context.Context, files mention.Reader, dir string) (mention.Batch, error) {
	var batch mention.Batch
	for _, arg := range f {
		next, err := batch.Attach(ctx, files, dir, arg)
		if err != nil {
			return mention.Batch{}, err
		}
		batch = next
	}
	return batch, nil
}

func (c Client) threadFiles(ctx context.Context, s usecase.Submit, args fileFlags) (mention.Batch, error) {
	dir := s.Project
	if dir == "" {
		id := s.Thread
		if id == "" {
			id = s.Parent
		}
		if id == "" {
			return mention.Batch{}, domain.ErrAttachmentWorkspace
		}
		status, err := c.checkedStatus(ctx, id)
		if err != nil {
			return mention.Batch{}, err
		}
		dir = status.Thread.Dir()
	}
	return args.read(ctx, c.Files, dir)
}
