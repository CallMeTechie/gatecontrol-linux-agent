package agent

import (
	"context"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/claude"
)

// claudeLoop answers Claude Code on this computer (package claude). Without it everything else goes on.
func (a *Agent) claudeLoop(ctx context.Context) {
	a.mu.Lock()
	server, hub := a.cfg.Server, a.cfg.Hub
	a.mu.Unlock()
	token, err := a.Store.LoadToken()
	if err != nil {
		return
	}
	h, err := claude.NewHub(server, hub, token, api.Fingerprint("/etc/machine-id"))
	if err != nil {
		a.Log.Warn("claude code cannot connect", "err", err)
		return
	}
	s := &claude.Server{Hub: h, Log: a.Log}
	if err := s.Serve(ctx, a.Store.P.ClaudeSocket()); err != nil {
		a.Log.Error("socket for claude code failed", "err", err)
	}
}
