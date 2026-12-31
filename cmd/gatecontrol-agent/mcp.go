package main

import (
	"context"
	"errors"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/claude"
)

// mcp: started by Claude Code („claude mcp add gatecontrol -- gatecontrol-agent mcp“), not by hand. Standard output belongs
// to the protocol; what a person should read goes to the error output, Claude Code shows it.
func (a *app) mcp(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return fail(exitUsage, a.usage())
	}
	err := claude.Pipe(ctx, a.store.P.ClaudeSocket(), a.lang, a.in, a.out)
	var no *claude.Refused
	switch {
	case err == nil:
		return nil
	case errors.As(err, &no):
		return fail(exitRejected, no.Text)
	}
	return fail(exitDaemon, a.t("Der Dienst antwortet nicht. Ist der Rechner angemeldet und der Dienst nach dem Update neu gestartet? sudo systemctl restart gatecontrol-agent",
		"The service does not answer. Is the computer enrolled, and was the service restarted after the update? sudo systemctl restart gatecontrol-agent"))
}
