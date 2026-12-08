package integration

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nao23/mbx/internal/msb"
	"github.com/nao23/mbx/internal/shell"
	"github.com/nao23/mbx/internal/ui"
)

// herdr-app adds the sandbox to the Herdr app (not the TUI herdr) as an hc machine reached over ssh.
//
// hc there runs its own herdr-core, which starts terminals in the VM only.
// So an agent in the sandbox can open terminals (and the app's tabs, with the herdr.space label)
// that stay in the same sandbox.
//
// The app leaves out machines added with --temp, so it isn't used.
// The machine is removed when the sandbox stops instead, and added again on the next start.

func prepareHerdrApp(*msb.Runner) error {
	return require("herdr-app", "hc")
}

// hcVia is how hc reaches the sandbox's machine: over ssh, failing instead of asking, as hc --via needs
func hcVia(name string) string { return SSHCommand(name, "-o", "BatchMode=yes") }

// machineName is the sandbox's hc machine name: vm- and a hash of the sandbox name, which says it's a VM and
// fits what hc takes (1-32 of a-z 0-9 - _ .). Which directory it's for shows in the space's name.
func machineName(sandbox string) string {
	sum := sha256.Sum256([]byte(sandbox))
	return "vm-" + hex.EncodeToString(sum[:4])
}

// The machine: added on start, removed on stop

func startedHerdrApp(r *msb.Runner, name, loginShell string) error {
	machine := machineName(name)
	r.Step(
		msb.OnHost,
		"Add the sandbox to the Herdr app",
		"As an hc machine reached over ssh: the app shows its terminals, and hc run --on "+machine+" starts them in the VM.",
		"hc in the VM is installed on the first start, and runs its own herdr-core there",
	)
	switch m := hcMachineNamed(machine); {
	case m == nil:
		if err := addMachine(r, name, machine, loginShell); err != nil {
			return err
		}
	case m.Target == hcVia(name):
		// Left from a sandbox stopped without mbx (mbx removes it when it stops one)
		reconnect(r, machine)
	default:
		ui.Warn("hc already has a machine named " + machine + " that isn't this sandbox; not adding it to the Herdr app")
		return nil
	}
	// hc is installed in ~/.local/bin, which isn't on every image's PATH
	return r.Task("hc on the VM's PATH", "exec", name, "--", "sh", "-c", `ln -sf "$HOME/.local/bin/hc" /usr/local/bin/hc`)
}

// addMachine adds the sandbox as an hc machine, installing hc in the VM if it isn't there
func addMachine(r *msb.Runner, name, machine, loginShell string) error {
	// A sandbox removed without mbx may have left its host key behind
	forgetHostKey(r, name)
	if err := prepareVMForHC(r, name, loginShell); err != nil {
		return err
	}
	return task(r, machine, "hc", "machine", "add", "--via", hcVia(name), "--name", machine, "--install", "--json")
}

// prepareVMForHC sets up hc in the VM before it starts there
func prepareVMForHC(r *msb.Runner, name, loginShell string) error {
	// hc in the VM keeps its terminals' state, and would bring back the last start's terminals (which ended
	// with the VM) as shells, in spaces the app shows again. So it starts afresh, unless it's running
	fresh := `grep -qsx herdr-core /proc/[0-9]*/comm || rm -rf "$HOME/.local/state/herdr-core"`
	if err := r.Task("hc's state in the VM, from the last start", "exec", name, "--", "sh", "-c", fresh); err != nil {
		return err
	}
	// Terminals hc starts get herdr-core's env, which has none of the sandbox's, so it's written for login shells
	env := []string{"<the sandbox's env>"}
	if !r.DryRun {
		var err error
		if env, err = sandboxEnv(name); err != nil {
			return err
		}
	}
	write := "printf '%s' " + shell.Quote(envProfile(env)) + " >" + envFile
	if err := r.Task("The sandbox's env for shells in the VM", "exec", name, "--", "sh", "-c", write); err != nil {
		return err
	}
	script, err := HCShellScript(loginShell)
	if err != nil {
		return err
	}
	return r.Task("The shell for new terminals in the VM", "exec", name, "--", "sh", "-c", script)
}

//go:embed hc_shell.sh
var hcShellScript string

// safeShell is what a shell's name or path may hold. It goes into a TOML string inside an sh command line
// in hc's config, so quoting and escaping are left out by keeping to words that need neither
var safeShell = regexp.MustCompile(`^[A-Za-z0-9_+./-]*$`)

// HCShellScript returns the script (run in the VM) that sets the shell for new terminals hc starts
// (hc_shell.sh): loginShell as a login shell, or bash when it's empty or the VM lacks it
func HCShellScript(loginShell string) (string, error) {
	if !safeShell.MatchString(loginShell) {
		return "", fmt.Errorf("integrations.herdr-app.shell: %q has characters other than letters, digits and _+./-", loginShell)
	}
	return "env_file=" + envFile + "\nlogin_shell=" + loginShell + "\n" + hcShellScript, nil
}

// envFile is where login shells in the VM get the sandbox's env from
const envFile = "/etc/profile.d/mbx-sandbox-env.sh"

// envProfileHeader heads envFile
const envProfileHeader = `# mbx: the sandbox's env (what msb exec gives commands), for terminals hc starts.
# Its tokens are placeholders, which msb blocks in requests to other hosts: don't print this file
`

// envProfile returns envFile's contents: env (NAME=value) exported
func envProfile(env []string) string {
	var b strings.Builder
	b.WriteString(envProfileHeader)
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		b.WriteString("export " + name + "=" + shell.Quote(value) + "\n")
	}
	return b.String()
}

// reconnect waits for hc to reach the machine. hc can't reach a stopped sandbox, and takes a few seconds to
// reach it again once it's started, so calls are made until one gets through.
func reconnect(r *msb.Runner, machine string) {
	call := func() error {
		var err error
		for range 30 {
			if err = exec.Command("hc", "exec", "--on", machine, "true").Run(); err == nil {
				return nil
			}
			time.Sleep(time.Second)
		}
		return err
	}
	if err := r.Do(call, "hc", "exec", "--on", machine, "true"); err != nil {
		ui.Warn("hc can't reach " + machine + " yet; the Herdr app shows its terminals once it can")
	} else if !r.DryRun {
		ui.Done(machine, "already added, connected")
	}
}

// dropHerdrMachine removes the sandbox's hc machine, if mbx added it, and the app drops its space with it.
// It's done when the sandbox stops (just before), as hc can't reach it then; the next start adds it again
func dropHerdrMachine(r *msb.Runner, name string) {
	machine := machineName(name)
	m := hcMachineNamed(machine)
	if m == nil || m.Target != hcVia(name) {
		return
	}
	r.Step(msb.OnHost, "Remove the sandbox from the Herdr app", "Its hc machine, and with it its space; the next start adds them again")
	_ = task(r, machine, "hc", "machine", "rm", machine)
}

type hcMachine struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// hcMachineNamed returns the hc machine of that name, or nil (also when hc isn't installed)
func hcMachineNamed(name string) *hcMachine {
	out, err := exec.Command("hc", "machine", "ls", "--json").Output()
	if err != nil {
		return nil
	}
	var list struct {
		Machines []hcMachine `json:"machines"`
	}
	if json.Unmarshal(out, &list) != nil {
		return nil
	}
	for _, m := range list.Machines {
		if m.Name == name {
			return &m
		}
	}
	return nil
}

// The agent: started in the sandbox's space

// Prompt tells the agent about hc in the sandbox, for the sandbox prompt.
const Prompt = "- `hc` talks to a herdr-core of its own in this sandbox: terminals started with `hc run` run in " +
	"this sandbox, not on the host. Labeled with your own terminal's `herdr.space` (`hc get $HC_TERMINAL_ID`), " +
	"they show as tabs of your space in the user's Herdr app. `herdr-app` (panes, the window) isn't available here"

// runInSpace starts command in the VM as a tab of the sandbox's space in the Herdr app, and waits for it to
// exit. The pane mbx run was started in (when that's in the app) is put away meanwhile, and brought back after,
// where mbx goes on to stop the sandbox.
func runInSpace(r *msb.Runner, name, workdir string, command []string) (int, error) {
	r.Step(msb.OnHost, "Start it in the sandbox's space in the Herdr app", "As a tab of the space, focused; this waits for it to exit")
	terminal, err := startInSpace(r, name, workdir, command)
	if err != nil || r.DryRun {
		return 0, err
	}
	if own := os.Getenv("HC_TERMINAL_ID"); own != "" {
		defer showOwnPane(parkOwnPane(own), own)
	}
	return waitAgent(terminal)
}

// startInSpace starts command in the VM as a tab of the sandbox's space, made on first use, focuses it, and
// returns its terminal. The command is started with hc rather than by the app, which runs commands in a login
// shell that stays after they exit.
func startInSpace(r *msb.Runner, name, workdir string, command []string) (string, error) {
	machine := machineName(name)
	space, shellTab, err := herdrSpace(r, machine, workdir)
	if err != nil {
		return "", err
	}
	env := []string{"<the sandbox's env>"}
	if !r.DryRun {
		if env, err = sandboxEnv(name); err != nil {
			return "", err
		}
	}
	run := append(
		[]string{
			"run", "--on", machine, "--bg", "--json", "--no-parent", "--no-notify", "--cwd", workdir,
			"--label", "herdr.space=" + localID(space), "--", "env",
		},
		append(env, command...)...,
	)
	if r.DryRun {
		r.Show("hc", run...)
		r.Show("herdr-app", "do", "agent.focus", "--terminal", machine+"/<terminal>")
		r.Show("herdr-app", "do", "tab.close", "--id", shellTab)
		fmt.Printf("hc get %s/<terminal> --json  # every 2 seconds, until its state is finished\n", machine)
		return "", nil
	}
	out, err := exec.Command("hc", run...).Output()
	if err != nil {
		return "", fmt.Errorf("hc run: %w", err)
	}
	var started struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(out, &started); err != nil || started.Address == "" {
		return "", fmt.Errorf("hc run: no terminal address in %s", out)
	}
	terminal := started.Address
	if !strings.Contains(terminal, "/") {
		terminal = machine + "/" + terminal
	}

	// The app shows the terminal a moment after hc starts it
	shown := waitShown(space, terminal)
	_, _ = herdrApp("agent.focus", map[string]any{"terminal": terminal})
	// The app makes a space with a shell tab, which is closed once the agent has its tab. Closing it before
	// would close the space with it (the app asks to confirm that, so nothing happens)
	if shellTab != "" && shown {
		if out, err := herdrApp("tab.close", map[string]any{"id": shellTab}); err != nil {
			ui.Warn("the space's shell tab wasn't closed: " + strings.TrimSpace(string(out)))
		}
	}
	ui.Done(terminal, "started; waiting for it to exit (Ctrl+C here ends it)")
	return terminal, nil
}

// Variables of msb exec's env that aren't the sandbox's: the process's own, and the VM's boot's (also KRUN_*)
var notSandboxEnv = map[string]bool{
	"HOME": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "TERM": true, "_": true,
	"transparent_hugepage": true,
}

// sandboxEnv returns the env msb exec gives commands (the config's, the agent's, the CA's and the secrets'
// placeholders) as NAME=value. Terminals hc starts get the env of the VM's herdr-core instead, which has none
// of it, so the agent is started with it.
func sandboxEnv(name string) ([]string, error) {
	out, err := exec.Command("msb", "exec", name, "--", "cat", "/proc/self/environ").Output()
	if err != nil {
		return nil, fmt.Errorf("the sandbox's env: %w", err)
	}
	return parseEnv(out), nil
}

// parseEnv returns the sandbox's variables in environ (NAME=value, NUL-separated)
func parseEnv(environ []byte) []string {
	var env []string
	for _, kv := range strings.Split(string(environ), "\x00") {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || notSandboxEnv[name] || strings.HasPrefix(name, "KRUN_") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// herdrSpace returns the ID of the sandbox's space (one on its machine, named after the working directory),
// making it if missing. A space is made with a shell tab, which it also returns, so it can be closed once the
// agent has a tab ("" for a space already there)
func herdrSpace(r *msb.Runner, machine, workdir string) (space, shellTab string, err error) {
	name := filepath.Base(workdir)
	for _, s := range appSpaces() {
		if s.Machine == machine && s.Name == name {
			return s.ID, "", nil
		}
	}
	args := map[string]any{"name": name, "machine": machine, "folder": workdir}
	if r.DryRun {
		r.Show("herdr-app", "do", "space.new", "--name", name, "--machine", machine, "--folder", workdir)
		return machine + "/<space>", machine + "/<tab>", nil
	}
	// The app learns of a newly added machine a little after hc, so a missing machine is waited for
	var out []byte
	for i := 0; ; i++ {
		out, err = herdrApp("space.new", args)
		if err == nil || i == 30 || !strings.Contains(string(out), "has no machine called") {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return "", "", fmt.Errorf("herdr-app do space.new: %w: %s", err, out)
	}
	var made struct {
		Space string `json:"space"`
		Tab   string `json:"tab"`
	}
	if json.Unmarshal(out, &made) != nil || made.Space == "" {
		return "", "", fmt.Errorf("herdr-app do space.new: no space in %s", out)
	}
	ui.Done(made.Space, "space made")
	return made.Space, made.Tab, nil
}

// waitAgent waits for the agent's terminal to exit, and returns its exit code.
// mbx run's terminal only waits for the agent. Ctrl+C there ends the agent, and mbx goes on as when it exits.
// Closing that terminal leaves the agent running, and mbx still stops the sandbox after it.
func waitAgent(terminal string) (int, error) {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP)
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, syscall.SIGINT, syscall.SIGTERM)
	var interrupted atomic.Bool
	go func() {
		<-interrupt
		interrupted.Store(true)
		ui.Step("End "+terminal, "")
		_ = exec.Command("hc", "kill", terminal).Run()
	}()
	code, err := waitExit(terminal)
	// A killed terminal has no exit code. Exit as a shell does after Ctrl+C
	if interrupted.Load() && err == nil {
		code = 130
	}
	return code, err
}

// waitExit waits for the terminal to exit and returns its exit code.
// hc wait returns as soon as an agent stops working (its "ended" is the wait's, not the terminal's), and at
// once while the agent waits on the user, so the terminal's state is checked every 2 seconds instead.
// A failed check is retried for a minute, as hc may lose its line to the machine for a moment.
func waitExit(terminal string) (int, error) {
	failures := 0
	for {
		out, err := exec.Command("hc", "get", terminal, "--json").Output()
		if err != nil {
			if failures++; failures == 30 {
				return 0, fmt.Errorf("hc get %s: %w", terminal, err)
			}
			time.Sleep(2 * time.Second)
			continue
		}
		failures = 0
		var t struct {
			State    string `json:"state"`
			ExitCode *int   `json:"exit_code"`
		}
		if json.Unmarshal(out, &t) != nil {
			return 0, fmt.Errorf("hc get %s: unexpected output %s", terminal, out)
		}
		if t.State == "finished" {
			if t.ExitCode == nil {
				return 0, nil
			}
			return *t.ExitCode, nil
		}
		time.Sleep(2 * time.Second)
	}
}

// parkOwnPane takes away the app's pane of mbx run's own terminal, which keeps running, and returns where it
// was (nil if it isn't in the app)
func parkOwnPane(own string) *shownAt {
	at := whereShown(own)
	if at == nil {
		return nil
	}
	if _, err := herdrApp("terminal.park", map[string]any{"terminal": own}); err != nil {
		return nil
	}
	return at
}

// showOwnPane brings back the pane parkOwnPane took away, as a tab of its space, and focuses it.
// A pane that was a tab of its own gets its name and place back. One from a split can't be put back in it, so
// it's a new tab right of the one it was in.
func showOwnPane(was *shownAt, own string) {
	if was != nil {
		// A terminal labeled with a space gets a tab there, called by its number, and the focus stays. If the
		// space is gone, terminal.keep makes a tab in the space shown
		if exec.Command("hc", "label", own, "herdr.space="+was.space).Run() != nil || !waitShown(was.space, own) {
			_, _ = herdrApp("terminal.keep", map[string]any{"terminal": own})
		}
		if now := whereShown(own); now != nil && now.space == was.space {
			index := was.index + 1
			if was.alone {
				index = was.index
				// A tab called by its number has no name of its own
				if was.tabName != strconv.Itoa(was.index) {
					_, _ = herdrApp("tab.rename", map[string]any{"id": now.tab, "name": was.tabName})
				}
			}
			_, _ = herdrApp("tab.move", map[string]any{"id": now.tab, "index": index})
		}
	}
	_, _ = herdrApp("pane.focus", map[string]any{"terminal": own})
}

// The app

// herdrApp runs herdr-app do command with args, and returns its output (an error, too, is told there)
func herdrApp(command string, args map[string]any) ([]byte, error) {
	data, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return exec.Command("herdr-app", "do", command, string(data)).CombinedOutput()
}

type appSpace struct {
	ID, Name, Machine string
	Tabs              []struct {
		ID, Name  string
		Terminals []struct{ Terminal string }
	}
}

// appSpaces returns the app's spaces, with their tabs and the terminals in them (nil if the app isn't there)
func appSpaces() []appSpace {
	out, err := exec.Command("herdr-app", "ls").Output()
	if err != nil {
		return nil
	}
	var ls struct{ Spaces []appSpace }
	if json.Unmarshal(out, &ls) != nil {
		return nil
	}
	return ls.Spaces
}

// shownAt is where the app shows a terminal
type shownAt struct {
	space, tab, tabName string
	index               int  // the tab's place in its space, 1 = first
	alone               bool // the only pane of its tab
}

// whereShown returns where the app shows the terminal (by its address), or nil
func whereShown(terminal string) *shownAt {
	for _, s := range appSpaces() {
		for i, tab := range s.Tabs {
			for _, t := range tab.Terminals {
				if t.Terminal == terminal {
					return &shownAt{space: s.ID, tab: tab.ID, tabName: tab.Name, index: i + 1, alone: len(tab.Terminals) == 1}
				}
			}
		}
	}
	return nil
}

// waitShown waits up to 10 seconds for the app to show terminal in a tab of space, and reports whether it did
func waitShown(space, terminal string) bool {
	for range 20 {
		if at := whereShown(terminal); at != nil && at.space == space {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// localID is an ID without its machine: machine/sp1 gives sp1, as labels on that machine's terminals hold
func localID(id string) string {
	_, local, ok := strings.Cut(id, "/")
	if !ok {
		return id
	}
	return local
}
