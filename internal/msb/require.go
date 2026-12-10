package msb

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// installHints says how to get each host command mbx needs.
var installHints = map[string]string{
	"msb":    "install microsandbox (https://docs.microsandbox.dev)",
	"docker": "install Docker on the host (Docker Desktop, Lima, etc.) and start it",
}

// Require returns an error naming the commands missing from PATH, with how to get each.
func Require(names ...string) error {
	var missing []string
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			missing = append(missing, fmt.Sprintf("%s isn't found in PATH: %s", name, installHints[name]))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(missing, "; "))
}

// RequireKVM checks, on Linux, that /dev/kvm can be opened read-write, as msb doctor does. msb create
// doesn't check it: the VM aborts at boot, and the msb logs its error points to has no sandbox left to show.
func RequireKVM() error {
	if runtime.GOOS != "linux" {
		return nil
	}
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("the VM can't boot without KVM (%w): run msb doctor and follow its fixes (see https://docs.microsandbox.dev/troubleshooting/linux)", err)
	}
	return f.Close()
}
