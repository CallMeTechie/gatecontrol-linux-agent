package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPairStart(t *testing.T) {
	status, body := 201, ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status == 302 {
			w.Header().Set("Location", "/login")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer s.Close()
	c := New(s.URL, "", "")
	const good = `{"ok":true,"pairingId":"i","pollSecret":"s","code":"K7QM-4RXD","interval":3,"link":"https://evil.example.net/\u009b31m"}`
	for _, x := range []struct {
		status int
		body   string
		old    bool
	}{{201, good, false}, {302, "", true}, {401, `{"ok":false,"error":"Unauthorized"}`, true}, {404, "<html>", true}, {200, "<html>", true}, {201, `{"ok":true}`, true},
		{201, strings.Replace(good, "K7QM-4RXD", `\u001b[2J`, 1), true}, {429, `{"ok":false,"error":"rate_limited"}`, false}, {503, `{"ok":false,"error":"busy"}`, false}} {
		status, body = x.status, x.body
		p, err := c.PairStart(context.Background(), PairRequest{Name: "x"})
		if errors.Is(err, ErrNoPairing) != x.old {
			t.Errorf("%d %s: %v", x.status, x.body, err)
		}
		if err == nil && p.Link != s.URL+"/login?returnTo=%2Frechner-verbinden" {
			t.Errorf("a link to somebody else: %q", p.Link)
		}
	}
	status, body = 500, `{"ok":false,"code":"\u001b[31mX","error":"\u001b]0;T\u0007 one\n==> two`+strings.Repeat("x", 1000)+`"}`
	_, err := c.PairStart(context.Background(), PairRequest{Name: "x"})
	if err == nil || strings.Contains(err.Error(), "\n") || len(err.Error()) > 400 || !strings.HasPrefix(err.Error(), "http_500") {
		t.Errorf("%q", err)
	}
}

func TestOwnLink(t *testing.T) {
	const server = "https://gate.example.com:8443"
	for link, want := range map[string]bool{
		"https://gate.example.com:8443/login?returnTo=%2Frechner-verbinden": true, "https://GATE.example.com:8443/x": true,
		"https://gate.example.com/x": false, "http://gate.example.com:8443/x": false, "https://evil.example.net/x": false, "https://gate.example.com:8443@evil.example.net/": false,
		"https://a@gate.example.com:8443/": false, "https://gate.example.com:8443/\u202ex": false, "https://gate.example.com:8443/\x1b[2J": false, "https://gate.example.com:8443/a b": false,
		"javascript:alert(1)": false, "": false, "https://gate.example.com:8443/" + strings.Repeat("a", 200): false,
	} {
		if got := ownLink(link, server); got != want {
			t.Errorf("%q: %v", link, got)
		}
	}
}
