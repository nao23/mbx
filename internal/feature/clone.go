package feature

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nao23/mbx/internal/msb"
	"github.com/nao23/mbx/internal/shell"
)

//go:embed clone.sh
var cloneScript string

// Where clone mode mounts the host repository in the VM (read-only), and keeps the clone
const (
	CloneSource = "/mnt/mbx/source"
	cloneStore  = "/var/lib/mbx/clone"
)

// Clone is clone mode: instead of the workspace mounted read-write, the host repository repo is mounted
// read-only and cloned to the same path in the VM, so the agent works in a clone private to the VM
func Clone(repo, workspace string) Feature {
	vars := fmt.Sprintf(
		"src=%s\nstore=%s\ndest=%s\nworkdir=%s\n",
		shell.Quote(CloneSource),
		shell.Quote(cloneStore),
		shell.Quote(repo),
		shell.Quote(workspace),
	)
	return Feature{
		Name: "clone",
		Flags: []msb.Flag{{
			Name:  "--volume",
			Value: repo + ":" + CloneSource + ":ro",
			Note:  "Host repository (read-only), cloned in the VM",
		}},
		// msb create needs the workdir to exist; the clone is mounted over it on start
		Patches: []any{map[string]any{"mkdir": map[string]any{"path": workspace}}},
		Setup: &Setup{
			"Mount the clone of the host repository at " + repo + " (cloned on the first start)",
			vars + cloneScript,
		},
	}
}

// RepoTopLevel returns the top level of the git repository workspace is in. It goes up from workspace by
// git's --show-cdup (../..) rather than taking --show-toplevel, which has symlinks resolved, so it keeps
// workspace's own path. Its .git must be a directory: a linked worktree's or a submodule's .git is a file
// pointing to a git dir elsewhere, which isn't mounted
func RepoTopLevel(workspace string) (string, error) {
	cdup, err := exec.Command("git", "-C", workspace, "rev-parse", "--show-cdup").Output()
	if err != nil {
		return "", fmt.Errorf("clone mode needs a git repository; %s isn't in one", workspace)
	}
	root := filepath.Join(workspace, strings.TrimSpace(string(cdup)))
	if fi, err := os.Stat(filepath.Join(root, ".git")); err != nil || !fi.IsDir() {
		return "", errors.New("clone mode needs a repository's main working tree; " + root +
			" is a linked worktree, a submodule or inside .git (run it from the main working tree)")
	}
	return root, nil
}

// HasChanges reports whether the host repository has uncommitted changes or untracked files, which the
// clone doesn't get
func HasChanges(repo string) bool {
	out, err := exec.Command("git", "-C", repo, "--no-optional-locks", "status", "--porcelain").Output()
	return err == nil && len(out) > 0
}
