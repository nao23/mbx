// Package integration connects tools on the host to sandboxes.
//
// Unlike features, which set up what's in the VM, integrations work on the host.
// So turning one on applies to an existing sandbox from its next start.
package integration

import (
	"bytes"
	"fmt"
	"io"
	"os/exec"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/msb"
	"github.com/nao23/mbx/internal/ui"
)

type Integration struct {
	Name    string                                 // the key under integrations in the config
	Prepare func(r *msb.Runner) error              // on the host, before the sandbox starts
	Started func(r *msb.Runner, name string) error // once the sandbox is running and set up
	// RunAgent runs the agent's command in the sandbox somewhere other than mbx run's terminal, and waits for
	// it to exit. nil leaves it in the terminal
	RunAgent RunAgentFunc
}

// RunAgentFunc runs command in the sandbox, in workdir, and returns its exit code
type RunAgentFunc func(r *msb.Runner, name, workdir string, command []string) (int, error)

// AgentRunner returns how the enabled integrations run the agent, or nil for mbx run's terminal.
// The first one that sets it wins.
func AgentRunner(integrations []Integration) RunAgentFunc {
	for _, in := range integrations {
		if in.RunAgent != nil {
			return in.RunAgent
		}
	}
	return nil
}

// Enabled returns the enabled integrations in order.
// herdr-app reaches sandboxes over ssh, so it turns on ssh too.
func Enabled(cfg *config.Config) []Integration {
	in := cfg.Integrations
	var out []Integration
	if in.SSH.Enabled || in.HerdrApp.Enabled {
		out = append(out, Integration{Name: "ssh", Prepare: prepareSSH})
	}
	if in.HerdrApp.Enabled {
		out = append(out, Integration{
			Name:    "herdr-app",
			Prepare: prepareHerdrApp,
			Started: func(r *msb.Runner, name string) error {
				return startedHerdrApp(r, name, in.HerdrApp.Shell)
			},
			RunAgent: runInSpace,
		})
	}
	return out
}

// Stopping cleans up for a sandbox about to stop, whatever the config says now (it may have changed since).
// It's done before the stop, which takes seconds, so the Herdr app drops the sandbox's machine right away
func Stopping(r *msb.Runner, name string) {
	dropHerdrMachine(r, name)
}

// Removing cleans up for a sandbox about to be removed, whatever the config says now (it may have changed since)
func Removing(r *msb.Runner, name string) {
	Stopping(r, name)
	forgetHostKey(r, name)
}

// task runs a command on the host as a progress item. Its output is shown only when it fails.
// Dry-run shows the command instead.
func task(r *msb.Runner, label, name string, args ...string) error {
	if r.DryRun {
		r.Show(name, args...)
		return nil
	}
	return ui.Task(label, func(out io.Writer) error {
		var buf bytes.Buffer
		cmd := exec.Command(name, args...)
		cmd.Stdout, cmd.Stderr = &buf, &buf
		if err := cmd.Run(); err != nil {
			out.Write(buf.Bytes())
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	})
}

func require(integration string, commands ...string) error {
	for _, c := range commands {
		if _, err := exec.LookPath(c); err != nil {
			return fmt.Errorf("integrations.%s needs %s on the PATH", integration, c)
		}
	}
	return nil
}
