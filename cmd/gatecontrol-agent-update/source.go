//go:build !updatetest

package main

import (
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update/sign"
)

// source: the releases on GitHub with their signature. There is no setting for it.
func source(u *update.Updater) error {
	u.Verify = sign.Verify
	return nil
}
