package mcpgateway

import (
	"os"
	"path/filepath"
	"sync"
)

// The gateway's log, rotated by size, as the gateway may run for weeks: once it's past logMax, it's moved to
// <log>.1 (replacing the one there) and a new one is started
const logMax = 1 << 20

func logPath() string { return filepath.Join(dir(), "gateway.log") }

// stderrPath takes what the gateway writes to stdout/stderr outside its log, such as a panic
func stderrPath() string { return filepath.Join(dir(), "gateway.stderr") }

type rotatingLog struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func openRotatingLog(path string, max int64) (*rotatingLog, error) {
	l := &rotatingLog{path: path, max: max}
	return l, l.open()
}

func (l *rotatingLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, fi.Size()
	return nil
}

// Write rotates first if p would take the log past its max. If the move fails, the same file is opened again;
// if opening fails, the next write tries again
func (l *rotatingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size > 0 && l.size+int64(len(p)) > l.max {
		l.f.Close()
		l.f = nil
		os.Rename(l.path, l.path+".1")
	}
	if l.f == nil {
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}
