package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/msb"
)

// Exec runs command (default: the config's command) with the terminal attached in a running sandbox: name,
// or else the one for dir. In a subdirectory of the workspace, the command runs there. A stopped sandbox is
// an error, as starting one needs what mbx run does (secrets, setup).
func Exec(name, dir, configFile string, command []string, dryRun bool) (int, error) {
	if name == "" {
		var err error
		if name, err = sandboxFor(dir); err != nil {
			return 0, err
		}
	}
	labels := msb.Labels(name)
	if labels[labelMbx] != "1" {
		return 0, fmt.Errorf("no sandbox named %s created by mbx (see mbx ls)", name)
	}
	workspace := labels[labelWorkspace]
	if status, _ := msb.Status(name); status != "Running" {
		return 0, fmt.Errorf("%s is stopped; start it with mbx run in %s", name, workspace)
	}
	if len(command) == 0 {
		cfg, err := config.Load(workspace, configFile)
		if err != nil {
			return 0, err
		}
		if command = cfg.Command; len(command) == 0 {
			return 0, errors.New("give a command after --, or set command in the config")
		}
	}

	// No -t: msb gives the command a terminal when stdin is one, and pipes otherwise (mbx exec ... | grep)
	args := []string{"exec"}
	if within(dir, workspace) && dir != workspace {
		args = append(args, "--workdir", dir)
	}
	args = append(append(args, name, "--"), command...)
	// msb exec forwards terminal signals into the VM; mbx just waits for it to exit
	signal.Notify(make(chan os.Signal, 1), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	err := (&msb.Runner{DryRun: dryRun}).Run(args...)
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 0, err
}

// sandboxFor returns the sandbox for dir: the one whose workspace is dir, or else its deepest parent with one.
func sandboxFor(dir string) (string, error) {
	list, err := msb.List(labelMbx + "=1")
	if err != nil {
		return "", err
	}
	var names []string
	best := ""
	for _, sb := range list {
		workspace := msb.Labels(sb.Name)[labelWorkspace]
		switch {
		case !within(dir, workspace) || len(workspace) < len(best):
		case len(workspace) > len(best):
			best, names = workspace, []string{sb.Name}
		default:
			names = append(names, sb.Name)
		}
	}
	switch len(names) {
	case 0:
		return "", fmt.Errorf("no sandbox for %s (start one with mbx run)", dir)
	case 1:
		return names[0], nil
	}
	return "", fmt.Errorf("%s has sandboxes %s; give one with --name", best, strings.Join(names, ", "))
}

// within reports whether dir is workspace or under it.
func within(dir, workspace string) bool {
	rel, err := filepath.Rel(workspace, dir)
	return workspace != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}
