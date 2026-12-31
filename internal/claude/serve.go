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
}

// Serve accepts connections until ctx ends. The socket is open to every account: who is there is asked of the kernel.
func (s *Server) Serve(ctx context.Context, path string) error {
	if s.who == (accounts{}) {
		s.who = hostAccounts
	}
	if s.uid == nil {
		s.uid = peerUID
	}
	s.conns = map[int]int{}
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
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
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

	uid, err := s.uid(c)
	if err != nil || !s.enter(uid) {
		return
	}
	defer s.leave(uid)

	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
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
	account, err := s.who.name(uid)
	if err != nil {
		answer(welcome{Error: textOf("account", h.Lang)})
		return
	}
	answer(welcome{OK: true})
	s.Log.Info("claude code connected", "account", account)
	newRelay(s.Hub, account, h.Lang, w).run(ctx, in)
	s.Log.Info("claude code gone", "account", account)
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
