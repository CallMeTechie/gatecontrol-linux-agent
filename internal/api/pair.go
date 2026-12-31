package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// "Rechner verbinden" of GateControl (docs/feature-linux-pairing.md there): this computer shows a code, an administrator types it
// in and confirms, and the computer gets one setup code and exactly what was confirmed.

// PairRequest is what the person confirms.
type PairRequest struct {
	Name       string `json:"name"`
	Account    string `json:"account"`
	Tmux       bool   `json:"tmux"`
	Desktop    bool   `json:"desktop"`
	System     string `json:"system,omitempty"`
	NewAccount bool   `json:"newAccount"`
	Admin      bool   `json:"admin"`
}

// Pairing that waits.
type Pairing struct {
	ID       string `json:"pairingId"`
	Secret   string `json:"pollSecret"`
	Code     string `json:"code"`
	Interval int    `json:"interval"` // seconds between two questions
	Link     string `json:"link"`     // the page to type the code in; nothing of the request is in it
}

// PairAnswer to a question.
type PairAnswer struct {
	Status   string `json:"status"` // pending | declined | approved
	Interval int    `json:"interval"`
	Code     string `json:"code"` // a setup code, only once
	Order    struct {
		Name    string `json:"name"`
		Account string `json:"account"`
		Tmux    bool   `json:"tmux"`
		Desktop bool   `json:"desktop"`
	} `json:"order"`
}

// ErrNoPairing: this GateControl does not know it yet. The way with a setup code goes on working.
var ErrNoPairing = errors.New("api: no pairing here")

const pairPath = "/api/v1/client/linux-pair/"

// PairStart asks for a code.
func (c *Client) PairStart(ctx context.Context, r PairRequest) (*Pairing, error) {
	var p Pairing
	err := c.Do(ctx, http.MethodPost, pairPath+"start", r, &p)
	var e *Error
	switch {
	case errors.As(err, &e):
		// (an older one asks for a sign-in, or has no such address)
		switch e.Status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
			return nil, ErrNoPairing
		}
		if e.Status >= 300 && e.Status < 400 { // sends strangers to its sign-in
			return nil, ErrNoPairing
		}
		return nil, err
	case errors.Is(err, errUnexpected), err == nil && (p.ID == "" || p.Secret == "" || !pairCode(p.Code)):
		return nil, ErrNoPairing
	case err != nil:
		return nil, err
	}
	if !ownLink(p.Link, c.Server) {
		p.Link = c.Server + "/login?returnTo=%2Frechner-verbinden"
	}
	return &p, nil
}

// ownLink: a plain address of this very server and nothing else.
func ownLink(link, server string) bool {
	if len(link) > 200 || strings.ContainsFunc(link, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return false
	}
	u, err := url.Parse(link)
	s, err2 := url.Parse(server)
	return err == nil && err2 == nil && u.Scheme == "https" && u.User == nil && u.Host != "" && strings.EqualFold(u.Host, s.Host)
}

func pairCode(s string) bool {
	return len(s) == 9 && s[4] == '-' && strings.Trim(s, "ABCDEFGHJKLMNPQRSTUVWXYZ23456789-") == ""
}

// PairPoll asks how it stands.
func (c *Client) PairPoll(ctx context.Context, p *Pairing) (*PairAnswer, error) {
	var a PairAnswer
	err := c.Do(ctx, http.MethodPost, pairPath+"poll", map[string]string{"pairingId": p.ID, "pollSecret": p.Secret}, &a)
	return &a, err
}

// Pause between two questions.
func Pause(seconds int) time.Duration { return time.Duration(min(max(seconds, 2), 30)) * time.Second }
