package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/logx"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
)

// (variables for the tests)
var (
	keepFirst = 20 * time.Second // an installation is running, mostly the one that brought this version
	keepMost  = 5 * time.Minute
	keepAgain = time.Minute // to look whether the note is still there
	keepEnd   = 2 * time.Hour
)

// keepSSH notes an openssh-server that is there as wanted (prepare.KeepSSH): once in the life of an installation, started by
// gatecontrol-agent-keep-ssh.service. What does not work now is tried again, after two hours with the next start of the computer.
func (a *app) keepSSH(ctx context.Context, sys *prepare.System) error {
	if err := a.needRoot(); err != nil {
		return err
	}
	log := logx.New(a.errw, levelOf(os.Getenv("GATECONTROL_AGENT_LOG")), os.Getenv("JOURNAL_STREAM") != "")
	ctx, end := context.WithTimeout(ctx, keepEnd)
	defer end()
	pause, last := keepFirst, ""
	for {
		done, err := sys.KeepSSH(ctx)
		if err == nil && done {
			if err = config.WriteFileAtomic(a.store.P.SSHKept(), []byte("openssh-server\n"), 0o644); err == nil {
				return nil
			}
		}
		wait := pause
		switch {
		case ctx.Err() != nil:
		case err == nil:
			log.Info("openssh-server is noted as wanted: autoremove does not take it away")
			wait = keepAgain
		default:
			if err.Error() != last {
				last = err.Error()
				if errors.Is(err, prepare.ErrPackagesBusy) {
					log.Info("openssh-server is not noted as wanted yet, trying again", "err", err)
				} else {
					log.Warn("openssh-server is not noted as wanted yet, trying again (by hand: apt-mark manual / dnf mark user openssh-server)", "err", err)
				}
			}
			pause = min(2*pause, keepMost)
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				log.Warn("openssh-server is not noted as wanted, trying again with the next start of the computer")
			}
			return nil
		case <-time.After(wait):
		}
	}
}
