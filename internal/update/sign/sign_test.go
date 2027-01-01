package sign

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
)

func roots(t *testing.T) *root.TrustedRoot {
	t.Helper()
	r, err := root.NewTrustedRootFromJSON(builtIn)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A real signature of GitHub for a release of another project (sigstore-js 3.1.0): made in the same way as ours, by a workflow
// release.yml on main after a push. Nothing of it may be taken for ours, and every single thing we ask for counts.
func other(t *testing.T) ([]byte, Want) {
	t.Helper()
	b, err := os.ReadFile("testdata/other-project.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	w := Release()
	w.Workflow = "https://github.com/sigstore/sigstore-js/.github/workflows/release.yml@refs/heads/main"
	w.Extensions.BuildSignerURI, w.Extensions.BuildConfigURI = w.Workflow, w.Workflow
	w.Extensions.SourceRepositoryURI = "https://github.com/sigstore/sigstore-js"
	w.Extensions.SourceRepositoryIdentifier, w.Extensions.SourceRepositoryOwnerIdentifier = "495574555", "71096353"
	return b, w
}

func TestRealSignature(t *testing.T) {
	b, w := other(t)
	s, err := check(b, w, roots(t))
	if err != nil {
		t.Fatal("the signature of the other project, asked for as such:", err)
	}
	if s.At.Year() < 2024 || s.At.After(time.Now()) {
		t.Error("signed", s.At)
	}
	if _, err := check(b, Release(), roots(t)); err == nil {
		t.Fatal("the signature of another project counts as ours")
	}
}

func TestEverythingCounts(t *testing.T) {
	for name, change := range map[string]func(*Want){
		"another branch":             func(w *Want) { w.Workflow = strings.Replace(w.Workflow, "heads/main", "heads/feature", 1) },
		"a pull request":             func(w *Want) { w.Workflow = strings.Replace(w.Workflow, "heads/main", "pull/7/merge", 1) },
		"another workflow":           func(w *Want) { w.Workflow = strings.Replace(w.Workflow, "release.yml", "ci.yml", 1) },
		"a workflow called by ours":  func(w *Want) { w.Extensions.BuildSignerURI += "x" },
		"the workflow that called":   func(w *Want) { w.Extensions.BuildConfigURI += "x" },
		"the ref of the source":      func(w *Want) { w.Extensions.SourceRepositoryRef = "refs/heads/feature" },
		"started by hand":            func(w *Want) { w.Extensions.BuildTrigger = "workflow_dispatch" },
		"a machine of somebody else": func(w *Want) { w.Extensions.RunnerEnvironment = "self-hosted" },
		"the same name, new owner":   func(w *Want) { w.Extensions.SourceRepositoryOwnerIdentifier = "1" },
		"the same name, new number":  func(w *Want) { w.Extensions.SourceRepositoryIdentifier = "1" },
		"another repository":         func(w *Want) { w.Extensions.SourceRepositoryURI += "-fork" },
	} {
		b, w := other(t)
		change(&w)
		if _, err := check(b, w, roots(t)); err == nil {
			t.Error(name, "makes no difference")
		}
	}
}

func TestTampered(t *testing.T) {
	b, w := other(t)
	var j map[string]any
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatal(err)
	}
	e := j["dsseEnvelope"].(map[string]any)
	p, _ := base64.StdEncoding.DecodeString(e["payload"].(string))
	e["payload"] = base64.StdEncoding.EncodeToString(bytes.Replace(p, []byte("sigstore@3.1.0"), []byte("sigstore@9.1.0"), 1))
	x, _ := json.Marshal(j)
	if _, err := check(x, w, roots(t)); err == nil {
		t.Error("another content passes")
	}
	_ = json.Unmarshal(b, &j)
	j["verificationMaterial"].(map[string]any)["tlogEntries"] = []any{}
	x, _ = json.Marshal(j)
	if _, err := check(x, w, roots(t)); err == nil {
		t.Error("passes without the public log")
	}
	for _, s := range []string{"", "{}", "null", "[]", `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`} {
		if _, err := check([]byte(s), w, roots(t)); err == nil {
			t.Errorf("%q passes", s)
		}
	}
}

// What a signature says, with an authority of our own; and that authority counts for nobody else.
func TestFiles(t *testing.T) {
	v, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	const me = "release@example.test"
	want := Want{Workflow: me, Extensions: certificate.Extensions{}}
	sum := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	statement := func(subjects string) []byte {
		return []byte(`{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://slsa.dev/provenance/v1","predicate":{},"subject":[` + subjects + `]}`)
	}
	file := func(name, digest string) string {
		return `{"name":"` + name + `","digest":{"sha256":"` + digest + `"}}`
	}
	sign := func(body []byte) *ca.TestEntity {
		e, err := v.Attest(me, issuer, body)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// (this authority keeps no log of its certificates: judge asks for it, so only the refusals can be seen here)
	good := sign(statement(file("a.deb", sum("a"))))
	if _, err := judge(good, want, roots(t)); err == nil {
		t.Error("an authority nobody knows passes")
	}
	if s, err := files(good, want, v, false); err != nil || len(s.Files) != 1 || s.Files["a.deb"] != sum("a") {
		t.Error(s, err)
	}
	if _, err := files(sign(statement(file("a.deb", sum("a"))+","+file("a.deb", sum("b")))), want, v, false); err == nil {
		t.Error("one name with two checksums passes")
	}
	if s, err := files(sign(statement(file("a.deb", "abc"))), want, v, false); err != nil || len(s.Files) != 0 {
		t.Error("half a checksum counts", s, err)
	}
	if _, err := files(good, Want{Workflow: "somebody@example.test"}, v, false); err == nil {
		t.Error("somebody else passes")
	}
	if _, err := judge(good, want, v); err == nil {
		t.Error("passes without the log of the certificates")
	}
}
