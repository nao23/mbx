package integration

import (
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/nao23/mbx/internal/msb"
	"github.com/nao23/mbx/internal/shell"
	"github.com/nao23/mbx/internal/ui"
)

// ssh reaches sandboxes through msb ssh serve --stdio.
// msb exec doesn't do: unless run with a terminal, it holds back output until the command exits.
//
// The key is mbx's own, kept out of ~/.ssh and of the directories mounted in VMs.
// microsandbox authorizes a key for all sandboxes at once.
// That gives nothing msb exec doesn't already, as msb ssh serve runs on the host,
// as long as no msb ssh serve listens where a VM can reach it.

func sshDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "mbx", "ssh")
}

// SSHConfig is the ssh config for sandboxes: ssh -F <it> <sandbox>
func SSHConfig() string { return filepath.Join(sshDir(), "config") }

// SSHCommand is the command line that reaches the sandbox over ssh, with ssh's options.
// Like ssh, it takes a command to run there as its last argument.
func SSHCommand(name string, options ...string) string {
	args := append(append([]string{"ssh"}, options...), "-F", SSHConfig(), name)
	return shell.Join(args)
}

// sshKey is mbx's own key for sandboxes (and sshKey()+".pub")
func sshKey() string { return filepath.Join(sshDir(), "id_ed25519") }

//go:embed ssh_config
var sshConfigTemplate string

// sshConfigText is the ssh config for sandboxes; ssh -F <it> <sandbox> reaches the named sandbox
func sshConfigText() string {
	var b strings.Builder
	template.Must(template.New("ssh_config").Parse(sshConfigTemplate)).Execute(&b, map[string]string{
		"Key":        sshKey(),
		"KnownHosts": knownHosts(),
	})
	return b.String()
}

func knownHosts() string { return filepath.Join(sshDir(), "known_hosts") }

// forgetHostKey drops the sandbox's host key from known_hosts.
// Each sandbox has its own, so one made again under the same name would fail the check.
// ssh keeps it under the lowercased name.
func forgetHostKey(r *msb.Runner, name string) {
	if _, err := os.Stat(knownHosts()); err != nil {
		return
	}
	host := strings.ToLower(name)
	_ = r.Do(func() error {
		err := exec.Command("ssh-keygen", "-R", host, "-f", knownHosts()).Run()
		os.Remove(knownHosts() + ".old")
		return err
	}, "ssh-keygen", "-R", host, "-f", knownHosts())
}

// authorizedKeys is where msb ssh authorize adds keys
func authorizedKeys() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".microsandbox", "ssh", "authorized_keys")
}

func prepareSSH(r *msb.Runner) error {
	if err := require("ssh", "ssh", "ssh-keygen"); err != nil {
		return err
	}
	key := sshKey()
	r.Step(
		msb.OnHost,
		"Set up ssh to sandboxes",
		"mbx's own key, authorized for microsandbox's ssh (msb ssh serve), and an ssh config:",
		"ssh -F "+r.Disp(SSHConfig())+" <sandbox>",
	)

	if _, err := os.Stat(key); err != nil {
		mkdir := func() error { return os.MkdirAll(sshDir(), 0o700) }
		if err := r.Do(mkdir, "mkdir", "-m", "700", "-p", sshDir()); err != nil {
			return err
		}
		if err := task(r, r.Disp(key), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "mbx", "-f", key); err != nil {
			return err
		}
	}
	pub, _ := os.ReadFile(key + ".pub")
	authorized, _ := os.ReadFile(authorizedKeys())
	if len(pub) == 0 || !strings.Contains(string(authorized), strings.TrimSpace(string(pub))) {
		if err := r.Task("authorize "+r.Disp(key+".pub"), "ssh", "authorize", "--file", key+".pub"); err != nil {
			return err
		}
	}

	if current, _ := os.ReadFile(SSHConfig()); string(current) != sshConfigText() {
		if err := r.WriteFile(SSHConfig(), []byte(sshConfigText()), "ssh config for sandboxes"); err != nil {
			return err
		}
		if !r.DryRun {
			ui.Done(r.Disp(SSHConfig()), "written")
		}
	}
	return nil
}
