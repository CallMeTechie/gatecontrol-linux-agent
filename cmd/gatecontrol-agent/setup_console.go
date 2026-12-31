package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/ctl"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

// setup <server>: the same set-up without a screen. The console shows a code that is confirmed in GateControl (a QR code opens the
// page for it), opens the page in the home network on key 2, and takes a setup code on key 3.

const setupUsage = "sudo gatecontrol-agent setup [<server> [--user ACCOUNT] [--name NAME] [--no-tmux] [--desktop] [--lan]]"

type consoleOptions struct {
	user, name           string
	noTmux, desktop, lan bool
}

func consoleFlags(fs *flag.FlagSet) *consoleOptions {
	c := &consoleOptions{}
	fs.StringVar(&c.user, "user", "", "account for the terminal")
	fs.StringVar(&c.name, "name", "", "name in GateControl")
	fs.BoolVar(&c.noTmux, "no-tmux", false, "")
	fs.BoolVar(&c.desktop, "desktop", false, "")
	fs.BoolVar(&c.lan, "lan", false, "open the page in the home network at once")
	return c
}

func (c *consoleOptions) any() bool { return *c != consoleOptions{} }

// console is the terminal of the person.
type console struct {
	a      *app
	out    io.Writer
	tty    *os.File // nil: nobody can press a key
	width  int
	colour bool
}

func (a *app) setupInConsole(ctx context.Context, address string, c *consoleOptions) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP) // the terminal is gone: as with Ctrl+C
	defer stop()
	if a.uid != 0 {
		return fail(exitUsage, a.t("Dafür braucht es root: sudo gatecontrol-agent setup …", "This needs root: sudo gatecontrol-agent setup …"))
	}
	server, err := config.NormalizeServer(address)
	if err != nil {
		return fail(exitUsage, a.t("Der Server muss eine https://-Adresse sein.", "The server must be an https:// address."))
	}
	if a.store.Enrolled() && !a.unfinished(ctx) {
		cfg, err := a.store.LoadAgent()
		if err != nil {
			return fail(exitNotEnrolled, err.Error())
		}
		fmt.Fprintln(a.out, a.t("Dieser Rechner ist schon verbunden: "+cfg.Server, "This computer is connected already: "+cfg.Server))
		return nil
	}
	o, uid, err := a.consoleOrder(server, c)
	if err != nil {
		return err
	}
	con := a.openConsole()
	defer con.close()
	call := func(op string, args any) (*consoleState, error) {
		var s consoleState
		return &s, ctl.Call(ctx, setupSocket(), op, args, &s)
	}
	me := linkArgs{UID: uid, Lang: a.lang}
	if _, err := call("state", nil); err != nil { // (one that is there goes on)
		if err := a.startHelper(ctx); err != nil {
			return err
		}
		if err := a.untilHelper(ctx, func() error { _, err := call("state", nil); return err }); err != nil {
			return err
		}
	}
	pair := func() error {
		_, err := call("pair", consoleArgs{me, o})
		if err != nil && err.Error() == "busy" { // it works already, for the page or since the last time
			return nil
		}
		return err
	}
	if err := pair(); err != nil {
		return fail(exitDaemon, err.Error())
	}
	return con.run(ctx, &o, me, c.lan, call, pair)
}

// consoleOrder: what was asked for, or what fits: the account of the person who called sudo, else the one for maintenance.
func (a *app) consoleOrder(server string, c *consoleOptions) (setup.Order, int, error) {
	m := &machine{app: *a}
	loginuid, _ := os.ReadFile("/proc/self/loginuid")
	uid := callingUID(os.Getenv, loginuid)
	o := setup.Order{Name: c.name, Account: c.user, Tmux: !c.noTmux, Desktop: c.desktop, Server: server}
	if o.Name == "" {
		o.Name = m.Hostname()
	}
	if !setup.ValidName(strings.TrimSpace(o.Name)) {
		return o, uid, fail(exitUsage, a.t("Dieser Name geht nicht. Nimm 1 bis 60 Buchstaben, Ziffern, Leerzeichen und . _ - + & # @ / : , ( )", "This name does not work. Use 1 to 60 letters, digits, blanks and . _ - + & # @ / : , ( )"))
	}
	list := m.Accounts(uid)
	if o.Account == "" {
		o.Account = setup.NewAccount
		if len(list) > 0 && list[0].Kind == "own" {
			o.Account = list[0].Name
		}
		return o, uid, nil
	}
	for _, u := range []int{uid, -1} { // (named on purpose: the account of somebody else is fine too)
		for _, x := range m.Accounts(u) {
			if x.Name == o.Account {
				return o, u, nil
			}
		}
	}
	return o, uid, fail(exitUsage, a.t("Das Konto "+o.Account+" gibt es hier nicht, oder es geht dafür nicht.", "There is no account "+o.Account+" here, or it does not work for this."))
}

func (a *app) openConsole() *console {
	c := &console{a: a, out: a.out, width: 80}
	// (after `wget … | sh` the standard input is the script)
	if f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		c.tty = f
		if w, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ); err == nil && w.Col > 0 { // #nosec G115 -- a file number
			c.width = int(w.Col)
		}
		c.colour = os.Getenv("TERM") != "dumb" && os.Getenv("TERM") != ""
	}
	return c
}

func (c *console) close() {
	if c.tty != nil {
		_ = c.tty.Close()
	}
}

func (c *console) t(de, en string) string { return c.a.t(de, en) }

func (c *console) step(de, en string) { fmt.Fprintln(c.out, "==> "+c.t(de, en)) }

// keys sends every key that is pressed. release puts the terminal back.
func (c *console) keys(ctx context.Context) (<-chan byte, func()) {
	if c.tty == nil {
		return nil, func() {}
	}
	fd := int(c.tty.Fd()) // #nosec G115 -- a file number
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, func() {}
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 0, 1 // a tenth of a second
	if unix.IoctlSetTermios(fd, unix.TCSETS, &raw) != nil {
		return nil, func() {}
	}
	ctx, stop := context.WithCancel(ctx)
	out, ended := make(chan byte), make(chan struct{})
	go func() {
		defer close(ended)
		b := make([]byte, 1)
		for ctx.Err() == nil {
			n, err := unix.Read(fd, b)
			if err != nil && !errors.Is(err, unix.EINTR) && !errors.Is(err, unix.EAGAIN) {
				return
			}
			if n == 1 {
				select {
				case out <- b[0]:
				case <-ctx.Done():
				}
			}
		}
	}()
	return out, func() { stop(); <-ended; _ = unix.IoctlSetTermios(fd, unix.TCSETS, old) }
}

type caller func(op string, args any) (*consoleState, error)

// run until the computer is connected.
func (c *console) run(ctx context.Context, o *setup.Order, me linkArgs, lan bool, call caller, pair func() error) error {
	keys, release := c.keys(ctx)
	defer func() { release() }()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	shown := &shown{steps: map[string]string{}}
	if lan {
		c.openLAN(call)
	}
	for {
		s, err := call("state", nil)
		if ctx.Err() != nil {
			return c.aborted(o)
		}
		if err != nil {
			return c.over(o)
		}
		if err := c.show(s, shown, o); err != nil {
			_, _ = call("stop", nil)
			return err
		}
		if s.State.Phase == setup.PhaseDone {
			_ = ctlSeen(call)
			return nil
		}
		if s.State.NoPairing && !shown.typed {
			// an older GateControl: the way it was
			if keys == nil {
				_, _ = call("stop", nil)
				return fail(exitUsage, c.t("Es fehlt ein Einrichtungscode. So geht es: ", "A setup code is missing. Like this: ")+"sudo gatecontrol-agent enroll "+strings.TrimPrefix(o.Server, "https://")+" <code>")
			}
			release()
			var err error
			shown.typed, err = c.typeCode(ctx, o, me, call)
			keys, release = c.keys(ctx)
			if err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return c.aborted(o)
		case <-t.C:
		case k := <-keys:
			waiting := s.State.Phase == setup.PhaseWaiting || (s.State.Phase == setup.PhaseFailed && !s.State.SignedIn)
			switch {
			case k == '1' && s.State.Phase == setup.PhaseFailed && !s.State.SignedIn && !s.State.NoPairing:
				if err := pair(); err != nil {
					return fail(exitDaemon, err.Error())
				}
				shown.reset()
			case k == '2' && waiting && !s.State.NoPairing:
				c.openLAN(call)
			case k == '3' && waiting:
				release()
				_, err := c.typeCode(ctx, o, me, call)
				keys, release = c.keys(ctx)
				if err != nil {
					return err
				}
				shown.reset()
			case (k == '\n' || k == '\r') && s.State.SignedIn:
				_, _ = call("again", nil)
			}
		}
	}
}

func (c *console) over(o *setup.Order) error {
	return fail(exitDaemon, c.t("Die Zeit ist um, oder die Einrichtung wurde beendet. Geändert wurde nichts, was noch offen ist. Noch einmal: ", "The time is up, or the set-up was ended. Once more: ")+again(o))
}

func again(o *setup.Order) string {
	return "sudo gatecontrol-agent setup " + strings.TrimPrefix(o.Server, "https://")
}

func ctlSeen(call caller) error { _, err := call("seen", nil); return err }

func (c *console) aborted(o *setup.Order) error {
	// (the context of the calls has ended)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var s consoleState
	err := ctl.Call(ctx, setupSocket(), "stop", nil, &s)
	fmt.Fprintln(c.out)
	if err == nil && s.State.SignedIn {
		c.step("Der Rechner ist schon angemeldet. Den Rest holt dieser Befehl nach: "+again(o), "The computer is signed in already. This command makes up for the rest: "+again(o))
	} else {
		c.step("Abgebrochen. Der Code auf dem Bildschirm gilt nicht mehr.", "Stopped. The code on the screen is not valid any more.")
	}
	return fail(exitUsage, "")
}

func (c *console) openLAN(call caller) {
	s, err := call("lan", nil)
	if err != nil {
		var de, en string
		switch err.Error() {
		case setup.ErrNoLAN.Error():
			de, en = "Dieser Rechner hat keine Adresse in einem Heimnetz.", "This computer has no address in a home network."
		case setup.ErrPublic.Error():
			de, en = "Dieser Rechner hat eine öffentliche Adresse. Dort öffnet sich die Seite nie.", "This computer has a public address. The page never opens there."
		case setup.ErrCloud.Error():
			de, en = "Das ist ein gemieteter Rechner. Dort öffnet sich die Seite nie.", "This is a rented computer. The page never opens there."
		case setup.ErrVPN.Error():
			de, en = "Die Internetverbindung dieses Rechners läuft über ein VPN oder ein Netz, das sich nicht als Heimnetz erkennen lässt. Dort öffnet sich die Seite nicht.", "The internet connection of this computer goes through a VPN, or a network that cannot be told to be a home network. The page does not open there."
		case setup.ErrPort.Error():
			de, en = "Der Port "+strconv.Itoa(setup.LANPort)+" ist schon belegt.", "The port "+strconv.Itoa(setup.LANPort)+" is in use already."
		default:
			de, en = "Die Seite lässt sich gerade nicht öffnen.", "The page cannot be opened right now."
		}
		c.step(de+" Nimm den Code oben.", en+" Use the code above.")
		return
	}
	if l := s.LAN; l != nil {
		fmt.Fprintf(c.out, "==> %s %s   PIN %s\n", c.t("Einrichtungsseite geöffnet:", "Set-up page open:"), l.URL, c.bold(l.PIN[:3]+" "+l.PIN[3:]))
		fmt.Fprintln(c.out, "    "+c.t("Offen bis "+l.Until+" Uhr, nur für Geräte in deinem Heimnetz.", "Open until "+l.Until+", only for devices in your home network."))
		fmt.Fprintln(c.out, "    "+c.t("Gib in GateControl nur den Code ein, der hier in der Konsole steht. Zeigt die Seite einen anderen, brich ab (Strg+C).", "Type only the code shown here in the console into GateControl. If the page shows another one, stop (Ctrl+C)."))
		if l.Firewall {
			fmt.Fprintln(c.out, "    "+c.t("Die Firewall ufw ist an. Öffnet sich die Seite nicht, blockt sie den Port "+strconv.Itoa(setup.LANPort)+".", "The firewall ufw is on. If the page does not open, it blocks the port "+strconv.Itoa(setup.LANPort)+"."))
		}
	}
}

// typeCode: a setup code from GateControl, as before.
func (c *console) typeCode(ctx context.Context, o *setup.Order, me linkArgs, call caller) (typed bool, err error) {
	if c.tty == nil {
		return false, nil
	}
	fmt.Fprintln(c.out, c.t("Einrichtungscode aus GateControl (Fernzugriff, Gerät hinzufügen), so: 7F3A-91C2-0B5D-E448", "Setup code from GateControl (Remote access, Add device), like: 7F3A-91C2-0B5D-E448"))
	type answer struct {
		line string
		err  error
	}
	lines := make(chan answer, 1)
	go func() {
		line, err := bufio.NewReader(&short{c.tty, 256}).ReadString('\n')
		lines <- answer{line, err}
	}()
	// (typing may take long: the helper has to know that somebody is still here)
	alive := time.NewTicker(3 * time.Second)
	defer alive.Stop()
	line, waiting := "", true
	for waiting {
		select {
		case <-ctx.Done(): // Ctrl+C (whoever still waits for the line ends with the program)
			return false, c.aborted(o)
		case <-alive.C:
			if _, err := call("state", nil); err != nil && ctx.Err() == nil {
				return false, c.over(o)
			}
		case a := <-lines:
			if a.err != nil {
				return false, fail(exitUsage, "")
			}
			line, waiting = a.line, false
		}
	}
	if strings.TrimSpace(line) == "" {
		return false, nil
	}
	x := *o
	x.Code = strings.TrimSpace(line)
	if _, err := call("connect", consoleArgs{me, x}); err != nil {
		return false, fail(exitDaemon, err.Error())
	}
	return true, nil
}

type short struct {
	r io.Reader
	n int
}

func (s *short) Read(p []byte) (int, error) {
	if s.n <= 0 {
		return 0, errors.New("too long")
	}
	n, err := s.r.Read(p[:min(len(p), s.n)])
	s.n -= n
	return n, err
}

// ── what is shown ──

type shown struct {
	code    string
	problem string
	steps   map[string]string
	pinned  bool
	typed   bool
}

func (s *shown) reset() { s.problem, s.steps = "", map[string]string{} }

func (c *console) bold(s string) string {
	if !c.colour {
		return s
	}
	return styleBold + s + styleOff
}

// show what is new. An error ends the set-up.
func (c *console) show(s *consoleState, was *shown, o *setup.Order) error {
	st := s.State
	if p := st.Pairing; p != nil && p.Code != was.code {
		if was.code != "" {
			c.step("Neuer Code. Der alte gilt nicht mehr.", "A new code. The old one is not valid any more.")
		}
		was.code = p.Code
		was.reset()
		c.pairing(p)
	}
	if s.Pinned && !was.pinned {
		c.step("Die Seite im Heimnetz ist zu: Die PIN war 5-mal falsch. Warst du das nicht, ist jemand in deinem Netz neugierig. Taste 2 öffnet sie neu.", "The page in the home network is closed: the PIN was wrong 5 times. If that was not you, somebody in your network is curious. Key 2 opens it anew.")
	}
	was.pinned = s.Pinned
	for _, x := range st.Steps {
		if x.State == "" || was.steps[x.ID] == x.State {
			continue
		}
		was.steps[x.ID] = x.State
		switch x.State {
		case "ok":
			fmt.Fprintln(c.out, "  ✓ "+x.Title)
		case "run":
			if x.Text != "" && x.ID == "prepare" {
				fmt.Fprintln(c.out, "    "+x.Title+": "+x.Text)
			}
		case "bad":
			fmt.Fprintln(c.out, "  ✗ "+x.Title)
		}
	}
	if st.Phase == setup.PhaseDone && st.Result != nil {
		c.done(st.Result)
		return nil
	}
	if st.Problem == nil {
		was.problem = ""
		return nil
	}
	if st.Problem.Code == was.problem {
		return nil
	}
	was.problem = st.Problem.Code
	fmt.Fprintln(c.out, "\n"+c.bold(st.Problem.Title)+"\n"+st.Problem.Text)
	if st.Details != "" {
		if l := strings.Split(strings.TrimSpace(st.Details), "\n"); len(l) > 3 {
			fmt.Fprintln(c.out, "  "+strings.Join(l[3:], "\n  "))
		}
	}
	if st.SignedIn {
		if st.Problem.Step == "" {
			return fail(exitDaemon, "")
		}
		c.step("Der Rechner bleibt angemeldet, es geht von selbst weiter. Eingabetaste: gleich noch einmal prüfen. Strg+C beendet das Warten.", "The computer stays signed in and goes on by itself. Enter: check again now. Ctrl+C ends the waiting.")
		return nil
	}
	if c.tty == nil || st.Problem.Step == "" || st.Problem.Step == "server" {
		return fail(exitDaemon, "")
	}
	was.code = ""
	if st.NoPairing {
		c.step("Taste 3: anderen Einrichtungscode eintippen   Strg+C: abbrechen", "Key 3: type another setup code in   Ctrl+C: stop")
		return nil
	}
	c.step("Taste 1: noch einmal   Taste 3: Einrichtungscode eintippen   Strg+C: abbrechen", "Key 1: once more   Key 3: type a setup code in   Ctrl+C: stop")
	return nil
}

func (c *console) done(r *setup.Result) {
	fmt.Fprintln(c.out, "\n"+c.bold(c.t("Fertig, der Rechner ist verbunden.", "Done, the computer is connected.")))
	fmt.Fprintln(c.out, c.t("In GateControl: ", "In GateControl: ")+r.URL)
	if !r.Open {
		fmt.Fprintln(c.out, c.t("Verbinden geht nur mit Code: sudo gatecontrol-agent code", "Connecting takes a code: sudo gatecontrol-agent code"))
	}
	for _, n := range r.Notes {
		fmt.Fprintln(c.out, c.t("Hinweis: ", "Note: ")+n)
	}
}

func (c *console) pairing(p *setup.Pairing) {
	desktop := c.t("Desktop nicht freigegeben", "desktop not shared")
	if p.Desktop {
		desktop = c.t("Desktop freigegeben", "desktop shared")
	}
	tmux := c.t("Sitzungen enden mit der Verbindung", "sessions end with the connection")
	if p.Tmux {
		tmux = c.t("Sitzungen laufen weiter (tmux)", "sessions keep running (tmux)")
	}
	n := c.bold
	text := []string{
		"",
		n("1") + "  " + c.t("Mit dem Handy: scannen und in GateControl", "With the phone: scan it, and in GateControl"),
		"   " + c.t("diesen Code eingeben:", "type this code in:"),
		"",
		"   " + n(p.Code),
		"",
		"   " + c.t("Bestätige nur, wenn dort steht:", "Confirm only if it says there:"),
		"   " + p.Name,
		"   " + c.t("Terminal mit Konto ", "terminal with the account ") + p.Account,
		"   " + desktop,
		"   " + tmux,
		"",
		n("2") + "  " + c.t("Lieber im Browser im Heimnetz: Taste 2", "Rather in the browser at home: key 2"),
		n("3") + "  " + c.t("Einrichtungscode eintippen: Taste 3", "Type a setup code in: key 3"),
	}
	if c.tty == nil { // nobody can press a key
		text = text[:12]
	}
	fmt.Fprintln(c.out)
	var code []string
	if c.colour {
		code = terminalQR(p.QR)
	}
	wide := 0
	if len(code) > 0 {
		wide = len(p.QR) + 8
	}
	switch {
	case wide == 0 || c.width < wide:
		fmt.Fprintln(c.out, strings.Join(text, "\n"))
	case c.width >= wide+3+46:
		for i := range max(len(code), len(text)) {
			l := strings.Repeat(" ", wide)
			if i < len(code) {
				l = code[i]
			}
			if i < len(text) && text[i] != "" {
				l += "   " + text[i]
			}
			fmt.Fprintln(c.out, l)
		}
	default:
		fmt.Fprintln(c.out, strings.Join(code, "\n")+"\n"+strings.Join(text, "\n"))
	}
	fmt.Fprintln(c.out, "\n"+c.t("Ohne Kamera: ", "Without a camera: ")+p.Link)
	fmt.Fprintln(c.out, c.t("Wartet auf dich … (10 Minuten, Strg+C bricht ab)", "Waiting for you … (10 minutes, Ctrl+C stops)"))
}

// terminalQR draws two rows of the code with one line of characters: black on white whatever the colours of the terminal are, with
// the white border readers need.
func terminalQR(rows []string) []string {
	if len(rows) == 0 {
		return nil
	}
	n := len(rows)
	black := func(x, y int) bool { return x >= 0 && y >= 0 && y < n && x < len(rows[y]) && rows[y][x] == '1' }
	var out []string
	for y := -4; y < n+4; y += 2 {
		var b strings.Builder
		b.WriteString(styleQR)
		for x := -4; x < n+4; x++ {
			switch up, down := black(x, y), black(x, y+1); {
			case up && down:
				b.WriteString("█")
			case up:
				b.WriteString("▀")
			case down:
				b.WriteString("▄")
			default:
				b.WriteByte(' ')
			}
		}
		b.WriteString(styleOff)
		out = append(out, b.String())
	}
	return out
}
