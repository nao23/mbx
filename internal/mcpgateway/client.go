// Package mcpgateway is the MCP gateway on the host.
// It listens on a unix socket per sandbox, which msb exposes to that sandbox only, at a vsock port,
// so the socket tells which sandbox a request comes from without any credential in the VM.
// It forwards each request with a token kept on the host:
// mbx's own OAuth login, or for claude.ai connectors (claudeai:<name>) the host claude's token.
package mcpgateway

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/msb"
	"github.com/nao23/mbx/internal/ui"
)

// Registration is written by mbx run and removed with the sandbox.
type Registration struct {
	ID      string   `json:"id"` // names the sandbox's socket
	Servers []string `json:"servers"`
	Session string   `json:"session"` // a client session ID, for servers that need one (claude.ai connectors)
}

func dir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "mbx", "mcp-gateway")
}

func SandboxFile(name string) string {
	return filepath.Join(dir(), "sandboxes", name+".json")
}

// SocketPath is the sandbox's socket. Kept short, as a unix socket path is limited to 104 bytes on macOS
func SocketPath(id string) string {
	return filepath.Join(dir(), "s", id+".sock")
}

// Registered returns the sandbox's registration, or nil.
func Registered(name string) *Registration {
	data, err := os.ReadFile(SandboxFile(name))
	if err != nil {
		return nil
	}
	var reg Registration
	if json.Unmarshal(data, &reg) != nil || reg.ID == "" {
		return nil
	}
	return &reg
}

// registrations returns the registered sandboxes by name.
func registrations() map[string]*Registration {
	regs := map[string]*Registration{}
	files, _ := filepath.Glob(filepath.Join(dir(), "sandboxes", "*.json"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		if reg := Registered(name); reg != nil {
			regs[name] = reg
		}
	}
	return regs
}

func pid() int {
	data, err := os.ReadFile(filepath.Join(dir(), "gateway.pid"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return 0
	}
	return pid
}

// Start does nothing if the gateway is running.
func Start() error {
	if pid := pid(); pid != 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(dir(), "sandboxes"), 0o700); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The gateway writes its log itself (rotated); this takes the rest, such as a panic or an error at startup
	stderr, err := os.OpenFile(stderrPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer stderr.Close()
	cmd := exec.Command(exe, "mcp-gw", "serve")
	cmd.Stdout, cmd.Stderr = stderr, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // outlive this mbx
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if err := os.WriteFile(filepath.Join(dir(), "gateway.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case <-exited:
		return fmt.Errorf("MCP gateway exited at startup; see %s and %s", stderrPath(), logPath())
	case <-time.After(300 * time.Millisecond):
	}
	ui.Done("MCP gateway started", fmt.Sprintf("pid %d", pid))
	return nil
}

// waitSocket waits for the gateway to open the sandbox's socket.
func waitSocket(id string) error {
	for i := 0; i < 50; i++ {
		if fi, err := os.Stat(SocketPath(id)); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the MCP gateway didn't open %s; see %s", SocketPath(id), logPath())
}

func Stop() error {
	pid := pid()
	if pid == 0 {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return err
	}
	for i := 0; i < 30 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	os.Remove(filepath.Join(dir(), "gateway.pid"))
	ui.Done("MCP gateway stopped", fmt.Sprintf("pid %d", pid))
	return nil
}

func Status() error {
	st := ui.For(os.Stdout)
	home, _ := os.UserHomeDir()
	if pid := pid(); pid != 0 {
		log := strings.Replace(logPath(), home, "~", 1)
		fmt.Printf("%s %s  %s\n", st.OK(), st.Bold("MCP gateway running"), st.Dim(fmt.Sprintf("pid %d · log %s", pid, log)))
	} else {
		fmt.Printf("%s %s\n", st.Dim("○"), st.Bold("MCP gateway not running"))
	}

	regs := registrations()
	if len(regs) == 0 {
		return nil
	}
	names := make([]string, 0, len(regs))
	width := 0
	for name := range regs {
		names = append(names, name)
		width = max(width, len(name))
	}
	slices.Sort(names)
	fmt.Println("\n" + st.Bold("Sandboxes"))
	for _, name := range names {
		reg := regs[name]
		mark := st.OK()
		if fi, err := os.Stat(SocketPath(reg.ID)); err != nil || fi.Mode()&os.ModeSocket == 0 {
			mark = st.Dim("○") // the gateway isn't serving it
		}
		sock := strings.Replace(SocketPath(reg.ID), home, "~", 1)
		fmt.Printf("  %s %s  %s\n", mark, ui.Pad(name, width), st.Dim(strings.Join(reg.Servers, ", ")+" · "+sock))
	}
	return nil
}

// Setup registers the sandbox and starts the gateway if needed, which then opens the sandbox's socket.
func Setup(r *msb.Runner, cfg *config.Config, name string, servers []string) (*Registration, error) {
	// Without a login, the server just fails to connect in the VM.
	// The gateway reads the login on each connection until it has one,
	// so logging in later and reconnecting (/mcp in claude) works
	for _, s := range servers {
		if _, ok := sourceFor(s).(oauthServer); !ok {
			continue // not one mbx logs in to
		}
		def, _ := cfg.MCPServer(s)
		ok, err := LoggedIn(s, def.URL)
		if err != nil {
			return nil, err
		}
		if !ok {
			ui.Warn(fmt.Sprintf("not logged in to %s (mbx mcp login %s)", s, s))
		}
	}
	r.Step(
		msb.OnHost,
		"Register the sandbox with the MCP gateway",
		"The gateway opens a unix socket for this sandbox only, which may use "+strings.Join(servers, ", "),
	)
	reg, err := register(r, name, servers)
	if err != nil {
		return nil, err
	}
	if err := StartFor(r, reg); err != nil {
		return nil, err
	}
	return reg, nil
}

// StartFor starts the gateway if it isn't running, and waits for it to open the sandbox's socket.
func StartFor(r *msb.Runner, reg *Registration) error {
	r.Step(
		msb.OnHost,
		"Start the MCP gateway if it isn't running",
		"Forwards the VM's MCP requests with tokens kept on the host; one gateway serves all sandboxes",
	)
	return r.Do(
		func() error {
			if err := Start(); err != nil {
				return err
			}
			return waitSocket(reg.ID)
		},
		"mbx", "mcp-gw", "start",
	)
}

// register uses a placeholder ID in dry-run mode.
func register(r *msb.Runner, name string, servers []string) (*Registration, error) {
	reg := &Registration{ID: randomHex(8), Servers: servers, Session: newUUID()}
	if r.DryRun {
		reg = &Registration{ID: "<id>", Servers: servers}
	} else if p := SocketPath(reg.ID); len(p) > 103 {
		return nil, fmt.Errorf("the MCP gateway's socket path %s is too long for a unix socket", p)
	}
	data, _ := json.Marshal(reg)
	return reg, r.WriteFile(SandboxFile(name), data, "socket ID, servers, session ID")
}

// URL is the server's URL in the VM, served by the bridge to the sandbox's socket (see BridgeScript).
func URL(port int, server string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/%s", port, url.PathEscape(server))
}

//go:embed bridge.sh
var bridgeScript string

// BridgeScript starts socat in the VM, relaying 127.0.0.1:<port> to the vsock port
// that msb exposes the sandbox's socket on (bridge.sh).
func BridgeScript(port int) string {
	return fmt.Sprintf("port=%d\n", port) + bridgeScript
}

func randomHex(n int) string {
	b := make([]byte, n/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80 // version 4, RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
