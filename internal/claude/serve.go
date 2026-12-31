package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

const (
	maxConns   = 32
	maxPerUser = 8
	maxRefused = 4 // at once, who is told that their account cannot be used
	quiet      = 10 * time.Minute
)

// hello is the first line of a connection; more operations may come beside „mcp“.
type hello struct {
	Op   string `json:"op"`
	Lang string `json:"lang,omitempty"`
}

type welcome struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"` // for the person
}

// Server of the socket.
type Server struct {
	Hub *Hub
	Log *slog.Logger

	who accounts
	uid func(*net.UnixConn) (int, error)

	mu    sync.Mutex
	conns map[int]int
	total int
	told  map[string]*visits // per account, for the log

	refused chan struct{}
}

type visits struct {
	n    int
	next time.Time
}

// Serve accepts connections until ctx ends. The socket is open to every account: who is there is asked of the kernel.
func (s *Server) Serve(ctx context.Context, path string) error {
	if s.who == (accounts{}) {
		s.who = hostAccounts
	}
	if s.uid == nil {
		s.uid = peerUID
	}
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o666); err != nil { //nolint:gosec // every account may ask; SO_PEERCRED says which one it is
		_ = l.Close()
		return err
	}
	go func() { <-ctx.Done(); _ = l.Close() }()
	return s.accept(ctx, l)
}

func (s *Server) accept(ctx context.Context, l net.Listener) error {
	s.conns, s.told, s.refused = map[int]int{}, map[string]*visits{}, make(chan struct{}, maxRefused)
	var wg sync.WaitGroup
	defer wg.Wait()
	wait := time.Duration(0)
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			// such as no free file numbers: it passes
			if wait == 0 {
				s.Log.Warn("socket for claude code: cannot accept, trying again", "err", err)
			}
			wait = min(max(2*wait, 50*time.Millisecond), 2*time.Second)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
			continue
		}
		wait = 0
		wg.Add(1)
		go func() { defer wg.Done(); s.conn(ctx, c.(*net.UnixConn)) }()
	}
}

func (s *Server) enter(uid int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= maxConns || s.conns[uid] >= maxPerUser {
		return false
	}
	s.total++
	s.conns[uid]++
	return true
}

func (s *Server) leave(uid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if s.conns[uid]--; s.conns[uid] == 0 {
		delete(s.conns, uid)
	}
}

func (s *Server) conn(ctx context.Context, c *net.UnixConn) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer func() { _ = c.Close() }()
	go func() { <-ctx.Done(); _ = c.Close() }()
	defer func() { caught(s.Log, recover()) }()

	uid, err := s.uid(c)
	if err != nil {
		return
	}
	// the account first: whoever cannot come in takes no place from those who can
	account, no := s.who.name(uid)
	patience := 10 * time.Second
	if no != nil {
		select {
		case s.refused <- struct{}{}:
			defer func() { <-s.refused }()
		default:
			return
		}
		patience = 2 * time.Second
	} else {
		if !s.enter(uid) {
			return
		}
		defer s.leave(uid)
	}

	_ = c.SetReadDeadline(time.Now().Add(patience))
	in := bufio.NewReaderSize(c, 64<<10)
	line, err := readLine(in, 4<<10)
	var h hello
	if err != nil || json.Unmarshal(line, &h) != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	w := &patient{c}
	answer := func(v welcome) { _ = json.NewEncoder(w).Encode(v) }
	if h.Op != "mcp" {
		answer(welcome{Error: "unknown operation"})
		return
	}
	if no != nil {
		reason := "account"
		if errors.Is(no, errUnknown) {
			reason = "unknown_account"
		}
		answer(welcome{Error: textOf(reason, h.Lang)})
		return
	}
	answer(welcome{OK: true})
	s.note(account)
	newRelay(s.Hub, account, h.Lang, w, s.Log).run(ctx, in)
}

// note a connection in the log, but no more than one line per account in a while: anybody can connect as often as they like.
func (s *Server) note(account string) {
	s.mu.Lock()
	v := s.told[account]
	if v == nil {
		v = &visits{}
		s.told[account] = v
	}
	v.n++
	n, now := v.n, time.Now()
	say := !now.Before(v.next)
	if say {
		v.n, v.next = 0, now.Add(quiet)
	}
	s.mu.Unlock()
	if say {
		s.Log.Info("claude code connected", "account", account, "connections", n)
	}
}

// patient: whoever does not read what they asked for is let go.
type patient struct{ c *net.UnixConn }

func (p *patient) Write(b []byte) (int, error) {
	_ = p.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	n, err := p.c.Write(b)
	if err != nil {
		_ = p.c.Close()
	}
	return n, err
}

func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	uid := -1
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, e := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if e != nil {
			cerr = e
			return
		}
		uid = int(cred.Uid)
	}); err != nil {
		return -1, err
	}
	return uid, cerr
}

// ErrNoService: nothing answers at the socket.
var ErrNoService = errors.New("no service")

// Refused by the service; the text is for the person.
type Refused struct{ Text string }

func (e *Refused) Error() string { return e.Text }

// Pipe is `gatecontrol-agent mcp`: the lines of Claude Code to the service and back, until one of them stops. It knows
// neither a key nor what the lines mean.
func Pipe(ctx context.Context, path, lang string, in io.Reader, out io.Writer) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return ErrNoService
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if err := json.NewEncoder(c).Encode(hello{Op: "mcp", Lang: lang}); err != nil {
		return ErrNoService
	}
	back := bufio.NewReaderSize(c, 64<<10)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := readLine(back, 64<<10)
	var w welcome
	if err != nil || json.Unmarshal(line, &w) != nil {
		return ErrNoService
	}
	_ = c.SetReadDeadline(time.Time{})
	if !w.OK {
		return &Refused{Text: w.Error}
	}
	ended := make(chan struct{})
	go func() {
		_, _ = io.Copy(c, in)
		close(ended) // Claude Code closed its side: nobody wants an answer any more
		_ = c.Close()
	}()
	_, _ = io.Copy(out, back)
	select {
	case <-ended:
		return nil
	default:
	}
	if ctx.Err() != nil {
		return nil
	}
	return ErrNoService
}
