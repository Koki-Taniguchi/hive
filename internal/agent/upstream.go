package agent

import (
	"context"
	"io"
)

// Upstream handles one MCP stdio connection in the owner process. Its
// credentials and launch configuration must never enter a provider request.
type Upstream func(context.Context, io.ReadCloser, io.WriteCloser) error

// Connector is a service that the user connected to a CLI's own account, such as
// a claude.ai connector or a ChatGPT app. Only that CLI can use it.
type Connector struct {
	ID   string // the address for Claude, the app ID for Codex
	Name string
	// NeedsAuth means that the user has to sign in on the CLI's website.
	NeedsAuth bool
}

type Upstreams struct {
	// Connectors are the ones that the user allowed, by provider.
	Connectors map[string][]Connector
	Identity   string
	Servers    map[string]Upstream
	Warning    string
}

// SelectUpstreams resolves an already loaded settings snapshot. It performs
// no I/O and cannot start programs. Each stream is started on first connect.
type SelectUpstreams func(project, dir string) *Upstreams
