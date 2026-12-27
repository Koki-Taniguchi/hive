package upgrade

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestInstallationPlan(t *testing.T) {
	const home = "/Users/dev"
	const bin = home + "/.local/bin/"
	for _, tt := range []struct {
		name, link, real, method, exec string
		args                           []string
	}{
		{"claude", bin + "claude", home + "/.local/share/claude/versions/2.1.34", "native", bin + "claude", []string{"update"}},
		{"agy", bin + "agy", bin + "agy", "native", bin + "agy", []string{"update"}},
		{"codex", bin + "codex", bin + "codex", "native", bin + "codex", []string{"update"}},
		{"codex", "/brew/bin/codex", "/brew/Caskroom/codex/1/bin/codex", "homebrew", "/brew/bin/brew", []string{"upgrade", "--cask", "codex"}},
		{"claude", "/brew/bin/claude", "/brew/Caskroom/claude-code/1/claude", "homebrew", "/brew/bin/brew", []string{"upgrade", "--cask", "claude-code"}},
		{"codex", "/opt/bin/codex", "/opt/lib/node_modules/@openai/codex/bin/codex.js", "npm", "/opt/bin/npm", []string{"install", "--global", "--prefix", "/opt", "@openai/codex@latest"}},
		{"claude", "/opt/bin/claude", "/opt/lib/node_modules/@anthropic-ai/claude-code/cli.js", "npm", "/opt/bin/npm", []string{"install", "--global", "--prefix", "/opt", "@anthropic-ai/claude-code@latest"}},
		{"pi", "/opt/bin/pi", "/opt/lib/node_modules/@earendil-works/pi-coding-agent/dist/cli.js", "npm", "/opt/bin/npm", []string{"install", "--global", "--prefix", "/opt", "@earendil-works/pi-coding-agent@latest"}},
		{"pi", bin + "pi", home + "/.pi/agent/bin/pi", "pi-installer", bin + "pi", []string{"update", "--self", "--no-approve"}},
	} {
		i := Installation{Name: tt.name, Path: tt.link, Resolved: tt.real, Home: home, PiDir: home + "/.pi/agent", Native: tt.name != "pi", Writable: true, ManagedPi: true}
		p, err := i.Plan()
		if err != nil || !reflect.DeepEqual(p, Plan{Provider: tt.name, Path: tt.link, Method: tt.method, Program: tt.exec, Args: tt.args}) {
			t.Errorf("%s: %#v %v", tt.real, p, err)
		}
		reject := func(other Installation) {
			t.Helper()
			p, err := other.Plan()
			if !errors.Is(err, ErrUnknown) || p.Program != "" || len(p.Args) != 0 {
				t.Errorf("unsafe %#v => %+v", other, p)
			}
		}
		copy := i
		copy.Path = "tools/" + i.Name
		reject(copy)
		copy = i
		copy.Resolved = "relative"
		reject(copy)
		copy = i
		copy.Home = "relative"
		reject(copy)
		copy = i
		copy.Path += "x"
		reject(copy)
		copy = i
		copy.Resolved = "/other/" + tt.name
		reject(copy)
		if tt.method == "native" || tt.method == "homebrew" {
			copy = i
			copy.Native = false
			reject(copy)
		}
		if tt.method == "native" && i.Name != "claude" {
			copy = i
			copy.Writable = false
			reject(copy)
		}
		if tt.method == "pi-installer" {
			copy = i
			copy.ManagedPi = false
			reject(copy)
		}
	}
}

func TestUnknownInstallations(t *testing.T) {
	for _, tt := range []struct{ name, link, real string }{
		{"codex", "/x/bin/codex", "/x/Caskroom/codex/1"},
		{"codex", "/x/bin/codex", "/x/Other/codex/1/file"},
		{"codex", "/x/bin/codex", "/x/Caskroom/codex-app/1/file"},
		{"codex", "/x/bin/codex", "/y/Caskroom/codex/1/file"},
		{"codex", "/x/notbin/codex", "/x/Caskroom/codex/1/file"},
		{"codex", "/x/bin/codex", "/x/lib/node_modules/@openai/codex-extra/a"},
		{"agy", "/x/bin/agy", "/x/lib/node_modules/other/agy"},
		{"agy", "/x/bin/agy", "/x/Caskroom/agy/1/agy"},
		{"agy", "/x/bin/agy", "/x/bin/agy"},
		{"pi", "/x/bin/pi", "agent/bin/pi"},
		{"pi", "/x/bin/pi", "/agent/bin/pi"},
	} {
		i := Installation{Name: tt.name, Path: tt.link, Resolved: tt.real, Home: "/home", Native: true, Writable: true, ManagedPi: true, PiDir: "agent"}
		if p, err := i.Plan(); !errors.Is(err, ErrUnknown) {
			t.Errorf("accepted %v: %+v", i, p)
		}
	}
}

type fake struct {
	events     []string
	stop       context.CancelFunc
	held       bool
	installing bool
	fault      string
}

func (f *fake) Inspect(name string) (Plan, error) {
	f.events = append(f.events, "inspect "+name)
	return Plan{Provider: name, Program: "/bin/" + name}, map[string]error{"missing": ErrMissing, "unknown": ErrUnknown, "broken": errors.New("bad link")}[f.fault]
}
func (f *fake) TryInstall(ctx context.Context, name string) (func(), bool, error) {
	f.events = append(f.events, "install "+name)
	if f.fault == "install" {
		return nil, false, errors.New("lock failed")
	}
	if f.installing || f.fault == "busy" {
		return nil, false, nil
	}
	f.installing = true
	return func() { f.installing = false; f.events = append(f.events, "end "+name) }, true, nil
}
func (f *fake) TryUpgrade(ctx context.Context, name string) (func(), bool, error) {
	f.events = append(f.events, "lock "+name)
	if f.fault == "lock" {
		return nil, false, errors.New("lock failed")
	}
	if f.held || f.fault == "in use" {
		return nil, false, nil
	}
	f.held = true
	return func() { f.held = false; f.events = append(f.events, "release "+name) }, true, nil
}
func (f *fake) Execute(ctx context.Context, p Plan) error {
	f.events = append(f.events, "run "+p.Provider)
	if f.stop != nil {
		f.stop()
	}
	if f.fault == "run" {
		return errors.New("run failed")
	}
	return nil
}
func TestApply(t *testing.T) {
	f := &fake{}
	s := Service{Inspect: f, Run: f, Locks: f}
	ctx := t.Context()
	if _, err := s.Apply(ctx, []string{"codex", "bad"}, false, nil); err == nil || len(f.events) != 0 {
		t.Fatal(err, f)
	}
	dry, err := s.Apply(ctx, nil, true, nil)
	if err != nil || len(dry) != 4 || !slices.Equal(f.events, []string{"inspect claude", "inspect codex", "inspect agy", "inspect pi"}) {
		t.Fatal(dry, err, f)
	}
	for _, r := range dry {
		if r.State != Planned || r.Program != "/bin/"+r.Provider {
			t.Fatal(r)
		}
	}
	f.events = nil
	got, err := s.Apply(ctx, []string{"antigravity", "agy", "pi", "pi"}, false, func(p Plan) { f.events = append(f.events, "start "+p.Provider) })
	if err != nil || len(got) != 2 || got[0].State != OK || got[0].Reason != "" || got[1].State != OK || !slices.Equal(f.events, []string{"install agy", "lock agy", "inspect agy", "start agy", "run agy", "release agy", "end agy", "install pi", "lock pi", "inspect pi", "start pi", "run pi", "release pi", "end pi"}) {
		t.Fatal(got, err, f)
	}
	for cause, want := range map[string]State{"busy": Busy, "unknown": Unsupported, "missing": Missing, "broken": Failed, "install": Failed, "lock": Failed, "run": Failed} {
		f.fault = cause
		got, err := s.Apply(ctx, []string{"codex"}, false, nil)
		if err != nil || len(got) != 1 || got[0].Provider != "codex" || got[0].State != want || got[0].Reason == "" || f.held || f.installing {
			t.Fatal(cause, got, err, f)
		}
	}
	// A running turn does not stop the update, and its lease is not released.
	f.fault, f.events = "in use", nil
	got, err = s.Apply(ctx, []string{"codex"}, false, nil)
	if err != nil || len(got) != 1 || got[0].State != OK || !strings.Contains(got[0].Reason, "in use") || !slices.Equal(f.events, []string{"install codex", "lock codex", "inspect codex", "run codex", "end codex"}) {
		t.Fatal(got, err, f)
	}
	for _, cause := range []string{"missing", "run"} {
		held := &fake{held: true, fault: cause}
		got, err = Service{Inspect: held, Run: held, Locks: held}.Apply(ctx, []string{"codex"}, false, nil)
		if err != nil || len(got) != 1 || got[0].State == OK || got[0].Reason == "" || strings.Contains(got[0].Reason, "in use") {
			t.Fatal(cause, got, err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.fault = ""
	f.stop = cancel
	got, err = s.Apply(ctx, nil, false, nil)
	if !errors.Is(err, context.Canceled) || len(got) != 1 || f.held {
		t.Fatal(got, err, f)
	}
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	f.stop = cancel2
	got, err = s.Apply(ctx2, []string{"pi"}, false, nil)
	if !errors.Is(err, context.Canceled) || len(got) != 1 || f.held {
		t.Fatal(got, err, f)
	}
}
