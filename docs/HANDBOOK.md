<!-- version: 1.0.0 -->
# gatecontrol-agent – Handbook

The agent makes a Linux computer – with or without a desktop – reachable in GateControl's plugin **Remote access**:
SSH in GateControl's terminal (with tmux) and, when there is one, the desktop over RDP or VNC.

## 0. All in one line

Paste this line on the computer, with the address of your GateControl:

```
wget -qO- https://gate.example.org/agent.sh | sh
```

It installs what is missing and shows a code and a QR code. Confirm it in GateControl, done. On a computer that is connected already it
updates the agent; the sign-in and the shares stay.

Rather with a code from GateControl? The dialog **Remote access › Add device › “Linux device with
agent”** shows it with the code:

```
wget -qO- https://gate.example.org/agent.sh | GC_CODE=7F3A-91C2-0B5D-E448 sh -s --
```

It installs what is missing, redeems the code and shares SSH for the account `gcwartung` (no password, no sudo). The script
comes from your own GateControl and names the checksum of the agent itself; an exchanged package is refused. The
sections below describe the same steps one by one.

### Update

```
sudo gatecontrol-agent update
```

It downloads the newest version, checks its signature, installs it with apt, pacman or dnf and waits until the agent runs again.
`gatecontrol-agent update --check` only looks. Agents without this command are updated with the line above.

* **The connection breaks off?** The update goes on, also when you are signed in through remote access. Run the command again to see how
  far it is.
* **The new version does not start**, or does not reach GateControl although the old one did: the computer returns to the one before by
  itself.
* **No internet, no space, a wrong signature:** nothing is changed, and the command names the reason. When another program is installing
  something, the update waits up to five minutes.
**From GateControl:** **Remote access › Devices** shows the version and, when there is a new one, the button “Update”. “Update automatically”
can be switched on there as well (off by default): between 3 and 5 at night by the clock of this computer, new versions only after 3 days,
never during a session. A version that did not run here is not tried again at night. GateControl only tells the computer to look. Where the
update comes from and what it is, the computer decides itself.
If you do not want that on this computer: `sudo gatecontrol-agent update --remote off`. The command `update` still works here.

* **More** is in the journal: `sudo journalctl -u gatecontrol-agent-update`.

## 1. Install

The line of section 0 is the easiest way.

<details>
<summary>By hand</summary>

The packages are on the **[Releases](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases)** page (every version, with `SHA256SUMS`).
These commands always fetch the newest version:

| System | Command |
|---|---|
| Debian, Ubuntu, Raspberry Pi OS | `curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_amd64.deb && sudo apt install ./gatecontrol-agent_amd64.deb` (instead of `amd64`: `arm64` or `armhf`, see `dpkg --print-architecture`) |
| CachyOS, Arch | `curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.pkg.tar.zst && sudo pacman -U gatecontrol-agent_x86_64.pkg.tar.zst` (ARM: `aarch64`) or from the AUR (`paru -S gatecontrol-agent`, once published; every release carries the `PKGBUILD`) |
| Fedora, openSUSE (no promise) | `curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.rpm && sudo dnf install ./gatecontrol-agent_x86_64.rpm` (ARM: `aarch64`) |

A specific version: take the file with the version number from the releases page, e.g.
`gatecontrol-agent_1.0.0-1_arm64.deb`. Installed version: `gatecontrol-agent --version`.
Releases are made automatically on every merge to `main` ([RELEASE.md](RELEASE.md)).

</details>

The package creates the account `gatecontrol`, the directories `/etc/gatecontrol-agent` and
`/var/lib/gatecontrol-agent`, the service `gatecontrol-agent.service` (it starts after the set-up) and the small
root helper `gatecontrol-agent-ssh.path` (writes the SSH line, see section 3). It does not bring an SSH server. The set-up page installs
one when it is needed, with keys only. For `share ssh` by hand you need `openssh-server` (Arch: `openssh`).

**Update from 1.2.0 or older:** those versions brought `openssh-server` along. So that `apt autoremove` or `dnf autoremove` does not remove
it, the agent notes an SSH server that is there once as wanted after the update (`gatecontrol-agent-keep-ssh.service`, mostly after one or
two minutes; it installs and starts nothing). Run `autoremove` only afterwards. To look: `journalctl -u gatecontrol-agent-keep-ssh`. By hand:
`sudo apt-mark manual openssh-server` or `sudo dnf mark user openssh-server`. If you do not need it, remove it yourself.

## 2. Set up

### In the browser

On a computer with a screen you need no console: open **“Set up GateControl”** in the menu and enter the password of an administrator.
The browser opens the set-up page. (No such entry: the program `pkexec` is missing. Then `sudo gatecontrol-agent setup` prints the
address for the browser.)

1. **This computer:** name, account for the terminal (your own or a new one, `gcwartung`, without administrator rights; never root),
   “Sessions keep running” (tmux) and, when there is a desktop server, “Share the desktop”.
2. **Confirm:** enter the address you open GateControl with in the browser. Then the page shows a code and a QR code. Scan it with the
   phone, sign in to GateControl, type the code in and confirm. Name, account and desktop are shown there. The QR code only opens the
   page, you always type the code yourself. It is valid for 10 minutes; administrators can confirm. Or choose “Type a code in” and use
   the setup code from **Remote access › Add device › “Linux device with agent”**. When your GateControl does not know confirming yet, the
   page shows only that field.
3. **Check:** the page installs what is missing, redeems the code and waits for the VPN. When it gets stuck it says why. “Copy
   details” takes the particulars along, without code and keys.
4. **Done:** go on in GateControl. Whether permitted people connect without a code was your choice there when you created the code.

The page never opens by itself. It can be reached only on this computer (`127.0.0.1`, another port every time), only by the account that
opened it and only in one browser. It closes afterwards, at the latest after 30 minutes or with a restart. When it is cut off after the code was redeemed (a restart, a power failure), just
open it once more: it goes on there, without a new code. It does not change the service. Where SSH was off it goes on with keys only; when its settings allow passwords it stays off. When the code is refused SSH is
off again.

Good to know:

* The link belongs to your account, not to the browser. Programs that run under **your** account could use it before you. When the
  browser says “This page is closed” and it was not your window, connect nothing and start anew. The other window is closed then.
* Somebody who signs in directly as root is sometimes not known to the agent. Then the link works for every account of the computer; the
  console and the page say so. Give it to nobody.
* SSH that runs or starts with the computer keeps its settings. When it is switched on but stopped, it is only started if it takes no
  passwords. When an administrator locked it (`systemctl mask`), it stays locked.

### Without a screen: confirm with the phone

```
sudo gatecontrol-agent setup gate.example.org
```

The console shows the code and a QR code. Confirm with the phone as above, then the computer sets up the rest. Without options it takes
its host name and the account that called `sudo`, else `gcwartung`. Options: `--user ACCOUNT`, `--name NAME`, `--no-tmux`, `--desktop`.
Key 3 takes a setup code. Ctrl+C stops; as long as nothing is confirmed nothing was changed.

**Key 2** (or `--lan`) opens the set-up page in the home network, for the phone or another PC. The console tells the address and the PIN.
The rules are stricter there, for somebody in the home network could read along:

* Only when you ask for it, only at the private address of the computer (port 8765), only for devices in the same network, at most 30
  minutes.
* One PIN, one browser. After 5 wrong PINs the page is closed.
* The address of GateControl is fixed, and a setup code cannot be typed in there.
* Only your confirmation in GateControl connects the computer. Compare code, name and account there with the **console**.
* When you close the console the page closes.
* Never on computers with a public address, never on rented ones and never when the internet connection goes through a VPN. The console
  says why. Then confirm with the code in the console.

### In the console, with a setup code

1. In the portal under **My devices › Add device** create a code (or get one from an administrator). It is valid
   for 10 minutes and only once.
2. On the Linux computer: `sudo gatecontrol-agent enroll https://gate.example.org 7F3A-91C2-0B5D-E448`

Options: `--name <device name>` (default: host name), `--wg wg-quick` (when netlink is not possible, e.g. in a
container; needs `wireguard-tools`), `--interface <name>` (default `wg-gc`). The agent routes **only GateControl's
VPN network** – no default route, no DNS.

Running `enroll` again starts anew: code only, confirmation at the device, nothing shared, no account released. Then run `share …` and `ssh allow …` once more.

## 3. Share SSH

`sudo gatecontrol-agent share ssh --as alice --tmux` — the agent adds GateControl's public key to
`~alice/.ssh/authorized_keys`, valid only from the server, without forwarding and without `~/.ssh/rc`:
`from="10.8.0.1",no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc ssh-ed25519 … gatecontrol-agent:<device>`.
The key is the **GateControl key** of the server's settings (when an administrator switched on “Also use in remote
access”) or a **device key** for this computer only; the private half always stays on the server. Own lines stay
as they are; symbolic links and files of other accounts are refused. `share ssh --as` releases the account at the
same time (below). `--install-tmux` installs tmux when missing. `root` can never be shared. `share ssh off` takes
the share and the key back. The host key is reported at sign-up and pinned by GateControl, so the first connection
is checked already.

**Maintenance with the GateControl key, switch in Remote access.** An administrator can switch SSH on in Remote
access as well (device › “Maintenance with the GateControl key”, with a choice of account) – but **only for accounts
released at this computer**:

```
sudo gatecontrol-agent ssh account create wartung     # optional: a maintenance account of its own
sudo gatecontrol-agent ssh allow wartung              # release it (list: gatecontrol-agent ssh accounts)
sudo gatecontrol-agent ssh disallow wartung           # take it back: the line goes at once
```

`ssh account create [<account>]` (default `gcwartung`) makes an account without a password and **without sudo**
(sign-in by key only); `--sudo` gives it sudo without a password – whoever signs in is root then. The list lives in
`/etc/gatecontrol-agent/ssh-accounts` (only root writes it). The **last change wins**: `share ssh …` here counts
until somebody changes the switch in Remote access, and the other way round. When GateControl changes its key, the
heartbeat brings both keys and the agent adds them by itself (two lines, same comment), after the change only the
new one. The heartbeat reports the fingerprint added, the released accounts and, as before, the host key. Switching
off (in Remote access, here, by changing the account or `unenroll`) removes the line. Code or confirmation at the
device still apply.

How it is written: the service runs without root and without access to `/home` on purpose; it only writes a wish
(`/var/lib/gatecontrol-agent/ssh.want`, JSON). The root helper `gatecontrol-agent-ssh.service` (started by
`gatecontrol-agent-ssh.path`, no network) never reads it as shell code, checks everything again (only `ssh-ed25519`,
at most two keys, sender in the VPN, account on the list, never root) and writes the result to `ssh.status`; anything
invalid switches the line off. Log: `journalctl -u gatecontrol-agent-ssh`.

## 4. Share the desktop

`sudo gatecontrol-agent share desktop` — detected are **KRdp** (KDE Plasma), **GNOME Remote Desktop**, **wayvnc**
(Raspberry Pi OS with labwc), **xrdp** (a session of its own, no mirror) and **x11vnc**; `--kind` / `--port`
override it. Switch the desktop server on in the desktop's settings. The helper types the desktop server's
credentials in the session; GateControl stores none.

## 5. Codes and confirmation

* Default **code only**: `sudo gatecontrol-agent code` shows the code (9 digits, 10 minutes, once). After each session
  and when it runs out, the agent fetches a new one.
* `sudo gatecontrol-agent share open` allows “No code for permitted people” (unless an administrator locked it);
  `share code` switches back.
* **Confirmation at the device (default `ask`):** the code alone does not connect. Each request waits 30 seconds:
  `sudo gatecontrol-agent requests` shows it (so do `status` and the journal), `sudo gatecontrol-agent allow <id>` allows
  (`--view` view only), `sudo gatecontrol-agent deny <id>` declines.
* **Only for devices without a screen and nobody at them:** `sudo gatecontrol-agent confirm code` – the code is then
  enough, whoever has it connects without being asked (the CLI warns). Back with `sudo gatecontrol-agent confirm ask`.

## 6. State

`sudo gatecontrol-agent status` (`--json` for scripts); the log is in the journal (`journalctl -u gatecontrol-agent`),
never with tokens, keys or codes.

## 7. Firewall

An nftables table `inet gatecontrol` of its own, only for packets coming in on `wg-gc` and only for ports 22, 3389,
5900 (and an own desktop port): SSH only from the GateControl server while shared, the desktop port only during a
session for exactly one address (≤ 8 h), everything else on those ports from the VPN is dropped. With **ufw** or
**firewalld** allow incoming on `wg-gc` there (`sudo ufw allow in on wg-gc`).

## 8. Sign off

`sudo gatecontrol-agent unenroll` signs off at the plugin and removes interface, firewall table, GateControl's SSH
lines from every released account and all files (the list of released accounts too). Also lock the device under **My devices** so its token becomes invalid.

## 9. Errors

Exit codes:

## 10. Claude Code

If Claude Code runs on this computer, it can look things up in GateControl when you allow it. Switch the access on in
GateControl at the computer, under **Settings › MCP access**. Then run this command with exactly the account you gave there:

```
claude mcp add --scope user gatecontrol -- gatecontrol-agent mcp
```

Restart Claude Code after that. Claude Code starts `gatecontrol-agent mcp` itself, you do not need it by hand.

- There is no key anywhere. The service gets one for this account, keeps it in memory and does not give it to Claude Code.
- The agent does not accept `root` and accounts of services. Accounts from a directory (LDAP, sssd) and of systemd-homed do not
  work yet either, only local ones.
- It works only through the VPN and only with the right certificate of your GateControl.
- The service has a socket of its own for it, `/run/gatecontrol-agent/claude.sock`. Every account may open it, the kernel says
  which one it is. The socket for codes and shares stays with root and the group `gatecontrol`.

Every program in your account can use this way as well. That includes a container into which you mount `/run` or the socket and
which runs under the number of your account: to the agent it is you. Mount either only if you want that. You can switch it off or stop it in GateControl at any time.
