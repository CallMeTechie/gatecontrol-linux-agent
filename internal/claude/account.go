// Package claude lets Claude Code on this computer reach GateControl (docs/feature-mcp.md of the server, „Agent und Server“).
//
// `gatecontrol-agent mcp` is started by Claude Code and only carries its lines to the service, over a socket of its own
// that every account may open. The service looks who is there (SO_PEERCRED), gets a key for exactly this account and passes
// the requests on over the VPN. It decides nothing and reads no tools: whether something is allowed says the server.
package claude

import (
	"bufio"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// errNoAccount: root, an account of a service, or none GateControl can name.
var errNoAccount = errors.New("account")

// errUnknown: perhaps a person, but not in /etc/passwd (LDAP, sssd, systemd-homed).
var errUnknown = errors.New("unknown account")

var accountRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// from here on numbers are given out by the system for services of a moment (and nobody)
const last = 59999

// numbers systemd gives to a service for as long as it runs; nobody follows them
const (
	firstService = 61184
	lastService  = 65535
)

// accounts is where the names come from (tests replace it).
type accounts struct{ passwd, loginDefs string }

var hostAccounts = accounts{passwd: "/etc/passwd", loginDefs: "/etc/login.defs"}

// name of the account of a person with this number.
func (a accounts) name(uid int) (string, error) {
	if uid < a.first() || (uid >= firstService && uid <= lastService) {
		return "", errNoAccount
	}
	if uid > last {
		return "", errUnknown
	}
	f, err := os.Open(a.passwd)
	if err != nil {
		return "", errNoAccount
	}
	defer func() { _ = f.Close() }()
	return nameOf(f, uid)
}

func nameOf(passwd io.Reader, uid int) (string, error) {
	sc := bufio.NewScanner(passwd)
	for sc.Scan() {
		w := strings.Split(sc.Text(), ":")
		if len(w) < 7 || w[2] != strconv.Itoa(uid) {
			continue
		}
		if w[0] == "root" || !accountRE.MatchString(w[0]) || strings.HasSuffix(w[6], "/nologin") || strings.HasSuffix(w[6], "/false") {
			return "", errNoAccount
		}
		return w[0], nil
	}
	return "", errUnknown
}

// first number of an account of a person (UID_MIN), never below 1000 whatever the file says.
func (a accounts) first() int {
	const usual = 1000
	b, err := os.ReadFile(a.loginDefs)
	if err != nil {
		return usual
	}
	for _, l := range strings.Split(string(b), "\n") {
		if w := strings.Fields(l); len(w) == 2 && w[0] == "UID_MIN" {
			if n, err := strconv.Atoi(w[1]); err == nil && n > usual {
				return n
			}
		}
	}
	return usual
}
