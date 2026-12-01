package integration

import (
	"encoding/json"
	"os/exec"

	"github.com/nao23/mbx/internal/msb"
	"github.com/nao23/mbx/internal/ui"
)

// herdr-app adds the sandbox to the Herdr app (not the TUI herdr) as an hc machine reached over ssh.
//
// hc there runs its own herdr-core, which starts terminals in the VM only.
// So an agent in the sandbox can open terminals (and the app's tabs, with the herdr.space label)
// that stay in the same sandbox.
//
// The app leaves out machines added with --temp, so it isn't used.
// The machine is removed with the sandbox instead.

func prepareHerdrApp(*msb.Runner) error {
	return require("herdr-app", "hc")
}

type hcMachine struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// herdrMachine returns the hc machine of that name, or nil (also when hc isn't installed)
func herdrMachine(name string) *hcMachine {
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

func startedHerdrApp(r *msb.Runner, name string) error {
	r.Step(
		msb.OnHost,
		"Add the sandbox to the Herdr app",
		"As an hc machine reached over ssh: the app shows its terminals, and hc run --on "+name+" starts them in the VM.",
		"hc in the VM is installed on the first start, and runs its own herdr-core there",
	)
	switch m := herdrMachine(name); {
	case m == nil:
		return task(r, name, "hc", "machine", "add", "--via", SSHCommand(name), "--name", name, "--install", "--json")
	case m.Target == SSHCommand(name):
		// After a restart, hc's first call still uses its line to the stopped VM, and fails.
		// So a call is made here, and retried on a new line.
		reconnect := func() error {
			if exec.Command("hc", "exec", "--on", name, "true").Run() == nil {
				return nil
			}
			return exec.Command("hc", "exec", "--on", name, "true").Run()
		}
		if err := r.Do(reconnect, "hc", "exec", "--on", name, "true"); err != nil {
			ui.Warn("hc can't reach " + name + " yet; the Herdr app shows its terminals once it can")
		} else if !r.DryRun {
			ui.Done(name, "already added, connected")
		}
	default:
		ui.Warn("hc already has a machine named " + name + " that isn't this sandbox; not adding it to the Herdr app")
	}
	return nil
}

// removedHerdrApp removes the sandbox's hc machine, if mbx added it
func removedHerdrApp(r *msb.Runner, name string) {
	m := herdrMachine(name)
	if m == nil || m.Target != SSHCommand(name) {
		return
	}
	r.Step(msb.OnHost, "Remove the sandbox from the Herdr app", "Its hc machine")
	_ = task(r, name, "hc", "machine", "rm", name)
}
