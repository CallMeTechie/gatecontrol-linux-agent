package update

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/agent"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/ctl"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

// Host is the Updater of this computer (Verify is still missing).
func Host(dir string, log *slog.Logger) *Updater {
	return &Updater{
		Installed: version.Version, GOARCH: runtime.GOARCH, Releases: Releases, HTTP: Client(), Dir: dir, Log: log,
		Run: run, LookPath: exec.LookPath, Status: status, Free: free,
		Tick: 2 * time.Second, StartWait: time.Minute, LinkWait: 3 * time.Minute, LockWait: 5 * time.Minute,
		PacmanLock: "/var/lib/pacman/db.lck",
	}
}

func seconds(d time.Duration) string { return strconv.Itoa(int(d / time.Second)) }

func run(ctx context.Context, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...) // #nosec G204 -- programs of the system with fixed arguments
	c.Env = append(os.Environ(), "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1")
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = time.Minute
	out, err := c.CombinedOutput()
	return string(out), err
}

func status(ctx context.Context) (*agent.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var s agent.Status
	if err := ctl.Call(ctx, config.DefaultPaths().Socket(), "status", nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func free(dir string) (uint64, bool, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, false, err
	}
	const readOnly = 1                                            // ST_RDONLY
	return s.Bavail * uint64(s.Bsize), s.Flags&readOnly != 0, nil // #nosec G115 -- a block size
}
