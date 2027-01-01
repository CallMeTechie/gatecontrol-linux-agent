//go:build updatetest

// Only in the packages test/update/run.sh makes for itself (go build -tags updatetest): releases of a server of the test, and
// instead of the signature a list of checksums. CI makes sure that no other package contains this.
package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
)

func source(u *update.Updater) error {
	b, err := os.ReadFile("/etc/updatetest-releases")
	if err != nil {
		return err
	}
	u.Releases = strings.TrimSpace(string(b))
	u.List = strings.TrimSuffix(u.Releases, "/r") + "/list"
	u.StartWait, u.LockWait = 20*time.Second, 10*time.Second
	u.Verify = func(_ context.Context, b []byte) (*update.Signed, error) {
		s := update.Signed{At: time.Now().Add(-100 * 24 * time.Hour)}
		return &s, json.Unmarshal(b, &s.Files)
	}
	return nil
}
