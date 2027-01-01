// Command gatecontrol-agent-update (/usr/lib/gatecontrol-agent/bin/update) is the root part of an update of the agent. Only
// gatecontrol-agent-update.service starts it; it takes no arguments. It is a program of its own, so that what checking signatures
// needs is not part of the service that runs all the time.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/logx"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
)

const dir = "/var/lib/gatecontrol-agent-update"

func main() {
	if len(os.Args) > 1 || os.Getuid() != 0 {
		fmt.Fprintln(os.Stderr, "gatecontrol-agent-update.service starts this program. Use: sudo gatecontrol-agent update")
		os.Exit(1)
	}
	log := logx.New(os.Stderr, slog.LevelInfo, os.Getenv("JOURNAL_STREAM") != "")
	if err := run(log); err != nil {
		log.Error("no update", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := own(dir); err != nil {
		return err
	}
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	u := update.Host(dir, log)
	if err := source(u); err != nil {
		return err
	}
	id := os.Getenv("INVOCATION_ID")
	u.Report = func(p update.Progress) {
		p.Run = id
		if err := p.Write(update.ProgressFile()); err != nil {
			log.Warn("the progress cannot be written", "err", err)
		}
	}
	paths := config.DefaultPaths()
	byRoot := update.TakeRoot(update.RunDir)
	asked, auto, err := update.TakeOrder(paths.UpdateApply())
	if err != nil {
		return err
	}
	if asked && !byRoot {
		u.Auto = auto
		if _, err := os.Lstat(paths.UpdateOff()); err == nil {
			// (not a failure of this unit: the person wanted it so)
			u.Refuse(update.ErrOff)
			log.Info("asked by the service, but that is switched off here (gatecontrol-agent update --remote on)")
			return nil
		}
		if u.TooOften() {
			u.Refuse(update.ErrTooOften)
			log.Warn("asked by the service too often, not listening to it for an hour")
			pause(ctx, u)
			return nil
		}
	}
	if p := u.Update(ctx); p.State == update.Failed {
		return errors.New(p.Code)
	}
	return nil
}

// pause: a service gone wild is not listened to for an hour. This unit ends at once, so that root can still use it.
func pause(ctx context.Context, u *update.Updater) {
	const path = "gatecontrol-agent-update.path"
	if out, err := u.Run(ctx, "systemd-run", "--collect", "--on-active=1h", "--unit=gatecontrol-agent-update-again", "systemctl", "start", path); err != nil {
		u.Log.Warn("orders of the service stay off until the next start of the computer", "err", err, "said", out)
	}
	if out, err := u.Run(ctx, "systemctl", "stop", path); err != nil {
		u.Log.Error("orders of the service cannot be paused", "err", err, "said", out)
	}
}

// own: the directory is root's alone. What lies in it is installed.
func own(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.IsDir() || st.Uid != 0 || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s does not belong to root alone", dir)
	}
	return nil
}

// lock: one at a time, however it was started.
func lock(dir string) (func(), error) {
	f, err := os.Open(dir) // #nosec G304 -- a fixed path
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, errors.New("another update is running")
	}
	return func() { _ = f.Close() }, nil
}
