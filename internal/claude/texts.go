package claude

import (
	"errors"
	"net/http"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
)

// errCut: the stream ended before the answer.
var errCut = errors.New("cut")

var texts = map[string][2]string{
	"no_access":        {"Für dieses Konto gibt es keinen eingeschalteten Zugang. Schalte ihn in GateControl unter Einstellungen › MCP-Zugang beim Rechner ein.", "There is no switched-on access for this account. Switch it on in GateControl at the computer, under Settings › MCP access."},
	"stopped":          {"Claude ist in GateControl überall gestoppt.", "Claude is stopped everywhere in GateControl."},
	"license_required": {"Die Lizenz von GateControl enthält API-Zugänge nicht.", "The licence of GateControl does not include API access."},
	"not_vpn":          {"Die Anfrage kam nicht über das VPN an. Prüfe die Verbindung: sudo gatecontrol-agent status", "The request did not arrive through the VPN. Check the connection: sudo gatecontrol-agent status"},
	"invalid":          {"Mit diesem Konto geht es nicht.", "This account cannot be used."},
	"account":          {"Mit root oder dem Konto eines Dienstes geht es nicht. Starte Claude Code mit deinem eigenen Konto.", "Not with root or the account of a service. Start Claude Code with your own account."},
	"unknown_account":  {"Dieses Konto steht nicht in /etc/passwd, vermutlich kommt es aus einem Verzeichnis (LDAP, sssd) oder von systemd-homed. Damit geht es noch nicht. Nimm ein lokales Konto.", "This account is not in /etc/passwd, it probably comes from a directory (LDAP, sssd) or systemd-homed. That does not work yet. Use a local account."},
	"server_old":       {"Dieses GateControl kennt Claude Code noch nicht. Aktualisiere den Server.", "This GateControl does not know Claude Code yet. Update the server."},
	"rate_limited":     {"Zu viele Anfragen. Versuche es in ein paar Minuten noch einmal.", "Too many requests. Try again in a few minutes."},
	"device":           {"GateControl nimmt diesen Rechner nicht an. Melde ihn neu an: sudo gatecontrol-agent enroll", "GateControl does not accept this computer. Enroll it again: sudo gatecontrol-agent enroll"},
	"cert":             {"Das Zertifikat von GateControl ist nicht in Ordnung, deshalb geht nichts hinaus.", "The certificate of GateControl is not in order, so nothing is sent."},
	"cut":              {"Die Verbindung ist vor der Antwort abgerissen.", "The connection broke before the answer."},
	"unreachable":      {"GateControl ist über das VPN gerade nicht erreichbar.", "GateControl cannot be reached through the VPN right now."},
	"failed":           {"GateControl konnte das nicht beantworten.", "GateControl could not answer this."},
}

func textOf(reason, lang string) string {
	t, ok := texts[reason]
	if !ok {
		t = texts["failed"]
	}
	if lang == "de" {
		return t[0]
	}
	return t[1]
}

// explain why something did not work, for the person. What the server wrote stays out of it.
func (r *relay) explain(err error) (reason, text string) {
	reason = reasonOf(err)
	return reason, textOf(reason, r.lang)
}

func reasonOf(err error) string {
	var e *api.Error
	switch {
	case errors.Is(err, errCut):
		return "cut"
	case errors.Is(err, errBroken):
		return "failed"
	case !errors.As(err, &e):
		switch api.NetworkCode(err) {
		case "cert", "cert_time":
			return "cert"
		}
		return "unreachable"
	}
	switch {
	case e.Code == "no_access", e.Code == "stopped", e.Code == "license_required", e.Code == "not_vpn", e.Code == "invalid":
		return e.Code
	case e.Status == http.StatusNotFound:
		return "server_old"
	case e.Status == http.StatusTooManyRequests:
		return "rate_limited"
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden:
		return "device"
	case e.Status == http.StatusBadGateway, e.Status == http.StatusServiceUnavailable, e.Status == http.StatusGatewayTimeout:
		return "unreachable"
	}
	return "failed"
}
