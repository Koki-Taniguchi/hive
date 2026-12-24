package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

const (
	maxServiceText  = 100 << 10
	maxServiceBrief = 200
)

// ServiceCache keeps tool definitions between turns. It is only an aid: whether
// a call needs the user's answer is always decided from the live definition.
type ServiceCache interface {
	LoadServiceTools(provider, id string) []agent.ServiceTool
	SaveServiceTools(provider, id string, tools []agent.ServiceTool)
}

type connectedService struct {
	provider  string
	connector agent.Connector
}

// otherServices are the allowed connectors that the CLI of this turn does not
// have itself. Codex calls a tool without a model, so it is preferred.
func (s *Service) otherServices(all map[string][]agent.Connector, own, project string, settings domain.Settings) []connectedService {
	seen := map[string]bool{}
	for _, c := range all[own] {
		seen[strings.ToLower(c.Name)] = true
	}
	var out []connectedService
	for _, provider := range []string{"codex", "claude"} {
		if provider == own || len(all[provider]) == 0 || settings.Choose(project, provider).Disabled ||
			s.CheckProvider != nil && s.CheckProvider(provider) != nil || s.Installed != nil && !s.Installed(provider) {
			continue
		}
		for _, c := range all[provider] {
			if key := strings.ToLower(c.Name); c.Name != "" && !seen[key] {
				seen[key] = true
				out = append(out, connectedService{provider, c})
			}
		}
	}
	return out
}

func serviceNames(services []connectedService) string {
	var names []string
	for _, v := range services {
		names = append(names, v.connector.Name)
	}
	return strings.Join(names, "\n")
}

func serviceGuide(names string) string {
	if names == "" {
		return ""
	}
	quoted, _ := json.Marshal(strings.Split(names, "\n"))
	return fmt.Sprintf(agent.ServiceGuide, quoted)
}

// useService answers the service tools of a running turn. Problems become text,
// so that the agent learns why nothing happened.
func (s *Service) useService(ctx context.Context, services []connectedService, run string, h agent.Hooks, a agent.ToolInput) (agent.Child, error) {
	i := slices.IndexFunc(services, func(v connectedService) bool { return v.connector.Name == a.Service })
	if i < 0 || !a.ValidService(serviceNames(services)) || a.Op == "service_call" && !a.ValidServiceCall(serviceNames(services)) {
		return agent.Child{}, ErrToolDenied
	}
	v := services[i]
	conn, err := s.Agents.Resolve(v.provider, "")
	if err != nil {
		return agent.Child{}, err
	}
	if conn.ReadServiceTools == nil || conn.CallService == nil {
		return agent.Child{}, ErrToolDenied
	}
	unlock, ok, err := s.Locks.TryUseProvider(ctx, v.provider)
	if err != nil {
		return agent.Child{}, err
	}
	if !ok {
		return serviceProblem(fmt.Errorf("%s is being upgraded", v.provider)), nil
	}
	defer unlock()
	if a.Op == "service_tools" {
		text, err := s.serviceTools(ctx, conn, v, a)
		if err != nil {
			return serviceProblem(err), nil
		}
		return serviceData(text), nil
	}
	reply, err := conn.CallService(ctx, v.connector, a.Tool, a.Arguments, func() bool {
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, a.Arguments, "", "  ")
		return h.Ask(run, "hive "+a.Service+": "+a.Tool, pretty.String())
	})
	if err != nil {
		return serviceProblem(err), nil
	}
	if reply.Failed {
		reply.Text = "The service reported an error:\n" + reply.Text
	}
	return serviceData(reply.Text), nil
}

func serviceData(text string) agent.Child {
	if len(text) > maxServiceText {
		text = strings.ToValidUTF8(text[:maxServiceText], "") + "\n[truncated by hive; ask the service for less]"
	}
	return agent.Child{Status: "ok", Text: string(agent.Untrusted(text))}
}

func serviceProblem(err error) agent.Child {
	text := "Not run: " + err.Error() + "."
	if errors.Is(err, agent.ErrServiceUnclear) {
		text = "No result: " + err.Error() + ". Check the service before you try again."
	}
	return agent.Child{Status: "failed", Text: text}
}

func (s *Service) serviceTools(ctx context.Context, conn agent.Connection, v connectedService, a agent.ToolInput) (string, error) {
	var list []agent.ServiceTool
	if s.ServiceCache != nil {
		list = s.ServiceCache.LoadServiceTools(v.provider, v.connector.ID)
	}
	save := func() {
		if s.ServiceCache != nil {
			s.ServiceCache.SaveServiceTools(v.provider, v.connector.ID, list)
		}
	}
	find := func() int {
		return slices.IndexFunc(list, func(t agent.ServiceTool) bool { return t.Name == a.Tool })
	}
	if len(list) == 0 || a.Tool != "" && find() < 0 {
		fresh, err := conn.ReadServiceTools(ctx, v.connector, "")
		if err != nil {
			return "", err
		}
		list = fresh
		save()
	}
	var out any
	if a.Tool != "" {
		i := find()
		if i < 0 {
			return "", agent.ErrNoServiceTool
		}
		if list[i].Input == nil {
			one, err := conn.ReadServiceTools(ctx, v.connector, a.Tool)
			if err != nil {
				return "", err
			}
			if len(one) != 1 {
				return "", agent.ErrNoServiceTool
			}
			list[i] = one[0]
			save()
		}
		out = list[i]
	} else {
		matches := []agent.ServiceTool{}
		words := strings.Fields(strings.ToLower(a.Query))
		for _, t := range list {
			text := strings.ToLower(t.Name + " " + t.Description)
			if len(words) > 0 && !slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) }) {
				continue
			}
			t.Input = nil
			if len(t.Description) > maxServiceBrief {
				t.Description = strings.ToValidUTF8(t.Description[:maxServiceBrief], "") + "…"
			}
			matches = append(matches, t)
		}
		if len(matches) == 0 {
			// The names of all tools help more than an empty answer.
			names := make([]string, len(list))
			for i, t := range list {
				names[i] = t.Name
			}
			out = map[string]any{"matches": matches, "all_tools": names}
		} else {
			out = matches
		}
	}
	data, err := json.Marshal(out)
	return string(data), err
}
