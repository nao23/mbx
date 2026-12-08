package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/testutil"
)

// Tests run no external commands: PATH is empty so any command fails instead of running
func TestMain(m *testing.M) {
	os.Setenv("PATH", "")
	os.Exit(m.Run())
}

func names(cfg *config.Config) []string {
	var out []string
	for _, in := range Enabled(cfg) {
		out = append(out, in.Name)
	}
	return out
}

// None by default. herdr-app turns on ssh, as it reaches sandboxes over ssh
func TestEnabled(t *testing.T) {
	for yamlText, want := range map[string][]string{
		"version: 1\n":                                                       nil,
		"integrations: {ssh: {enabled: true}}\n":                             {"ssh"},
		"integrations: {herdr-app: {enabled: true}}\n":                       {"ssh", "herdr-app"},
		"integrations: {ssh: {enabled: true}, herdr-app: {enabled: true}}\n": {"ssh", "herdr-app"},
	} {
		testutil.WriteConfig(t, yamlText)
		cfg, err := config.Load(t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		if got := names(cfg); !slices.Equal(got, want) {
			t.Errorf("%s: Enabled = %v, want %v", yamlText, got, want)
		}
	}
}

// Only herdr-app runs the agent elsewhere than mbx run's terminal
func TestAgentRunner(t *testing.T) {
	for yamlText, want := range map[string]bool{
		"version: 1\n":                                 false,
		"integrations: {ssh: {enabled: true}}\n":       false,
		"integrations: {herdr-app: {enabled: true}}\n": true,
	} {
		testutil.WriteConfig(t, yamlText)
		cfg, err := config.Load(t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		if got := AgentRunner(Enabled(cfg)) != nil; got != want {
			t.Errorf("%s: AgentRunner set = %v, want %v", yamlText, got, want)
		}
	}
}

// A machine name is vm- and a hash of the sandbox name: the same for the same sandbox, one hc takes, and apart
// for sandboxes named alike
func TestMachineName(t *testing.T) {
	if a, b := machineName("claude-myrepo"), machineName("claude-myrepo"); a != b {
		t.Errorf("machineName differs for the same sandbox: %q, %q", a, b)
	}
	valid := regexp.MustCompile(`^vm-[0-9a-f]{8}$`)
	seen := map[string]string{}
	for _, sandbox := range []string{
		"claude-myrepo", "claude-manager-api-spyderCore", "claude-manager-api-spydercore", "t7", "claude-my repo",
		"claude-a-very-long-directory-name-that-goes-on-and-on",
	} {
		got := machineName(sandbox)
		if !valid.MatchString(got) {
			t.Errorf("machineName(%q) = %q, want vm-<8 hex digits>", sandbox, got)
		}
		if other, ok := seen[got]; ok {
			t.Errorf("machineName(%q) = machineName(%q) = %q", sandbox, other, got)
		}
		seen[got] = sandbox
	}
}

// The agent gets msb exec's env but the process's own variables and the VM's boot's
func TestParseEnv(t *testing.T) {
	environ := "PATH=/usr/bin\x00HOME=/root\x00CLAUDE_CONFIG_DIR=/root/.claude-state\x00KRUN_BOOT_START_NS=1\x00" +
		"GH_TOKEN=$MSB_GH_TOKEN\x00PWD=/\x00TERM=xterm\x00transparent_hugepage=madvise\x00A=b=c\x00"
	want := []string{"PATH=/usr/bin", "CLAUDE_CONFIG_DIR=/root/.claude-state", "GH_TOKEN=$MSB_GH_TOKEN", "A=b=c"}
	if got := parseEnv([]byte(environ)); !slices.Equal(got, want) {
		t.Errorf("parseEnv = %q, want %q", got, want)
	}
}

// Login shells get the sandbox's env exported, values quoted
func TestEnvProfile(t *testing.T) {
	got := envProfile([]string{"PATH=/usr/bin:/bin", "GH_TOKEN=$MSB_GH_TOKEN", "A=it's"})
	for _, want := range []string{
		"export PATH=/usr/bin:/bin\n",
		"export GH_TOKEN='$MSB_GH_TOKEN'\n",
		`export A='it'\''s'` + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("envProfile lacks %q:\n%s", want, got)
		}
	}
}

// New terminals get bash as a login shell by default. A configured shell is started through sh, which reads
// the sandbox's env first, and falls back to bash when the VM lacks it
func TestHCShellScript(t *testing.T) {
	// The script only writes a file under $HOME, so it's run here (with a PATH for sh's own tools)
	t.Setenv("PATH", "/usr/bin:/bin")
	run := func(loginShell string) string {
		t.Helper()
		script, err := HCShellScript(loginShell)
		if err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
		got, err := os.ReadFile(filepath.Join(home, ".config", "herdr-core", "config.toml"))
		if err != nil {
			return "" // not written
		}
		return string(got)
	}

	bash := "shell = [\"/bin/bash\", \"-l\"]\n"
	if _, err := os.Stat("/bin/bash"); err == nil {
		if got := run(""); got != bash {
			t.Errorf("default = %q, want %q", got, bash)
		}
		// A shell the VM lacks falls back to bash
		if got := run("no-such-shell"); got != bash {
			t.Errorf("missing shell = %q, want %q", got, bash)
		}
	}
	// A shell the VM has is started through sh, which reads the env file first
	want := "shell = [\"/bin/sh\", \"-c\", \". " + envFile + "; exec sh -l\"]\n"
	if got := run("sh"); got != want {
		t.Errorf("sh = %q, want %q", got, want)
	}
}

// The shell's name goes into a TOML string in an sh command line, so it can't hold characters that need quoting
func TestHCShellScriptRejectsUnsafeNames(t *testing.T) {
	for _, name := range []string{"zsh -x", `a"b`, "a;b", "$SHELL", "a'b"} {
		if _, err := HCShellScript(name); err == nil {
			t.Errorf("HCShellScript(%q) accepted it", name)
		}
	}
	for _, name := range []string{"", "zsh", "/usr/bin/zsh", "fish-3.7"} {
		if _, err := HCShellScript(name); err != nil {
			t.Errorf("HCShellScript(%q): %v", name, err)
		}
	}
}

// The ssh config reaches any running sandbox through msb ssh serve,
// with mbx's own key and known_hosts (both in its state dir).
// The command line names the config and the sandbox, quoted
func TestSSHConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "state", "mbx", "ssh")
	text := sshConfigText()
	for _, want := range []string{
		"&& exec msb ssh serve --stdio \"$1\"' sh %n\n",
		"IdentityFile " + filepath.Join(dir, "id_ed25519") + "\n",
		"IdentitiesOnly yes\n",
		"UserKnownHostsFile " + filepath.Join(dir, "known_hosts") + "\n",
		"StrictHostKeyChecking accept-new\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("ssh config lacks %q:\n%s", want, text)
		}
	}
	if got, want := SSHCommand("claude-my repo"), "ssh -F "+filepath.Join(dir, "config")+" 'claude-my repo'"; got != want {
		t.Errorf("SSHCommand = %q, want %q", got, want)
	}
	// hc's line to the machine fails instead of asking
	if got, want := hcVia("claude-x"), "ssh -o BatchMode=yes -F "+filepath.Join(dir, "config")+" claude-x"; got != want {
		t.Errorf("hcVia = %q, want %q", got, want)
	}
}
