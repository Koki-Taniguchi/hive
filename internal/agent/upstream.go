package agent

import (
	"context"
	"io"
)

// Upstream handles one MCP stdio connection in the owner process. Its
// credentials and launch configuration must never enter a provider request.
type Upstream func(context.Context, io.ReadCloser, io.WriteCloser) error

type Upstreams struct {
	Identity string
	Servers  map[string]Upstream
	Warning  string
}

// SelectUpstreams resolves an already loaded settings snapshot. It performs
// no I/O and cannot start programs. Each stream is started on first connect.
type SelectUpstreams func(project, dir string) *Upstreams
