package setup

// problems by code: German title and text, English title and text, where the page goes
var problems = map[string][5]string{
	// the address
	"dns":            {"Diese Adresse gibt es nicht", "Prüfe die Schreibweise. Es ist die Adresse, unter der du GateControl im Browser öffnest.", "This address does not exist", "Check the spelling. It is the address you open GateControl with in the browser.", "server"},
	"unreachable":    {"GateControl antwortet nicht", "Hat dieser Rechner Internet? Öffne die Adresse im Browser. Geht sie dort, versuche es noch einmal.", "GateControl does not answer", "Is this computer online? Open the address in the browser. If it works there, try again.", "server"},
	"cert":           {"Das Zertifikat passt nicht zu dieser Adresse", "Die Verbindung wäre nicht sicher, deshalb geht es hier nicht weiter. Prüfe die Adresse und in GateControl die Domain.", "The certificate does not match this address", "The connection would not be secure, so this stops here. Check the address, and the domain in GateControl.", "server"},
	"cert_time":      {"Zertifikat oder Uhr", "Das Zertifikat gilt nicht zu der Zeit, die dieser Rechner anzeigt. Geht seine Uhr falsch, stelle sie. Sonst ist das Zertifikat von GateControl abgelaufen.", "Certificate or clock", "The certificate is not valid at the time this computer shows. If its clock is wrong, set it. Otherwise the certificate of GateControl has expired.", "server"},
	"no_gatecontrol": {"Dort antwortet kein GateControl", "Unter dieser Adresse läuft etwas anderes. Nimm die Adresse, unter der du GateControl im Browser öffnest.", "This is not a GateControl", "Something else runs at this address. Use the address you open GateControl with in the browser.", "server"},
	"server_invalid": {"Diese Adresse passt nicht", "Sie sieht so aus: gate.example.com", "This address does not fit", "It looks like this: gate.example.com", "server"},
	// the code
	"code_invalid":         {"Der Code ist nicht vollständig", "Er hat 16 Zeichen, nur 0–9 und A–F: 7F3A-91C2-0B5D-E448", "The code is not complete", "It has 16 characters, only 0–9 and A–F: 7F3A-91C2-0B5D-E448", "code"},
	"invalid_or_expired":   {"Dieser Code gilt nicht", "Er ist falsch, abgelaufen oder schon benutzt. Erzeuge in GateControl unter Fernzugriff einen neuen.", "This code is not valid", "It is wrong, expired or used already. Create a new one in GateControl under Remote access.", "code"},
	"user_disabled":        {"Das Konto in GateControl ist gesperrt", "Die Person, der dieser Code gehört, ist dort deaktiviert.", "The account in GateControl is disabled", "The person this code belongs to is disabled there.", "code"},
	"limit_reached":        {"Die Lizenz erlaubt keine weiteren Geräte", "Entferne in GateControl ein Gerät oder erweitere die Lizenz. Danach brauchst du einen neuen Code.", "The licence allows no more devices", "Remove a device in GateControl or extend the licence. Then you need a new code.", "code"},
	"no_valid_scopes":      {"Dieser Code ist nicht für einen Linux-Rechner", "Erzeuge ihn in GateControl unter Fernzugriff, Gerät hinzufügen, Linux-Gerät mit Agent.", "This code is not for a Linux computer", "Create it in GateControl under Remote access, Add device, Linux device with agent.", "code"},
	"no_device":            {"Dieser Code ist nicht für einen Linux-Rechner", "Erzeuge ihn in GateControl unter Fernzugriff, Gerät hinzufügen, Linux-Gerät mit Agent.", "This code is not for a Linux computer", "Create it in GateControl under Remote access, Add device, Linux device with agent.", "code"},
	"fingerprint_required": {"Dieser Code gehört zu einem anderen Gerät", "Erzeuge in GateControl einen neuen Code für diesen Rechner.", "This code belongs to another device", "Create a new code for this computer in GateControl.", "code"},
	"http_429":             {"Zu viele Versuche", "Warte ein paar Minuten und versuche es dann noch einmal.", "Too many attempts", "Wait a few minutes and try again.", "code"},
	// the confirmation in GateControl
	"pair_expired":  {"Der Code ist abgelaufen", "Er gilt 10 Minuten. Lass dir einen neuen anzeigen.", "The code has expired", "It is valid for 10 minutes. Have a new one shown.", "pair"},
	"pair_declined": {"In GateControl abgelehnt", "Dort hat jemand „Das war ich nicht“ gewählt. An diesem Rechner wurde nichts geändert.", "Declined in GateControl", "Somebody chose “That was not me” there. Nothing was changed on this computer.", "pair"},
	"pair_busy":     {"GateControl nimmt gerade keine weiteren Codes an", "Warte ein paar Minuten. Mit einem Einrichtungscode aus GateControl geht es sofort.", "GateControl takes no more codes right now", "Wait a few minutes. With a setup code from GateControl it works at once.", "pair"},
	"pair_changed":  {"Die Bestätigung passt nicht", "GateControl hat etwas anderes bestätigt, als dieser Rechner gefragt hat. Es wurde nichts geändert.", "The confirmation does not fit", "GateControl confirmed something else than this computer asked for. Nothing was changed.", "pair"},
	"pair_failed":   {"GateControl konnte keinen Code ausstellen", "Versuche es noch einmal. Der Grund steht in den Angaben.", "GateControl could not issue a code", "Try again. The reason is in the details.", "pair"},
	"forbidden":     {"Das Konto in GateControl darf das nicht", "Bestätigen kann nur ein Administrator, dessen Konto eingeschaltet ist.", "The account in GateControl may not do this", "Only an administrator whose account is switched on can confirm.", "pair"},
	// this computer
	"name_invalid":       {"Dieser Name geht nicht", "Nimm 1 bis 60 Zeichen: Buchstaben, Ziffern, Leerzeichen und . _ - + & # @ / : , ( ) ’", "This name does not work", "Use 1 to 60 characters: letters, digits, blanks and . _ - + & # @ / : , ( ) ’", "name"},
	"account_invalid":    {"Dieses Konto geht nicht", "Wähle eines der angezeigten Konten. root und Konten des Systems gehen nie.", "This account does not work", "Choose one of the accounts shown. root and accounts of the system are never possible.", "name"},
	"account_failed":     {"Das Konto ließ sich nicht anlegen", "Wähle ein vorhandenes Konto oder versuche es noch einmal.", "The account could not be created", "Choose an existing account or try again.", "again"},
	"system_too_old":     {"Dieses System ist zu alt", "Nötig ist mindestens Debian 12, Ubuntu 22.04, Raspberry Pi OS 12 oder Fedora 41.", "This system is too old", "It takes at least Debian 12, Ubuntu 22.04, Raspberry Pi OS 12 or Fedora 41.", ""},
	"no_package_manager": {"Es fehlen Programme", "Installiere nftables, openssh-server und tmux von Hand und versuche es dann noch einmal.", "Programs are missing", "Install nftables, openssh-server and tmux by hand and try again.", "again"},
	"no_wireguard":       {"Dieses System kann noch kein WireGuard", "Nach einem Update hilft oft ein Neustart. In einem Container muss es der Hauptrechner bereitstellen.", "This system has no WireGuard yet", "After an update a restart often helps. In a container the host has to provide it.", "again"},
	"install_failed":     {"Fehlende Programme ließen sich nicht installieren", "Meist ist die Paketquelle gerade nicht erreichbar. Der Code gilt noch, versuche es gleich noch einmal.", "Missing programs could not be installed", "Mostly the package source cannot be reached right now. The code is still good, try again in a moment.", "again"},
	"ssh_passwords":      {"SSH bleibt aus", "Seine Einstellungen unter /etc/ssh lassen Anmeldungen mit Passwort zu. Stelle dort „PasswordAuthentication no“ ein. Der Code gilt noch.", "SSH stays off", "Its settings below /etc/ssh allow signing in with a password. Set “PasswordAuthentication no” there. The code is still good.", "again"},
	"ssh_unclear":        {"SSH bleibt aus", "Ob seine Einstellungen Passwörter zulassen, ließ sich nicht prüfen. Der Grund steht in den Angaben. Der Code gilt noch.", "SSH stays off", "Whether its settings allow passwords could not be checked. The reason is in the details. The code is still good.", "again"},
	"ssh_locked":         {"SSH ist auf diesem Rechner gesperrt", "Ein Administrator hat den Dienst gesperrt (systemctl mask). Hebe das auf, wenn du den Terminalzugang möchtest: sudo systemctl unmask ssh sshd. Der Code gilt noch.", "SSH is locked on this computer", "An administrator locked the service (systemctl mask). Take that away if you want terminal access: sudo systemctl unmask ssh sshd. The code is still good.", "again"},
	"ssh_start":          {"SSH startet nicht", "Der Grund steht in den Angaben. Der Code gilt noch.", "SSH does not start", "The reason is in the details. The code is still good.", "again"},
	"connected_already":  {"Dieser Rechner ist schon verbunden", "Melde ihn erst ab: sudo gatecontrol-agent unenroll", "This computer is connected already", "Sign it off first: sudo gatecontrol-agent unenroll", ""},
	// after the code
	"other_server":   {"Dieser Rechner wurde inzwischen anders verbunden", "Jemand hat ihn von Hand an ein anderes GateControl angemeldet oder abgemeldet. Hier wird nichts mehr freigegeben.", "This computer was connected elsewhere in the meantime", "Somebody signed it in to another GateControl by hand, or off. Nothing is shared here any more.", ""},
	"no_share_right": {"Dir fehlt eine Berechtigung", "Du darfst keine eigenen Geräte freigeben. Ein Administrator kann das in GateControl erlauben. Danach geht es hier weiter.", "You lack a permission", "You may not share own devices. An administrator can allow it in GateControl. Then this goes on here.", "again"},
	"http_404":       {"In GateControl fehlt der Fernzugriff", "Installiere dort die Erweiterung „Fernzugriff“ und versuche es dann noch einmal.", "Remote access is missing in GateControl", "Install the extension “Remote access” there and try again.", "again"},
	"not_running":    {"Der Fernzugriff läuft in GateControl gerade nicht", "Schalte dort die Erweiterung „Fernzugriff“ ein und versuche es dann noch einmal.", "Remote access is not running in GateControl", "Switch the extension “Remote access” on there and try again.", "again"},
	"http_401":       {"GateControl hat den Zugang dieses Rechners gesperrt", "Melde ihn ab (sudo gatecontrol-agent unenroll) und beginne mit einem neuen Code.", "GateControl has locked the access of this computer", "Sign it off (sudo gatecontrol-agent unenroll) and start with a new code.", ""},
	"vpn":            {"Meist blockt eine Firewall", "Im Netz dieses Rechners oder bei GateControl ist der VPN-Port zu. Er steht in GateControl unter Einstellungen, VPN & Netzwerk.", "Mostly a firewall blocks", "The VPN port is closed in the network of this computer or at GateControl. It is shown in GateControl under Settings, VPN & Network.", "again"},
	"vpn_dns":        {"Die Adresse für das VPN lässt sich nicht finden", "Prüfe in GateControl unter Einstellungen, VPN & Netzwerk die Adresse und die Internetverbindung dieses Rechners.", "The address for the VPN cannot be found", "Check the address in GateControl under Settings, VPN & Network, and the internet connection of this computer.", "again"},
	"register":       {"GateControl hat den Rechner noch nicht aufgenommen", "Er versucht es von selbst weiter. Der Grund steht in den Angaben.", "GateControl has not taken the computer in yet", "It keeps trying by itself. The reason is in the details.", "again"},
	"share_failed":   {"Der Terminalzugang fehlt noch", "Der Rechner ist angemeldet. Der Grund steht in den Angaben.", "Terminal access is missing", "The computer is signed in. The reason is in the details.", "again"},
	"failed":         {"Das hat nicht geklappt", "Der Grund steht in den Angaben.", "This did not work", "The reason is in the details.", "again"},
}

func (h *Helper) problem(code string) *Problem {
	t, ok := problems[code]
	if !ok {
		t = problems["failed"]
	}
	p := &Problem{Code: code, Title: t[2], Text: t[3], Step: t[4]}
	if h.Lang == "de" {
		p.Title, p.Text = t[0], t[1]
	}
	return p
}

func (h *Helper) t(de, en string) string {
	if h.Lang == "de" {
		return de
	}
	return en
}
