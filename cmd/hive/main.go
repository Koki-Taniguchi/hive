// Command hive runs a local client or a persistent multi-session host.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/infra/checks"
	"github.com/Koki-Taniguchi/hive/internal/infra/gitwork"
	"github.com/Koki-Taniguchi/hive/internal/infra/ipc"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/infra/mentionfs"
	"github.com/Koki-Taniguchi/hive/internal/infra/modelcache"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	remoteinfra "github.com/Koki-Taniguchi/hive/internal/infra/remote"
	"github.com/Koki-Taniguchi/hive/internal/infra/scm"
	shellinfra "github.com/Koki-Taniguchi/hive/internal/infra/shell"
	"github.com/Koki-Taniguchi/hive/internal/infra/skillsfs"
	"github.com/Koki-Taniguchi/hive/internal/infra/stdio"
	"github.com/Koki-Taniguchi/hive/internal/infra/sysservice"
	"github.com/Koki-Taniguchi/hive/internal/infra/tty"
	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
	"github.com/Koki-Taniguchi/hive/internal/infra/workflows"
	"github.com/Koki-Taniguchi/hive/internal/managed"
	"github.com/Koki-Taniguchi/hive/internal/mcp"
	"github.com/Koki-Taniguchi/hive/internal/meter"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/provider"
	"github.com/Koki-Taniguchi/hive/internal/service"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// exits tracks CLIs that are still shutting down after their turn completed.
var exits sync.WaitGroup

// idle holds CLIs that were started while the user is typing.
var idle provider.Idle

func main() {
	os.Exit(execute(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func execute(args []string, in *os.File, out, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	defer func() { idle.Close(); exits.Wait() }()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)
	interrupts := make(chan struct{}, 1)
	var replMode atomic.Bool
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sigCh:
				if replMode.Load() {
					select {
					case interrupts <- struct{}{}:
					default:
					}
				} else {
					cancel()
					return
				}
			}
		}
	}()
	return endpoints{interrupts: interrupts, onREPL: replMode.Store}.run(ctx, args, in, out, stderr)
}
func home() (string, error) {
	path := os.Getenv("HIVE_HOME")
	if path == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(user, ".hive")
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("HIVE_HOME must be absolute")
	}
	path = filepath.Clean(path)
	// Git reports resolved paths, so they must match. The last part stays as it
	// is, because the journal refuses a home that is itself a symlink.
	if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(parent, filepath.Base(path))
	}
	return path, nil
}

func terminalFile(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && !os.SameFile(info, null)
}

func sameFile(a, b io.Writer) bool {
	x, ok := a.(*os.File)
	y, both := b.(*os.File)
	if !ok || !both {
		return false
	}
	i, err := x.Stat()
	j, err2 := y.Stat()
	return err == nil && err2 == nil && os.SameFile(i, j)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// The client and server share the same command path when tests substitute
// an in-process endpoint for a bound Unix socket.
type endpoints struct {
	connect     func(string) (host.Executor, error)
	serve       func(context.Context, string, tx.Locker, host.Executor) error
	interrupts  <-chan struct{}
	onREPL      func(bool)
	interactive bool
}

// Managed policy ceilings and explicit administrator defaults take precedence
// over the interactive DANGEROUS default.
func allowDefaultDangerous(p managed.Policy) bool {
	top := p.Ceiling()
	return p.Defaults.Permission == "" && (top == "" || top == policy.Bypass)
}

// Pin an explicit managed policy path to its startup absolute path before
// computing the server profile or loading policy so later reloads follow the
// same location even if the startup directory is renamed or replaced.
func pinManagedPolicyPath() error {
	return pinManagedPolicyPathWith(managedPolicyPath, os.Setenv)
}

func pinManagedPolicyPathWith(resolve func() (string, error), setenv func(string, string) error) error {
	policyPath, err := resolve()
	if err != nil {
		return errors.New("cannot resolve managed policy path")
	}
	if policyPath == "" {
		return nil
	}
	if err := setenv(managedinfra.EnvPolicyPath, policyPath); err != nil {
		return errors.New("cannot set managed policy path")
	}
	return nil
}

func (e endpoints) run(ctx context.Context, args []string, in *os.File, out, stderr io.Writer) int {
	fail := func(err error) int {
		if errors.Is(err, flag.ErrHelp) {
			return 0 // parseFlags has shown the usage
		}
		fmt.Fprintln(stderr, "hive:", terminal.Safe(terminal.ErrorText(err)))
		return 1
	}
	// Capture OSC 7577 resume token for this interactive process and immediately
	// remove it from the environment so child processes (CLIs, !cmd, checks,
	// daemons) never inherit it per the Program Resume Protocol security rules.
	resumeToken := os.Getenv(osc7577TokenEnv)
	if resumeToken != "" {
		_ = os.Unsetenv(osc7577TokenEnv)
	}
	serve := false
	var upPublicURL string
	var sf serveFlags
	if len(args) > 0 {
		switch args[0] {
		case "rex":
			if err := manageRex(args[1:], out); err != nil {
				return fail(err)
			}
			return 0
		case "import":
			if err := importCLI(ctx, args[1:], out, stderr); err != nil {
				return fail(err)
			}
			return 0
		case "skills":
			if err := manageSkills(ctx, args[1:], out); err != nil {
				return fail(err)
			}
			return 0
		case "mcp":
			var err error
			if len(args) > 1 && args[1] == "url" {
				if _, err := parseArgs("mcp url", 0, 0, args[2:], out); err != nil {
					return fail(err)
				}
				dir, homeErr := home()
				if homeErr != nil {
					return fail(homeErr)
				}
				err = printMCPURL(dir, out)
			} else if len(args) > 1 && (args[1] == "serve" || args[1] == "proxy") {
				err = serveTools(ctx, args[1:], in, out)
			} else {
				err = manageMCP(ctx, args[1:], in, out)
			}
			if err != nil {
				return fail(err)
			}
			return 0
		case "help", "--help", "-h":
			fmt.Fprint(out, terminal.Help)
			return 0
		case "version", "--version":
			if _, err := parseArgs("version", 0, 0, args[1:], out); err != nil {
				return fail(err)
			}
			fmt.Fprintln(out, "hive "+hiveVersion)
			return 0
		case "upgrade":
			return upgradeCLI(ctx, args[1:], out, stderr)
		case "update":
			return fail(errors.New("use hive upgrade to update provider CLIs; self-updating hive is not implemented"))
		case "providers":
			if len(args) > 1 && args[1] == "--models" {
				break
			}
			if len(args) > 1 && args[1] == "acp" {
				dir, homeErr := home()
				if homeErr != nil {
					return fail(homeErr)
				}
				if err := manageACPProviders(ctx, dir, args[2:], out); err != nil {
					return fail(err)
				}
				return 0
			}
			if len(args) == 2 && (args[1] == "help" || helpFlag(args[1])) {
				fmt.Fprint(out, terminal.CommandHelp(args))
				return 0
			}
			if err := providers(args[1:], out); err != nil {
				return fail(err)
			}
			return 0
		case "serve":
			if len(args) == 2 && args[1] == "help" || slices.ContainsFunc(args, helpFlag) {
				fmt.Fprint(out, terminal.CommandHelp(args))
				return 0
			}
			var err error
			sf, err = parseServeFlags(args[1:])
			if err != nil {
				return fail(err)
			}
			serve = sf.Op == ""
		case "up":
			fs := flag.NewFlagSet("up", flag.ContinueOnError)
			listen := fs.String("listen", service.DefaultListenAddr, "remote/MCP HTTP listen address")
			publicURL := fs.String("public-url", "", "optional public URL (e.g. Tailscale Funnel)")
			webhookAddr := fs.String("webhook-listen", "", "optional webhook HTTP listen address")
			if err := parseOptions(fs, args[1:], out); err != nil {
				return fail(err)
			}
			upPublicURL = *publicURL
			sf = serveFlags{
				IPC:           ipc.Settings{Build: serverBuild(), Version: hiveVersion},
				RemoteListen:  *listen,
				WebhookListen: *webhookAddr,
			}
			serve = true
		}
	}
	if serve {
		if err := pinManagedPolicyPath(); err != nil {
			return fail(err)
		}
		sf.IPC.Profile = serverProfile()
	}
	management := sf.Op
	cfg := sf.IPC
	webhookListen := sf.WebhookListen
	remoteListen := sf.RemoteListen
	dir, err := home()
	if err != nil {
		return fail(err)
	}
	if len(args) > 0 && args[0] == "policy" {
		if err := managePolicy(dir, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	}
	// OPS-14: fail closed if an administrator managed policy exists and is unreadable or invalid.
	activePolicy, _, hasPolicy, polErr := managedinfra.Load(dir)
	if polErr != nil {
		return fail(polErr)
	}
	if hasPolicy && webhookListen != "" && !activePolicy.WebhooksAllowed() {
		return fail(errors.New("webhook listener is disabled by managed policy"))
	}
	if len(args) > 0 && args[0] == "worktree" {
		if err := manageWorktrees(ctx, dir, args[1:], out); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) > 0 && (args[0] == "pair" || args[0] == "auth" || args[0] == "environment" || args[0] == "status") {
		var cmdErr error
		switch args[0] {
		case "pair":
			cmdErr = managePair(ctx, dir, args[1:], out)
		case "auth":
			cmdErr = manageAuth(ctx, dir, args[1:], out)
		case "environment":
			cmdErr = manageEnvironment(ctx, dir, args[1:], out)
		case "status":
			if _, err := parseArgs("status", 0, 0, args[1:], out); err != nil {
				return fail(err)
			}
			connect := e.connect
			if connect == nil {
				connect = ipc.Connect
			}
			srv, _ := connect(dir)
			cmdErr = printOverallStatus(ctx, dir, srv, sysservice.Manager{HomeDir: dir}, out)
		}
		if cmdErr != nil {
			return fail(cmdErr)
		}
		return 0
	}
	if len(args) > 0 && (args[0] == "service" || args[0] == "doctor") {
		mgr := sysservice.Manager{HomeDir: dir}
		if args[0] == "service" {
			if err := manageService(ctx, dir, args[1:], mgr, out); err != nil {
				return fail(err)
			}
			return 0
		}
		connect := e.connect
		if connect == nil {
			connect = ipc.Connect
		}
		srv, _ := connect(dir)
		if err := runDoctor(ctx, dir, args[1:], srv, mgr, out); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) > 1 && args[0] == "memory" && args[1] == "import" {
		subArgs := args[2:]
		if len(subArgs) == 1 && (subArgs[0] == "--help" || subArgs[0] == "-h" || subArgs[0] == "help") {
			if err := manageMemoryImport(ctx, subArgs, nil, out); err != nil {
				return fail(err)
			}
			return 0
		}
		var execHost host.Executor
		connect := e.connect
		if connect == nil {
			connect = ipc.Connect
		}
		if srv, connErr := connect(dir); connErr == nil && srv != nil {
			execHost = srv
		} else {
			db, dbErr := journal.Open(dir)
			if dbErr != nil {
				return fail(dbErr)
			}
			defer db.Close()
			exe, _ := os.Executable()
			service := localService(db, dir, exe)
			if recErr := service.Recover(ctx); recErr != nil {
				return fail(recErr)
			}
			execHost = host.New(host.Bind(service))
		}
		if err := manageMemoryImport(ctx, subArgs, execHost, out); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) > 0 && (args[0] == "schedule" || args[0] == "pr" || args[0] == "webhook" || args[0] == "workflow") {
		var execHost host.Executor
		needsHost := len(args) > 1 && !(len(args) > 2 && helpFlag(args[2])) && (args[1] == "run" || args[1] == "check" || args[1] == "test" || args[1] == "serve" || args[1] == "watch" || args[1] == "approve" || args[1] == "resume")
		if needsHost {
			connect := e.connect
			if connect == nil {
				connect = ipc.Connect
			}
			if srv, connErr := connect(dir); connErr == nil && srv != nil {
				execHost = srv
			} else if args[1] != "watch" || args[0] == "pr" {
				db, dbErr := journal.Open(dir)
				if dbErr != nil {
					return fail(dbErr)
				}
				defer db.Close()
				if args[0] == "pr" && args[1] == "watch" && e.connect == nil && os.Getenv("HIVE_NO_SERVER") != "1" {
					b := bootstrap{dir: dir, locks: db, connect: ipc.Connect, start: background, build: serverBuild()}
					peer, err := b.open(ctx)
					if err != nil && !errors.Is(err, errNoSocket) {
						return fail(err)
					}
					execHost = peer
				}
				if execHost == nil {
					exe, _ := os.Executable()
					service := localService(db, dir, exe)
					if recErr := service.Recover(ctx); recErr != nil {
						return fail(recErr)
					}
					execHost = host.New(host.Bind(service))
				}
			}
		}
		var cmdErr error
		switch args[0] {
		case "schedule":
			cmdErr = manageSchedules(ctx, dir, args[1:], execHost, out)
		case "pr":
			cmdErr = managePRs(ctx, dir, args[1:], execHost, scm.GitHub{}, out)
		case "webhook":
			cmdErr = manageWebhooks(ctx, dir, args[1:], execHost, out)
		case "workflow":
			cmdErr = manageWorkflows(ctx, dir, args[1:], execHost, out)
		}
		if cmdErr != nil {
			return fail(cmdErr)
		}
		return 0
	}
	db, err := journal.Open(dir)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	if management != "" {
		connect := e.connect
		if connect == nil {
			connect = ipc.Connect
		}
		server, err := connect(dir)
		if err != nil {
			return fail(err)
		}
		if err := controlServer(ctx, server, management, out); err != nil {
			return fail(err)
		}
		return 0
	}
	open := func() (*usecase.Service, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		if err := private.ReapRuns(dir); err != nil {
			fmt.Fprintln(stderr, "hive: failed to clean up temporary CLI directories")
		}
		service := localService(db, dir, exe)
		return service, service.Recover(ctx)
	}
	watcher := newBinaryWatcher()
	if watcher != nil {
		cfg.BinaryUpdated = func() bool {
			_, _, ok := watcher.Updated()
			return ok
		}
	}
	if serve {
		lease, err := ipc.AcquireServer(ctx, db)
		if err != nil {
			return fail(err)
		}
		defer lease.Release()
		if args[0] == "up" {
			if err := remoteinfra.NewStore(dir).SetEndpoints(ctx, remoteListen, upPublicURL); err != nil {
				return fail(err)
			}
		}
		service, err := open()
		if err != nil {
			return fail(err)
		}
		serveCtx, cancelServe := context.WithCancel(ctx)
		local := host.NewServer(serveCtx, host.Bind(service), func(id string, err error) {
			fmt.Fprintf(stderr, "hive queue %s: %s\n", terminal.Safe(id), terminal.Safe(err.Error()))
		})
		var workers sync.WaitGroup
		defer func() {
			cancelServe()
			local.Close()
			workers.Wait()
		}()
		// Auto-started, idle-expiring servers are driven by their interactive
		// clients, which know the current project. An always-on service also
		// keeps the default profile fresh without an attached terminal.
		if cfg.Idle == 0 && os.Getenv("HIVE_MODEL_AUTO_REFRESH") != "0" {
			watch := host.WatchModels(serveCtx, local, "")
			defer watch.Close()
		}
		disp := automation.HostDispatcher{Host: local}
		sched := &automation.Scheduler{
			Store:    automation.NewScheduleStore(dir),
			Dispatch: disp,
		}
		workers.Go(func() { sched.Start(serveCtx) })
		prMon := &automation.PRMonitor{
			Store:     automation.NewPRWatchStore(dir),
			Fetcher:   scm.GitHub{},
			Dispatch:  disp,
			Inspector: disp,
			Checkout:  scm.GitHub{}.CheckoutHead,
		}
		workers.Go(func() { prMon.Start(serveCtx) })
		wfRunner := workflows.Runner{
			Store:    workflows.NewStore(dir),
			Dispatch: disp,
		}
		workers.Go(func() { _, _ = wfRunner.RecoverInterrupted(serveCtx) })
		if !hasPolicy || activePolicy.WebhooksAllowed() {
			whRecv := &automation.WebhookReceiver{
				Store:    automation.NewWebhookStore(dir),
				Dispatch: disp,
			}
			workers.Go(func() { whRecv.StartLoop(serveCtx) })
			if webhookListen != "" {
				whSrv := &http.Server{
					Addr:              webhookListen,
					Handler:           whRecv.Handler(),
					ReadHeaderTimeout: 10 * time.Second,
				}
				workers.Go(func() {
					<-serveCtx.Done()
					shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer shutCancel()
					_ = whSrv.Shutdown(shutCtx)
				})
				workers.Go(func() {
					if err := whSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
						fmt.Fprintf(stderr, "hive webhook server: %s\n", terminal.Safe(err.Error()))
					}
				})
			}
		}
		if remoteListen != "" {
			rmStore := remoteinfra.NewStore(dir)
			if args[0] != "up" {
				if err := rmStore.SetEndpoints(serveCtx, remoteListen, ""); err != nil {
					return fail(err)
				}
			}
			rmHandler := (&remoteinfra.Server{
				Store:   rmStore,
				Host:    local,
				Version: hiveVersion,
			}).Handler()
			rmSrv := &http.Server{
				Addr:              remoteListen,
				Handler:           rmHandler,
				ReadHeaderTimeout: 10 * time.Second,
			}
			workers.Go(func() {
				<-serveCtx.Done()
				shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer shutCancel()
				_ = rmSrv.Shutdown(shutCtx)
			})
			workers.Go(func() {
				if err := rmSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					fmt.Fprintf(stderr, "hive remote server: %s\n", terminal.Safe(err.Error()))
				}
			})
		}
		if e.serve != nil {
			err = e.serve(serveCtx, dir, db, local)
		} else {
			err = lease.Serve(serveCtx, dir, cfg, local)
		}
		if err != nil {
			if bindUnavailable(err) {
				fail(err)
				return noSocketExit
			}
			return fail(err)
		}
		return 0
	}
	ui := terminal.Client{
		Projects: localProjects{},
		Branch: func(dir string) string {
			bctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			return gitwork.CurrentBranch(bctx, dir)
		},
		Files: mentionfs.Reader{}, ListFiles: mentionfs.ListFiles, Resolve: followLinks, ANSI: canClearScreen(out), NoColor: os.Getenv("NO_COLOR") != "", Capabilities: provider.Capabilities, Activity: os.Getenv("HIVE_ACTIVITY"), In: in, Out: out, Err: stderr, Interactive: e.interactive || terminalFile(in),
	}
	if ui.Interactive && ui.ANSI {
		term := tty.New(in, out)
		resize, stop := tty.WatchResize()
		defer stop()
		ui.Raw = term.Raw
		ui.Width = term.Width
		ui.Height = term.Height
		// Rows written elsewhere must not count as rows on this screen.
		if os.Getenv("HIVE_COPY_ON_SELECT") != "0" && term.Height() > 0 && sameFile(out, stderr) {
			ui.CopySelection = term.CopySelection
		}
		ui.Resize = resize
		ui.HasInput = term.HasInput
		ui.IsFile = isRegularFile
	}
	if watcher != nil && ui.Interactive {
		if os.Getenv(reloadNoticeEnv) == "1" {
			ui.ReloadNotice = true
			_ = os.Unsetenv(reloadNoticeEnv)
		}
		ui.ReloadIfUpdated = func(state terminal.ReloadState) error {
			if _, _, ok := watcher.Updated(); !ok {
				return nil
			}
			fmt.Fprintln(stderr, "Updated hive binary detected; reloading session...")
			return watcher.reload(state, resumeToken)
		}
	}
	ui.ResumeToken = resumeToken
	ui.ResumePID = os.Getpid()
	ui.ResumeBin = "hive"
	ui.Settings = func() (domain.Settings, error) { return effectiveSettings(dir) }
	ui.SaveRole = func(ctx context.Context, roleID string, spec *domain.MemberSpec) error {
		return saveTeamRole(ctx, dir, roleID, spec)
	}
	ui.SaveLanguage = func(ctx context.Context, code string) error {
		if code != "none" {
			if err := checkLanguageServer(ctx, dir, ipc.Connect); err != nil {
				return err
			}
		}
		return saveLanguage(ctx, dir, code)
	}
	ui.MCPServers = func(project string) ([]terminal.MCPServer, error) { return listMCP(dir, project) }
	ui.Connectors = connectorStore{
		settings: upstream.Settings{Home: dir},
		check:    func(name string) error { return checkProvider(dir, name) },
		resolve:  provider.New(stdio.Process{PrivateDir: dir, Exits: &exits}, os.Environ()).Resolve,
	}
	ui.Checks = checks.Runner{Home: dir}
	ui.Shell = shellinfra.Runner{}
	ui.ShellPolicy = func() (shell.PolicyState, error) {
		pol, _, active, err := managedinfra.Load(dir)
		if err != nil {
			return shell.PolicyState{}, err
		}
		return shell.FromManaged(pol, active), nil
	}
	ui.Manage = func(ctx context.Context, kind string, subArgs []string, threadID string, exec host.Executor, w io.Writer) error {
		switch kind {
		case "schedule":
			return manageSchedules(ctx, dir, subArgs, exec, w)
		case "pr":
			if threadID != "" && len(subArgs) > 0 && (subArgs[0] == "watch" || subArgs[0] == "link" || subArgs[0] == "unlink") {
				hasThread := false
				for _, a := range subArgs[1:] {
					if a == "--thread" || strings.HasPrefix(a, "--thread=") {
						hasThread = true
						break
					}
				}
				if !hasThread {
					subArgs = append(append([]string{}, subArgs...), "--thread", threadID)
				}
			}
			return managePRs(ctx, dir, subArgs, exec, scm.GitHub{}, w)
		case "webhook":
			return manageWebhooks(ctx, dir, subArgs, exec, w)
		case "memory-import":
			return manageMemoryImport(ctx, subArgs, exec, w)
		case "skills":
			return manageSkills(ctx, subArgs, w)
		case "mcp":
			if slices.Contains(subArgs, "--no-browser") {
				return errors.New("run hive mcp login --no-browser in a shell")
			}
			return manageMCP(ctx, subArgs, strings.NewReader(""), w)
		default:
			return fmt.Errorf("unknown management command %q", kind)
		}
	}
	manage := ui.Manage
	ui.Manage = func(ctx context.Context, kind string, subArgs []string, threadID string, exec host.Executor, w io.Writer) error {
		if err := manage(ctx, kind, subArgs, threadID, exec, w); !errors.Is(err, flag.ErrHelp) {
			return err
		}
		return nil
	}
	ui.Interrupts = e.interrupts
	ui.OnREPL = e.onREPL
	ui.DefaultOrch = true
	ui.AutoModels = os.Getenv("HIVE_MODEL_AUTO_REFRESH") != "0"
	if os.Getenv("HIVE_LIMITS_AUTO_REFRESH") != "0" {
		ui.AutoLimits = func(project, provider string) bool {
			if checkProvider(dir, provider) != nil {
				return false
			}
			cfg, err := effectiveSettings(dir)
			return err == nil && !cfg.Choose(project, provider).Disabled
		}
	}
	ui.DefaultAutoMemory = true
	ui.DefaultAutoCompact = true
	ui.DefaultDangerousPermission = allowDefaultDangerous(activePolicy)
	ui.Connect = func(ctx context.Context, persistent bool) (host.Executor, error) {
		if e.connect != nil {
			return e.connect(dir)
		}
		if os.Getenv("HIVE_NO_SERVER") != "1" {
			b := bootstrap{dir: dir, locks: db, connect: ipc.Connect, start: background, build: serverBuild(), stale: func(v host.ServerInfo) {
				fmt.Fprintf(stderr, "hive: the background server still runs a different build (PID %d, busy). It restarts once idle; newer features may be unavailable until then.\n", v.PID)
			}}
			if persistent {
				peer, err := b.open(ctx)
				if !errors.Is(err, errNoSocket) {
					return peer, err
				}
				fmt.Fprintln(stderr, "hive:", err)
			}
			server, err := b.connect(dir)
			if err != nil {
				return nil, err
			}
			if server != nil {
				return server, sameProfile(ctx, server)
			}
		}
		service, err := open()
		if err != nil {
			return nil, err
		}
		return host.New(host.Bind(service)), nil
	}
	return ui.Run(ctx, args)
}

// Check every automatic provider selection against the current policy,
// including fallback models on a long-running server.
func checkProvider(dir, name string) error {
	policy, _, active, err := managedinfra.Load(dir)
	if err != nil || !active {
		return err
	}
	return policy.CheckProvider(name)
}

// Every turn is checked against the policy as it is now, whoever asked for it.
func checkRun(dir string, target policy.Target, mode policy.Permission) error {
	p, _, active, err := managedinfra.Load(dir)
	if err != nil || !active {
		return err
	}
	return p.CheckRun(target, mode)
}

func effectiveSettings(dir string) (domain.Settings, error) {
	v, err := readSettings(dir)
	if err != nil {
		return v, err
	}
	p, _, active, err := managedinfra.Load(dir)
	if err != nil || !active {
		return v, err
	}
	return p.Apply(v), nil
}

func localService(db *journal.DB, dir, exe string) *usecase.Service {
	registry := provider.New(stdio.Process{PrivateDir: dir, Exits: &exits}, os.Environ())
	service := &usecase.Service{}
	registry.Tools = mcpdir.Binder{Home: dir, Executable: exe, Resolve: resolveExecutable, Own: ownTools(service), OwnLater: ownToolsLater(service)}
	registry.Idle = &idle
	*service = usecase.Service{
		ModelCache:    modelcache.Cache{Dir: filepath.Join(dir, "models")},
		CheckProvider: func(name string) error { return checkProvider(dir, name) },
		CheckRun:      func(target policy.Target, mode policy.Permission) error { return checkRun(dir, target, mode) },
		ModelRevision: func(name string) (string, error) {
			if err := checkProvider(dir, name); err != nil {
				return "", err
			}
			return modelcache.Revision(name)
		},
		Installed:     func(name string) bool { _, e := exec.LookPath(name); return e == nil },
		Settings:      func() (domain.Settings, error) { return effectiveSettings(dir) },
		ContextLoader: skillsfs.Loader{Getenv: os.Getenv, Home: dir},
		Prices: func() (meter.Prices, error) {
			var p meter.Prices
			err := (private.Store{Dir: dir}).Read("pricing.json", &p)
			if errors.Is(err, os.ErrNotExist) {
				return meter.Prices{}, nil
			}
			return p, err
		},
		Tx: db, Locks: db, Threads: db, Conversation: db, Receipts: db, Outbox: db, Queues: db, Sessions: db, Memories: db, Quotas: db,
		Upstreams:    upstream.Gateway{Settings: upstream.Settings{Home: dir}, Env: os.Environ()},
		PRTools:      prToolAdapter{home: dir, client: scm.GitHub{}},
		ServiceCache: upstream.ServiceTools{Dir: filepath.Join(dir, "service-tools"), Now: time.Now},
		Agents:       registry, Now: time.Now, Home: dir, Workspaces: gitwork.Repository{Home: dir, Temp: []string{"/tmp", os.TempDir()}},
	}
	return service
}

// Each turn gets its own copy, so concurrent turns never share a delegate.
func ownTools(service *usecase.Service) func(agent.Grant, *agent.Delegate) mcpdir.Owner {
	return func(g agent.Grant, delegate *agent.Delegate) mcpdir.Owner {
		own := *service
		own.Relay = nil
		if delegate != nil {
			own.Relay = *delegate
		}
		return mcpdir.Owner{
			Tools: func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
				return (mcp.Server{API: &own, Grant: g}).Serve(ctx, in, out)
			},
			Authorize: func(ctx context.Context, server string) error {
				access, err := own.ToolAccess(ctx, g)
				if err == nil && server != "hive" && access.UpstreamID == "" {
					err = usecase.ErrToolDenied
				}
				return err
			},
		}
	}
}

func ownToolsLater(service *usecase.Service) func(policy.Tools) (mcpdir.Owner, func(agent.Grant, *agent.Delegate)) {
	return func(access policy.Tools) (mcpdir.Owner, func(agent.Grant, *agent.Delegate)) {
		late := &mcp.Late{Access: access}
		owner := mcpdir.Owner{
			Tools: func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
				return (mcp.Server{API: late}).Serve(ctx, in, out)
			},
			Authorize: func(ctx context.Context, server string) error {
				access, err := late.ToolAccess(ctx, agent.Grant{})
				if err == nil && server != "hive" && access.UpstreamID == "" {
					err = usecase.ErrToolDenied
				}
				return err
			},
		}
		return owner, func(g agent.Grant, delegate *agent.Delegate) {
			own := *service
			own.Relay = nil
			if delegate != nil {
				own.Relay = *delegate
			}
			late.Bind(mcp.Server{API: &own, Grant: g})
		}
	}
}

func serveTools(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	proxy := len(args) == 5 && args[0] == "proxy" && args[1] == "--session" && args[3] == "--server"
	if !proxy && (len(args) != 3 || args[0] != "serve" || args[1] != "--session") {
		return errors.New("MCP sessions are created for a running thread with --mcp")
	}
	dir, g, err := mcpdir.Read(args[2])
	if err != nil {
		return err
	}
	// The owner already has the journal loaded and checks the grant itself.
	if mcpdir.Owned(args[2]) {
		if proxy {
			return mcpdir.Proxy(ctx, args[2], args[4], in, out)
		}
		return mcpdir.ProxyTools(ctx, args[2], in, out)
	}
	db, err := journal.Open(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	service := localService(db, dir, "")
	service.Relay = mcpdir.Relay(args[2])
	access, err := service.ToolAccess(ctx, g)
	if err != nil {
		return err
	}
	if proxy {
		if access.UpstreamID == "" {
			return usecase.ErrToolDenied
		}
		return mcpdir.Proxy(ctx, args[2], args[4], in, out)
	}
	return (mcp.Server{API: service, Grant: g}).Serve(ctx, in, out)
}
