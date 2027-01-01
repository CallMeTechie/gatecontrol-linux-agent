// Command checksig looks at a release the way `gatecontrol-agent update` does, before it is published:
//
//	go run ./scripts/checksig <version> <dir with the packages and gatecontrol-agent.sigstore.json>
//
// A release no computer could install does not go out.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update/sign"
)

func main() {
	if len(os.Args) != 3 {
		log.Fatal("usage: checksig <version> <dir>")
	}
	v, dir := os.Args[1], os.Args[2]
	b, err := os.ReadFile(filepath.Join(dir, update.Bundle)) // #nosec G304 G703 -- a tool of the release workflow
	if err != nil {
		log.Fatal(err)
	}
	s, err := sign.Verify(context.Background(), b)
	if err != nil {
		log.Fatal("the signature is not good: ", err)
	}
	for _, name := range update.Packages(v) {
		c, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 G703 -- see above
		if err != nil {
			log.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(c)); s.Files[name] != got {
			log.Fatalf("%s: signed is %q, the file is %s", name, s.Files[name], got) // #nosec G706 -- a tool of the release workflow
		}
		fmt.Println("ok:", name)
	}
	fmt.Println("signed:", s.At)
}
