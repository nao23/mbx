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
		out = append(out, Integration{Name: "herdr-app", Prepare: prepareHerdrApp, Started: startedHerdrApp})
	}
	return out
}

// Removed cleans up after a removed sandbox, whatever the config says now (it may have changed since)
func Removed(r *msb.Runner, name string) {
	removedHerdrApp(r, name)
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
