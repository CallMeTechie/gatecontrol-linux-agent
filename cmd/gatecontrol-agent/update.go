package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

// updating is what the command needs of the system (tests replace it).
type updating struct {
	latest func(context.Context) (string, error)
	start  func(context.Context) error
	active func(context.Context) bool
	read   func() (*update.Progress, error)
	tick   time.Duration
	// listen: systemd may have given up on the orders of the service in the meantime
	listen   func(context.Context) error
	patience time.Duration // until the unit has to have said something
}

func hostUpdating() *updating {
	return &updating{
		latest: func(ctx context.Context) (string, error) { return update.Latest(ctx, update.Client(), update.Releases) },
		start: func(ctx context.Context) error {
			if err := update.AskRoot(update.RunDir); err != nil {
				return err
			}
			_ = exec.CommandContext(ctx, "systemctl", "reset-failed", update.Unit).Run()                           // #nosec G204 -- a fixed unit
			out, err := exec.CommandContext(ctx, "systemctl", "start", "--no-block", update.Unit).CombinedOutput() // #nosec G204 -- see above
			if err != nil {
				return fmt.Errorf("systemctl: %w %s", err, out)
			}
			return nil
		},
		active: func(ctx context.Context) bool {
			out, _ := exec.CommandContext(ctx, "systemctl", "show", "-p", "ActiveState", "--value", update.Unit).Output() // #nosec G204 -- see above
			s := string(out)
			return s == "active\n" || s == "activating\n" || s == "deactivating\n" || s == "reloading\n"
		},
		read: func() (*update.Progress, error) { return update.ReadProgress(update.ProgressFile()) },
		listen: func(ctx context.Context) error {
			const path = "gatecontrol-agent-update.path"
			_ = exec.CommandContext(ctx, "systemctl", "reset-failed", path).Run()
			return exec.CommandContext(ctx, "systemctl", "start", path).Run()
		},
		tick: 300 * time.Millisecond, patience: 45 * time.Second,
	}
}

// update brings the newest release onto this computer. The work is done by gatecontrol-agent-update.service; here it is started and
// watched, so it goes on when this terminal is gone.
func (a *app) update(ctx context.Context, args []string, sys *updating) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "")
	remote := fs.String("remote", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || (*remote != "" && (*check || (*remote != "on" && *remote != "off"))) {
		return fail(exitUsage, a.t("Aufruf: sudo gatecontrol-agent update [--check | --remote on|off]", "Usage: sudo gatecontrol-agent update [--check | --remote on|off]"))
	}
	if *check {
		return a.updateCheck(ctx, sys)
	}
	if err := a.needRoot(); err != nil {
		return err
	}
	if *remote != "" {
		return a.updateRemote(ctx, *remote == "on", sys)
	}
	if sys.active(ctx) {
		fmt.Fprintln(a.out, a.t("Ein Update läuft schon. Hier siehst du, wie weit es ist.", "An update is running already. This is how far it is."))
		p, err := a.follow(ctx, sys, "")
		if p == nil || (p.State != update.Nothing && p.Code != update.ErrTooOften && p.Code != update.ErrOff) {
			return err
		}
		// (it was one that GateControl asked for, and that is pickier: now the one of root)
		for i := 0; sys.active(ctx) && i < 100; i++ {
			time.Sleep(sys.tick)
		}
	}
	old := ""
	if p, _ := sys.read(); p != nil {
		old = p.Run
	}
	if err := sys.start(ctx); err != nil {
		return fail(exitDaemon, err.Error())
	}
	p, err := a.follow(ctx, sys, old)
	if p != nil && p.State == update.Nothing {
		fmt.Fprintln(a.out, a.t("Es gibt nichts Neues.", "There is nothing newer."))
	}
	return err
}

// updateRemote: may GateControl ask this computer to look for an update? Only root decides, and the root part looks itself.
func (a *app) updateRemote(ctx context.Context, on bool, sys *updating) error {
	f := a.store.P.UpdateOff()
	if on {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fail(exitUsage, err.Error())
		}
		if err := sys.listen(ctx); err != nil {
			return fail(exitDaemon, "gatecontrol-agent-update.path: "+err.Error())
		}
		fmt.Fprintln(a.out, a.t("GateControl darf diesen Rechner bitten, nach einem Update zu sehen.", "GateControl may ask this computer to look for an update."))
		return nil
	}
	if err := config.WriteFileAtomic(f, []byte("sudo gatecontrol-agent update --remote on\n"), 0o644); err != nil {
		return fail(exitUsage, err.Error())
	}
	fmt.Fprintln(a.out, a.t("Updates aus GateControl sind für diesen Rechner aus, auch die automatischen. Hier geht es weiter mit: sudo gatecontrol-agent update",
		"Updates from GateControl are off for this computer, the automatic ones too. Here it still works with: sudo gatecontrol-agent update"))
	return nil
}

func (a *app) updateCheck(ctx context.Context, sys *updating) error {
	a.installed(version.Version)
	if !update.ValidVersion(version.Version) {
		return fail(exitRejected, a.why(&update.Progress{State: update.Failed, Code: update.ErrNotRelease}))
	}
	v, err := sys.latest(ctx)
	if err != nil {
		p := update.Progress{State: update.Failed, Code: update.CodeOf(err)}
		return fail(updateExit(p.Code), a.why(&p))
	}
	if !update.Newer(v, version.Version) {
		fmt.Fprintln(a.out, a.t("Es gibt nichts Neues.", "There is nothing newer."))
		return nil
	}
	a.found(v)
	fmt.Fprintln(a.out, a.t("Installieren: sudo gatecontrol-agent update", "To install it: sudo gatecontrol-agent update"))
	return nil
}

func (a *app) installed(v string) { fmt.Fprintln(a.out, a.t("Installiert: ", "Installed: ")+v) }
func (a *app) found(v string)     { fmt.Fprintln(a.out, a.t("Neu:         ", "New:       ")+v) }

// follow prints what the unit reports until it ends. old: the report that was there before.
func (a *app) follow(ctx context.Context, sys *updating, old string) (*update.Progress, error) {
	said, from, to := "", false, false
	begin := time.Now()
	for {
		running := sys.active(ctx) // asked first: what it wrote before its end is read below
		p, err := sys.read()
		fresh := err == nil && p != nil && p.Run != old
		if fresh {
			if !from && p.From != "" {
				a.installed(p.From)
				from = true
			}
			if !to && p.To != "" {
				a.found(p.To)
				to = true
			}
			if p.Ended() {
				return p, a.ended(p)
			}
			if p.Step != said {
				said = p.Step
				a.sayStep(p)
			}
		}
		if (fresh && !running) || (!fresh && time.Since(begin) > sys.patience) {
			return nil, fail(exitDaemon, a.t("Das Update ist abgebrochen. Den Grund zeigt: ", "The update broke off. For the reason see: ")+updateLog)
		}
		select {
		case <-ctx.Done():
			return nil, fail(exitOK, a.t("Das Update läuft weiter. Wie weit es ist, zeigt noch einmal: sudo gatecontrol-agent update",
				"The update goes on. To see how far it is, run again: sudo gatecontrol-agent update"))
		case <-time.After(sys.tick):
		}
	}
}

const updateLog = "sudo journalctl -u gatecontrol-agent-update"

func (a *app) sayStep(p *update.Progress) {
	text := ""
	switch p.Step {
	case update.StepLoad:
		text = a.t("Lade "+p.To+" von github.com und prüfe die Signatur", "Downloading "+p.To+" from github.com and checking the signature")
	case update.StepInstall:
		text = a.t("Installiere "+p.To+". Das läuft auch weiter, wenn die Verbindung abbricht.", "Installing "+p.To+". This goes on when the connection breaks off.")
	case update.StepStart:
		text = a.t("Warte, bis der Agent wieder läuft", "Waiting until the agent runs again")
	case update.StepBack:
		text = a.t(p.To+" läuft nicht richtig. Zurück zu "+p.From, p.To+" does not run properly. Returning to "+p.From)
	}
	if text != "" {
		fmt.Fprintln(a.out, "==> "+text)
	}
}

func (a *app) ended(p *update.Progress) error {
	switch p.State {
	case update.Nothing:
		return nil
	case update.Done:
		fmt.Fprintln(a.out, a.t("Fertig: "+p.From+" → "+p.To+". Anmeldung und Freigaben sind wie vorher.", "Done: "+p.From+" → "+p.To+". The sign-in and the shares are as before."))
		return nil
	}
	return fail(updateExit(p.Code), a.why(p))
}

func updateExit(code string) int {
	if code == update.ErrOffline {
		return exitNetwork
	}
	return exitRejected
}

// why says what went wrong and how the computer is now.
func (a *app) why(p *update.Progress) string {
	s := a.updateReason(p)
	switch {
	case p.Back:
		s += a.t(" "+p.From+" läuft wieder.", " "+p.From+" runs again.")
	case p.Code == update.ErrBack:
	case !p.Changed && p.From != "":
		s += a.t(" Geändert wurde nichts, "+p.From+" bleibt.", " Nothing was changed, "+p.From+" stays.")
	}
	return a.t("Nicht aktualisiert: ", "Not updated: ") + s
}

func (a *app) updateReason(p *update.Progress) string {
	switch p.Code {
	case update.ErrOffline:
		return a.t("github.com ist nicht erreichbar. Hat der Rechner Internet?", "github.com cannot be reached. Is the computer online?")
	case update.ErrRelease:
		return a.t("Die neue Version ist auf github.com nicht vollständig. Versuche es später noch einmal.", "The new version is not complete on github.com. Try again later.")
	case update.ErrSignature:
		return a.t("Die Signatur ließ sich nicht bestätigen. Das Paket wurde nicht installiert.", "The signature could not be confirmed. The package was not installed.")
	case update.ErrNoWayBack:
		return a.t("Das Paket der jetzigen Version ließ sich nicht laden. Ohne den Weg zurück geht es nicht weiter.", "The package of the present version could not be loaded. Without a way back it does not go on.")
	case update.ErrSpace:
		if p.NeedMB > 0 {
			return a.t("Unter "+p.Path+" sind nur "+strconv.Itoa(p.FreeMB)+" MB frei, nötig sind "+strconv.Itoa(p.NeedMB)+" MB.",
				"Only "+strconv.Itoa(p.FreeMB)+" MB are free below "+p.Path+", "+strconv.Itoa(p.NeedMB)+" MB are needed.")
		}
		return a.t("Die Platte ist voll.", "The disk is full.")
	case update.ErrReadOnly:
		return a.t("Unter "+p.Path+" kann nicht geschrieben werden.", p.Path+" cannot be written.")
	case update.ErrNotPackaged:
		return a.t("Der Agent wurde hier nicht mit apt, pacman oder dnf installiert.", "The agent was not installed with apt, pacman or dnf here.")
	case update.ErrNotRelease:
		return a.t("Hier läuft eine selbst gebaute Version.", "This is a build of your own.")
	case update.ErrBusy:
		return a.t("Ein anderes Programm installiert gerade etwas. Versuche es danach noch einmal.", "Another program is installing something. Try again after that.")
	case update.ErrInterrupted:
		return a.t("Eine frühere Installation ist unterbrochen worden. Bringe sie zu Ende: sudo dpkg --configure -a", "An earlier installation was interrupted. Finish it: sudo dpkg --configure -a")
	case update.ErrInstall:
		return a.t("Die Installation ist fehlgeschlagen. Grund: ", "The installation failed. Reason: ") + updateLog + "."
	case update.ErrStart:
		return a.t(p.To+" ist nicht gestartet. Grund: ", p.To+" did not start. Reason: ") + updateLog + "."
	case update.ErrLink:
		return a.t(p.To+" hat sich nicht wieder mit GateControl verbunden. Grund: ", p.To+" did not connect to GateControl again. Reason: ") + updateLog + "."
	case update.ErrBack:
		return a.t("Auch der Weg zurück zu "+p.From+" hat nicht geklappt. Grund: ", "Returning to "+p.From+" did not work either. Reason: ") + updateLog + "."
	case update.ErrOff:
		return a.t("Updates aus GateControl sind an diesem Rechner aus.", "Updates from GateControl are switched off at this computer.")
	case update.ErrTooOften:
		return a.t("Es wurde zu oft nach einem Update gefragt. Warte eine Stunde.", "An update was asked for too often. Wait an hour.")
	case update.ErrStopped:
		return a.t("Der Rechner wird gerade heruntergefahren.", "The computer is being shut down.")
	}
	return a.t("Ein Fehler, den es nicht geben sollte. Grund: ", "An error that should not be. Reason: ") + updateLog + "."
}
