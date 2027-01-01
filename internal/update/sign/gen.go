//go:build ignore

// Fetches the current roots of Sigstore through TUF:  cd internal/update/sign && go run gen.go
package main

import (
	"log"
	"os"

	"github.com/sigstore/sigstore-go/pkg/tuf"
)

func main() {
	c, err := tuf.New(tuf.DefaultOptions().WithDisableLocalCache())
	if err != nil {
		log.Fatal(err)
	}
	b, err := c.GetTarget("trusted_root.json")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("trusted_root.json", b, 0o644); err != nil {
		log.Fatal(err)
	}
}
