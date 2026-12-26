package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	remoteinfra "github.com/Koki-Taniguchi/hive/internal/infra/remote"
	"github.com/Koki-Taniguchi/hive/internal/infra/sysservice"
	"github.com/Koki-Taniguchi/hive/internal/remote"
	"github.com/Koki-Taniguchi/hive/internal/service"
)

const authUsage = `usage: hive auth <command> [flags]

Commands:
  pairing list | revoke <id>
  session list | revoke <id>
  token create --label NAME [--level read_only|standard|full_access] [--scopes read,write]
`

const envUsage = `usage: hive environment <command> [flags]

Commands:
  name [NEW_NAME]          Show or set this environment's name
  link list                List configured one-way environment links
  link add [flags]         Add a link to another hive environment
  link revoke <id|name>    Revoke an environment link and delete its token
  link test <id|name>      Check connectivity to a linked environment
`

func managePair(ctx context.Context, home string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	label := fs.String("label", "", "pairing label (e.g. laptop)")
	level := fs.String("level", string(remote.LevelStandard), "read_only | standard | full_access")
	scopesRaw := fs.String("scopes", "", "comma-separated scopes for standard level (read,write,scm,files,terminal)")
	ttl := fs.Duration("ttl", remote.DefaultPairingTTL, "code expiration duration")
	if err := parseOptions(fs, args, out); err != nil {
		return err
	}
	lvl, err := parseAccessLevel(*level)
	if err != nil {
		return err
	}
	scopes, err := parseScopes(*scopesRaw)
	if err != nil {
		return err
	}
	store := remoteinfra.NewStore(home)
	now := time.Now().UTC()
	p, code, err := store.CreatePairing(ctx, *label, lvl, scopes, *ttl, now)
	if err != nil {
		return err
	}
	listen, pub, _ := store.Endpoints()
	if listen == "" {
		listen = service.DefaultListenAddr
	}
	base := "http://" + listen
	if pub != "" {
		base = pub
	}
	fmt.Fprintf(out, "Pairing ID: %s (%s)\n", p.ID, p.Label)
	fmt.Fprintf(out, "Level:      %s\n", p.Level)
	fmt.Fprintf(out, "Code:       %s (one-time, expires %s)\n", code, p.ExpiresAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(out, "Exchange:   POST %s/api/v1/pair/exchange\n", base)
	return nil
}

func manageAuth(ctx context.Context, home string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" || len(args) > 1 && helpFlag(args[1]) {
		fmt.Fprint(out, authUsage)
		return nil
	}
	store := remoteinfra.NewStore(home)
	now := time.Now().UTC()

	switch args[0] {
	case "pairing":
		if len(args) < 2 || args[1] == "list" || args[1] == "ls" {
			if _, err := parseArgs("auth pairing list", 0, 0, args[min(2, len(args)):], out); err != nil {
				return err
			}
			items, err := store.ListPairings()
			if err != nil {
				return err
			}
			if len(items) == 0 {
				fmt.Fprintln(out, "No pairing codes.")
				return nil
			}
			for _, p := range items {
				state := "active"
				switch {
				case !p.RevokedAt.IsZero():
					state = "revoked"
				case !p.UsedAt.IsZero():
					state = "used"
				case !p.Active(now):
					state = "expired"
				}
				fmt.Fprintf(out, "%-20s  %-8s  %-11s  expires=%-20s  %s\n",
					p.ID, state, p.Level, p.ExpiresAt.UTC().Format(time.RFC3339), p.Label)
			}
			return nil
		}
		if args[1] == "revoke" {
			id, err := parseID("auth pairing revoke <id>", args[2:], out)
			if err != nil {
				return err
			}
			ok, err := store.RevokePairing(ctx, id, now)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("pairing %q not found", id)
			}
			fmt.Fprintf(out, "Revoked pairing %s\n", id)
			return nil
		}
		return errors.New("usage: hive auth pairing list | revoke <id>")

	case "session":
		if len(args) < 2 || args[1] == "list" || args[1] == "ls" {
			if _, err := parseArgs("auth session list", 0, 0, args[min(2, len(args)):], out); err != nil {
				return err
			}
			items, err := store.ListSessions()
			if err != nil {
				return err
			}
			if len(items) == 0 {
				fmt.Fprintln(out, "No sessions.")
				return nil
			}
			for _, s := range items {
				state := "active"
				switch {
				case !s.RevokedAt.IsZero():
					state = "revoked"
				case !s.Active(now):
					state = "expired"
				}
				fmt.Fprintf(out, "%-20s  %-8s  %-11s  last_used=%-20s  %s\n",
					s.ID, state, s.Level, s.LastUsedAt.UTC().Format(time.RFC3339), s.Label)
			}
			return nil
		}
		if args[1] == "revoke" {
			id, err := parseID("auth session revoke <id>", args[2:], out)
			if err != nil {
				return err
			}
			ok, err := store.RevokeSession(ctx, id, now)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("session %q not found", id)
			}
			fmt.Fprintf(out, "Revoked session %s\n", id)
			return nil
		}
		return errors.New("usage: hive auth session list | revoke <id>")

	case "token":
		if len(args) < 2 || args[1] != "create" {
			return errors.New("usage: hive auth token create --label NAME [--level standard] [--scopes read,write]")
		}
		fs := flag.NewFlagSet("auth token create", flag.ContinueOnError)
		label := fs.String("label", "", "token label")
		level := fs.String("level", string(remote.LevelStandard), "read_only | standard | full_access")
		scopesRaw := fs.String("scopes", "read,write", "comma-separated scopes")
		if err := parseOptions(fs, args[2:], out); err != nil {
			return err
		}
		lvl, err := parseAccessLevel(*level)
		if err != nil {
			return err
		}
		scopes, err := parseScopes(*scopesRaw)
		if err != nil {
			return err
		}
		sess, rawToken, err := store.CreateSession(ctx, *label, lvl, scopes, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Session ID: %s (%s)\n", sess.ID, sess.Label)
		fmt.Fprintf(out, "Level:      %s\n", sess.Level)
		fmt.Fprintf(out, "Token:      %s (shown once; expires after 30d idle)\n", rawToken)
		return nil

	default:
		return fmt.Errorf("unknown auth command %q\n\n%s", args[0], authUsage)
	}
}

func manageEnvironment(ctx context.Context, home string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" || len(args) > 1 && helpFlag(args[1]) {
		fmt.Fprint(out, envUsage)
		return nil
	}
	store := remoteinfra.NewStore(home)
	now := time.Now().UTC()

	switch args[0] {
	case "name":
		words, err := parseArgs("environment name [NEW_NAME]", 0, len(args), args[1:], out)
		if err != nil {
			return err
		}
		if len(words) == 0 {
			name, err := store.EnvironmentName()
			if err != nil {
				return err
			}
			fmt.Fprintln(out, name)
			return nil
		}
		if err := store.SetEnvironmentName(ctx, strings.Join(words, " ")); err != nil {
			return err
		}
		fmt.Fprintf(out, "Environment name set to %q\n", strings.Join(words, " "))
		return nil

	case "link":
		if len(args) < 2 || args[1] == "list" || args[1] == "ls" {
			if _, err := parseArgs("environment link list", 0, 0, args[min(2, len(args)):], out); err != nil {
				return err
			}
			links, err := store.ListLinks()
			if err != nil {
				return err
			}
			if len(links) == 0 {
				fmt.Fprintln(out, "No environment links.")
				return nil
			}
			for _, l := range links {
				state := "active"
				switch {
				case !l.RevokedAt.IsZero():
					state = "revoked"
				case !l.Active(now):
					state = "expired"
				}
				fmt.Fprintf(out, "%-20s  %-8s  %-11s  %-14s  %s\n", l.ID, state, l.Level, l.Name, l.TargetURL)
			}
			return nil
		}
		switch args[1] {
		case "add":
			fs := flag.NewFlagSet("environment link add", flag.ContinueOnError)
			name := fs.String("name", "", "link name")
			targetURL := fs.String("url", "", "target hive HTTP/HTTPS URL")
			token := fs.String("token", "", "bearer token issued by the target environment")
			level := fs.String("level", string(remote.LevelReadOnly), "read_only | standard | full_access")
			if err := parseOptions(fs, args[2:], out); err != nil {
				return err
			}
			lvl, err := parseAccessLevel(*level)
			if err != nil {
				return err
			}
			link, err := store.AddLink(ctx, *name, *targetURL, *token, lvl, now)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Added environment link %s (%s -> %s, level=%s)\n", link.ID, link.Name, link.TargetURL, link.Level)
			return nil

		case "revoke":
			id, err := parseID("environment link revoke <id|name>", args[2:], out)
			if err != nil {
				return err
			}
			ok, err := store.RevokeLink(ctx, id, now)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("environment link %q not found", id)
			}
			fmt.Fprintf(out, "Revoked environment link %s\n", id)
			return nil

		case "test":
			id, err := parseID("environment link test <id|name>", args[2:], out)
			if err != nil {
				return err
			}
			link, token, ok, err := store.GetLink(id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("environment link %q not found", id)
			}
			if !link.Active(now) {
				return errors.New("environment link is revoked or expired")
			}
			client := &remoteinfra.HTTPClient{BaseURL: link.TargetURL, Token: token, Link: &link}
			info, err := client.Health(ctx)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Link %s OK: env=%s version=%s\n", link.Name, info.Environment, info.Version)
			return nil

		default:
			return errors.New("usage: hive environment link list | add | revoke | test")
		}

	default:
		return fmt.Errorf("unknown environment command %q\n\n%s", args[0], envUsage)
	}
}

func printMCPURL(home string, out io.Writer) error {
	store := remoteinfra.NewStore(home)
	listen, pub, err := store.Endpoints()
	if err != nil {
		return err
	}
	if listen == "" {
		listen = service.DefaultListenAddr
	}
	envName, _ := store.EnvironmentName()
	fmt.Fprintf(out, "Environment: %s\n", envName)
	fmt.Fprintf(out, "Local MCP:   http://%s/mcp\n", listen)
	fmt.Fprintf(out, "SSE Events:  http://%s/mcp/events\n", listen)
	if pub != "" {
		fmt.Fprintf(out, "Public MCP:  %s/mcp\n", pub)
	}
	fmt.Fprintln(out, "Auth:        Authorization: Bearer <token> (create with 'hive auth token create --label <name>')")
	return nil
}

func printOverallStatus(ctx context.Context, home string, server host.Executor, mgr sysservice.Manager, out io.Writer) error {
	store := remoteinfra.NewStore(home)
	envName, _ := store.EnvironmentName()
	listen, pub, _ := store.Endpoints()
	if listen == "" {
		listen = service.DefaultListenAddr
	}
	sessions, _ := store.ListSessions()
	links, _ := store.ListLinks()
	now := time.Now().UTC()
	activeSess := 0
	for _, s := range sessions {
		if s.Active(now) {
			activeSess++
		}
	}
	activeLinks := 0
	for _, l := range links {
		if l.Active(now) {
			activeLinks++
		}
	}

	fmt.Fprintf(out, "Environment: %s (hive %s)\n", envName, hiveVersion)
	if server == nil {
		fmt.Fprintln(out, "Daemon:      stopped")
	} else if v, err := serverCommand(ctx, server, host.ServerStatus); err == nil {
		fmt.Fprintf(out, "Daemon:      running (PID %d, running=%d, workers=%d, calls=%d)\n", v.PID, v.Running, v.Workers, v.Calls)
	} else {
		fmt.Fprintf(out, "Daemon:      unreachable (%s)\n", err.Error())
	}
	installed, running, _, _ := mgr.Status(ctx, service.DefaultLaunchdLabel)
	svcState := "not installed"
	if installed && running {
		svcState = "running"
	} else if installed {
		svcState = "stopped"
	}
	fmt.Fprintf(out, "OS Service:  %s\n", svcState)
	fmt.Fprintf(out, "Remote API:  http://%s (MCP: /mcp)\n", listen)
	if pub != "" {
		fmt.Fprintf(out, "Public URL:  %s\n", pub)
	}
	fmt.Fprintf(out, "Access:      %d active sessions, %d active environment links\n", activeSess, activeLinks)
	return nil
}

func parseAccessLevel(raw string) (remote.AccessLevel, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "standard":
		return remote.LevelStandard, nil
	case "read_only", "readonly", "read":
		return remote.LevelReadOnly, nil
	case "full_access", "full":
		return remote.LevelFull, nil
	default:
		return "", fmt.Errorf("unknown access level %q (valid: read_only, standard, full_access)", raw)
	}
}

func parseScopes(raw string) ([]remote.Scope, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []remote.Scope
	for part := range strings.SplitSeq(raw, ",") {
		s := remote.Scope(strings.ToLower(strings.TrimSpace(part)))
		switch s {
		case remote.ScopeRead, remote.ScopeWrite, remote.ScopeSCM, remote.ScopeFiles, remote.ScopeTerminal, remote.ScopeFull:
			out = append(out, s)
		default:
			return nil, fmt.Errorf("unknown scope %q (valid: read, write, scm, files, terminal, full_access)", part)
		}
	}
	return out, nil
}
