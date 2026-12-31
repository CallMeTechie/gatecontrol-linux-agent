// Package setup is the page that connects this computer in the browser (sudo gatecontrol-agent setup, or the menu entry).
//
// Two processes, both only for this one run, neither starts with the computer:
//
//	Helper  root. Knows a few things it can do: look at the computer, ask an address whether it is GateControl, show a code that
//	        is confirmed there, connect (name, one of the offered accounts, tmux, desktop, address, code) and report how far
//	        it is. It checks everything itself and believes nothing the page says.
//	Web     an account without any rights that exists only while it runs (DynamicUser). Serves the page on 127.0.0.1 with a
//	        port of the kernel's choice and passes the questions on, over its standard input and output.
//
// Only when a person at the computer asks for it (setup --lan, key 2 in the console) the page listens on one private address
// instead. There somebody may read along and change what is sent, for it is http. So nothing on it is worth stealing: no setup
// code goes over it, the address of GateControl is fixed, and nothing happens before the code of this computer was confirmed in
// GateControl, where name, account and desktop are shown. The code stands in the console too.
//
// The page opens with a key that works once, only for the account that started it, and closes when the computer is connected,
// at the latest after half an hour. The code never appears in a log, a file or a list of processes.
package setup

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
)

// Lifetime of the page.
const Lifetime = 30 * time.Minute

const maxLine = 64 << 10

// Operations of the helper.
const (
	OpInfo    = "info"
	OpProbe   = "probe"
	OpName    = "name"
	OpPair    = "pair"
	OpConnect = "connect"
	OpPIN     = "pin"
	OpState   = "state"
	OpAgain   = "again"
	OpSeen    = "seen" // the browser has the end of the story
)

// message is one line between the two processes.
type message struct {
	// from the web part: a question …
	ID   int64           `json:"id,omitempty"`
	Op   string          `json:"op,omitempty"`
	Args json.RawMessage `json:"args,omitempty"`
	// … or its port
	Port int `json:"port,omitempty"`
	// from the helper: the answer to ID …
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
	// … or a new key for the browser
	Open *open `json:"open,omitempty"`
}

// open allows one browser in. The web part knows the key only as its SHA-256.
type open struct {
	KeySum string `json:"keySum"`
	UID    int    `json:"uid"` // the account whose browser it is; -1: not known
	Lang   string `json:"lang"`
}

type wire struct {
	mu sync.Mutex
	w  io.Writer
	r  *bufio.Scanner
}

func newWire(r io.Reader, w io.Writer) *wire {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 4096), maxLine)
	return &wire{w: w, r: s}
}

func (w *wire) send(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) >= maxLine {
		return errors.New("message too long")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.w.Write(append(b, '\n'))
	return err
}

func (w *wire) receive() (message, error) {
	var m message
	if !w.r.Scan() {
		if err := w.r.Err(); err != nil {
			return m, err
		}
		return m, io.EOF
	}
	return m, json.Unmarshal(w.r.Bytes(), &m)
}

// ── what the page shows ──

// Account the page offers.
type Account struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`  // own | other | new
	Admin bool   `json:"admin"` // administrator rights
}

// Info of the computer.
type Info struct {
	Name     string    `json:"name"`
	Accounts []Account `json:"accounts"`
	Desktop  string    `json:"desktop"` // the desktop server found, "" none
	Until    time.Time `json:"until"`
	// AnyAccount: nobody knows who called, so the page cannot be kept to one account of this computer
	AnyAccount bool `json:"anyAccount"`
	// Server is fixed, LAN: the page is open in the network, a setup code cannot be typed in there
	Server string `json:"server,omitempty"`
	LAN    bool   `json:"lan,omitempty"`
}

// Probe asks an address whether it is GateControl.
type Probe struct {
	Server string `json:"server"`
}

// Problem in words, and where the page goes to solve it.
type Problem struct {
	Code  string `json:"code"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Step  string `json:"step,omitempty"` // name | server | code | pair | again | ""
}

// Order is what the person chose.
type Order struct {
	Name    string `json:"name"`
	Account string `json:"account"`
	Tmux    bool   `json:"tmux"`
	Desktop bool   `json:"desktop"`
	Server  string `json:"server"`
	Code    string `json:"code"`
}

// Phases of State.
const (
	PhaseIdle    = "idle"
	PhaseWaiting = "waiting" // for the confirmation in GateControl
	PhaseWorking = "working"
	PhaseFailed  = "failed"
	PhaseDone    = "done"
)

// Step of the list.
type Step struct {
	ID    string `json:"id"`
	State string `json:"state"` // "" | run | ok | bad
	Title string `json:"title"`
	Text  string `json:"text,omitempty"`
}

// State of the connection.
type State struct {
	Phase    string   `json:"phase"`
	Steps    []Step   `json:"steps,omitempty"`
	Problem  *Problem `json:"problem,omitempty"`
	SignedIn bool     `json:"signedIn"` // the code is used, the computer stays signed in
	Details  string   `json:"details,omitempty"`
	Result   *Result  `json:"result,omitempty"`
	// Pairing to confirm (PhaseWaiting; nil until GateControl has answered)
	Pairing *Pairing `json:"pairing,omitempty"`
	Paired  bool     `json:"paired,omitempty"` // by confirmation, not with a code typed in
	// NoPairing: this GateControl knows only the setup code
	NoPairing bool `json:"noPairing,omitempty"`
}

// Pairing shows what is to be confirmed in GateControl.
type Pairing struct {
	Code    string   `json:"code"`
	Link    string   `json:"link"`
	QR      []string `json:"qr,omitempty"`
	Server  string   `json:"server"`
	Name    string   `json:"name"`
	Account string   `json:"account"`
	Tmux    bool     `json:"tmux"`
	Desktop bool     `json:"desktop"`
}

// Result of a computer that is connected.
type Result struct {
	Name    string   `json:"name"`
	Account string   `json:"account"`
	Desktop bool     `json:"desktop"`
	Open    bool     `json:"open"` // permitted people need no code of this computer
	URL     string   `json:"url"`
	Notes   []string `json:"notes,omitempty"`
}
