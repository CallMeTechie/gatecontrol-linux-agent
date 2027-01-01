// Command licenses prints the licences of everything that is built into the agent, the way they want to be passed on:
//
//	go run ./scripts/licenses >packaging/THIRD-PARTY-LICENSES
//
// CI compares it with the file, so a new module cannot come without its licence.
package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

func main() {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}", "./cmd/gatecontrol-agent", "./cmd/gatecontrol-agent-update")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64")
	out, err := cmd.Output()
	if err != nil {
		log.Fatal(err)
	}
	list := strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(out)), " ", "\x00"))
	slices.Sort(list)
	list = slices.Compact(list)
	fmt.Println("gatecontrol-agent contains the following software of others.")
	show("The Go standard library", runtime.GOROOT()) //nolint:staticcheck // run with go run, never as a binary
	for _, l := range list {
		p := strings.Split(l, "\x00")
		show(p[0]+" "+p[1], p[2])
	}
	for _, f := range [][2]string{{"Hanken Grotesk (font of the set-up page)", "hanken-grotesk-OFL.txt"}, {"JetBrains Mono (font of the set-up page)", "jetbrains-mono-OFL.txt"}} {
		b, err := os.ReadFile(filepath.Join("internal/setup/web", f[1]))
		if err != nil {
			log.Fatal(err)
		}
		text(f[0], b)
	}
}

func text(name string, b []byte) {
	fmt.Printf("\n%s\n%s\n\n%s\n", strings.Repeat("=", 100), name, strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")))
}

func show(name, dir string) {
	files, err := os.ReadDir(dir)
	if err != nil {
		log.Fatal(err)
	}
	found := false
	for _, f := range files {
		u := strings.ToUpper(f.Name())
		licence := strings.HasPrefix(u, "LICENSE") || strings.HasPrefix(u, "LICENCE") || strings.HasPrefix(u, "COPYING")
		if f.IsDir() || (!licence && !strings.HasPrefix(u, "NOTICE")) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name())) // #nosec G304 -- files of the modules
		if err != nil {
			log.Fatal(err)
		}
		found = found || licence
		text(name, b)
	}
	if !found {
		log.Fatalf("%s has no licence", name)
	}
}
