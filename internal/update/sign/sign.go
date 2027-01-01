// Package sign checks where a release of the agent comes from. The release workflow signs its packages with an attestation of
// GitHub (Sigstore): GitHub vouches towards the certificate authority of Sigstore for which workflow is running, that authority
// gives out a certificate for ten minutes, and the signature goes into a public log. There is no key of ours that could get lost.
//
// What the certificate has to say (Want): this repository — by its number too, so that somebody who registers the name after us
// is not taken for us —, the workflow file release.yml as it is on the branch main, started by a push to main, on a machine of
// GitHub. A workflow on another branch or in a pull request gets a certificate with its own ref, and that is refused.
//
// The roots of Sigstore are built in (trusted_root.json). They are valid for years and end at some point; when they do not fit,
// the current ones are fetched once from Sigstore through TUF, a chain of signatures that begins with a root that is built in as
// well. Without a connection to there nothing is installed then. Signatures made while an old root was valid stay good.
package sign

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/theupdateframework/go-tuf/v2/metadata/fetcher"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
)

//go:embed trusted_root.json
var builtIn []byte

const repository = "https://github.com/CallMeTechie/gatecontrol-linux-agent"

// Want is who has to have signed.
type Want struct {
	Workflow   string // the workflow with its ref
	Extensions certificate.Extensions
}

// Release is the release workflow of this repository, on main, after a push.
func Release() Want {
	const ref = "refs/heads/main"
	workflow := repository + "/.github/workflows/release.yml@" + ref
	return Want{Workflow: workflow, Extensions: certificate.Extensions{
		BuildSignerURI:                  workflow,
		BuildConfigURI:                  workflow,
		BuildTrigger:                    "push",
		RunnerEnvironment:               "github-hosted",
		SourceRepositoryURI:             repository,
		SourceRepositoryRef:             ref,
		SourceRepositoryIdentifier:      "1459684647",
		SourceRepositoryOwnerIdentifier: "34693633",
	}}
}

const issuer = "https://token.actions.githubusercontent.com"

// Verify checks a bundle of a release.
func Verify(ctx context.Context, b []byte) (*update.Signed, error) {
	old, err := root.NewTrustedRootFromJSON(builtIn)
	if err != nil {
		return nil, err
	}
	s, err := check(b, Release(), old)
	if err == nil {
		return s, nil
	}
	now, ferr := current(ctx)
	if ferr != nil {
		return nil, fmt.Errorf("%w (and the current roots of Sigstore cannot be fetched: %w)", err, ferr)
	}
	return check(b, Release(), now)
}

// current fetches the roots of today.
func current(ctx context.Context) (*root.TrustedRoot, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	f := fetcher.NewDefaultFetcher()
	f.SetHTTPClient(&http.Client{Timeout: 20 * time.Second})
	return root.FetchTrustedRootWithOptions(tuf.DefaultOptions().WithDisableLocalCache().WithFetcher(f).WithContext(ctx))
}

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func check(b []byte, want Want, roots root.TrustedMaterial) (*update.Signed, error) {
	var signed bundle.Bundle
	if err := signed.UnmarshalJSON(b); err != nil {
		return nil, err
	}
	return judge(&signed, want, roots)
}

func judge(signed verify.SignedEntity, want Want, roots root.TrustedMaterial) (*update.Signed, error) {
	return files(signed, want, roots, true)
}

// files does the work; certLog is only off in a test.
func files(signed verify.SignedEntity, want Want, roots root.TrustedMaterial, certLog bool) (*update.Signed, error) {
	san, err := verify.NewSANMatcher(want.Workflow, "")
	if err != nil {
		return nil, err
	}
	iss, err := verify.NewIssuerMatcher(issuer, "")
	if err != nil {
		return nil, err
	}
	who, err := verify.NewCertificateIdentity(san, iss, want.Extensions)
	if err != nil {
		return nil, err
	}
	// The certificate was logged, the signature was logged, and that happened while the certificate was valid.
	how := []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1)}
	if certLog {
		how = append(how, verify.WithSignedCertificateTimestamps(1))
	}
	v, err := verify.NewVerifier(roots, how...)
	if err != nil {
		return nil, err
	}
	// (Not "unsafe" here: what was signed is a list of names and checksums, and package update compares the file it loaded with it.)
	r, err := v.Verify(signed, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithCertificateIdentity(who)))
	if err != nil {
		return nil, err
	}
	if r.Statement == nil || r.VerifiedIdentity == nil || len(r.VerifiedTimestamps) == 0 {
		return nil, errors.New("the signature says nothing about files")
	}
	out := &update.Signed{Files: map[string]string{}}
	for _, t := range r.VerifiedTimestamps {
		if t.Timestamp.After(out.At) {
			out.At = t.Timestamp
		}
	}
	for _, s := range r.Statement.GetSubject() {
		sum := s.GetDigest()["sha256"]
		if !sha256RE.MatchString(sum) {
			continue
		}
		if _, twice := out.Files[s.GetName()]; twice {
			return nil, fmt.Errorf("the signature names %s twice", s.GetName())
		}
		out.Files[s.GetName()] = sum
	}
	return out, nil
}
