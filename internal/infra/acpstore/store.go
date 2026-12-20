// Package acpstore persists generic ACP Registry and custom ACP agent specs
// under <HIVE_HOME>/userdata/acp_agents.json (ACP-01, ACP-02).
package acpstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/acpclient"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
)

const acpAgentsFile = "acp_agents.json"

type agentsDoc struct {
	Version int                   `json:"version"`
	Agents  []acpclient.AgentSpec `json:"agents"`
}

// Store manages installed/configured generic ACP agents.
type Store struct {
	home  string
	store private.Store
}

func NewStore(home string) Store {
	return Store{
		home:  home,
		store: private.Store{Dir: filepath.Join(home, "userdata")},
	}
}

func (s Store) List() ([]acpclient.AgentSpec, error) {
	var doc agentsDoc
	err := s.store.Read(acpAgentsFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := slices.Clone(doc.Agents)
	slices.SortFunc(out, func(a, b acpclient.AgentSpec) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s Store) Get(id string) (acpclient.AgentSpec, bool, error) {
	agents, err := s.List()
	if err != nil {
		return acpclient.AgentSpec{}, false, err
	}
	for _, a := range agents {
		if a.ID == id {
			return a, true, nil
		}
	}
	return acpclient.AgentSpec{}, false, nil
}

// Save validates and stores an ACP agent spec (replacing any existing entry with the same ID).
func (s Store) Save(ctx context.Context, spec acpclient.AgentSpec) (acpclient.AgentSpec, error) {
	if spec.Source == "" {
		spec.Source = acpclient.SourceCustom
	}
	if spec.Source == acpclient.SourceRegistry && spec.Version != "" && spec.InstallDir == "" && s.home != "" {
		dir, err := acpclient.InstallPath(s.home, spec.ID, spec.Version)
		if err != nil {
			return acpclient.AgentSpec{}, err
		}
		spec.InstallDir = dir
	}
	if err := spec.Validate(); err != nil {
		return acpclient.AgentSpec{}, err
	}
	err := s.store.Locked(ctx, acpAgentsFile, func(d private.Document) error {
		var doc agentsDoc
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		replaced := false
		for i, existing := range doc.Agents {
			if existing.ID == spec.ID {
				doc.Agents[i] = spec
				replaced = true
				break
			}
		}
		if !replaced {
			doc.Agents = append(doc.Agents, spec)
		}
		return d.Write(doc)
	})
	return spec, err
}

// AddFromRegistry adds one built-in ACP Registry entry by ID (optionally overriding command/version).
func (s Store) AddFromRegistry(ctx context.Context, id, commandOverride, version string) (acpclient.AgentSpec, error) {
	for _, item := range acpclient.BuiltinRegistry() {
		if item.ID == id {
			if strings.TrimSpace(commandOverride) != "" {
				item.Command = strings.TrimSpace(commandOverride)
			}
			if strings.TrimSpace(version) != "" {
				item.Version = strings.TrimSpace(version)
			}
			return s.Save(ctx, item)
		}
	}
	return acpclient.AgentSpec{}, fmt.Errorf("agent %q not found in built-in ACP registry", id)
}

func (s Store) Remove(ctx context.Context, id string) (bool, error) {
	removed := false
	err := s.store.Locked(ctx, acpAgentsFile, func(d private.Document) error {
		var doc agentsDoc
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, existing := range doc.Agents {
			if existing.ID == id {
				doc.Agents = slices.Delete(doc.Agents, i, i+1)
				removed = true
				return d.Write(doc)
			}
		}
		return nil
	})
	return removed, err
}
