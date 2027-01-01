// Command releasemock is the release page of test/update/run.sh: <dir>/<version>/<file>, and <dir>/latest names the newest version.
//
//	releasemock <listen :port> <cert.pem> <key.pem> <dir>
//
// /r/latest redirects to /r/tag/v<version> like GitHub, /r/download/v<version>/<file> is a file.
package main

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	dir := os.Args[4]
	mux := http.NewServeMux()
	mux.HandleFunc("/r/latest", func(w http.ResponseWriter, r *http.Request) {
		b, err := os.ReadFile(filepath.Join(dir, "latest")) // #nosec G304 G703 -- a tool of the test
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Location", "https://"+r.Host+"/r/tag/v"+strings.TrimSpace(string(b)))
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/list", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, filepath.Join(dir, "list")) }) // #nosec G703 -- a tool of the test
	files := http.StripPrefix("/r/download/v", http.FileServer(http.Dir(dir)))
	mux.HandleFunc("/r/download/", func(w http.ResponseWriter, r *http.Request) {
		log.Println(r.Method, r.URL.Path) // #nosec G706 -- the log of the test
		files.ServeHTTP(w, r)
	})
	log.Println("ready")
	s := &http.Server{Addr: os.Args[1], Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(s.ListenAndServeTLS(os.Args[2], os.Args[3]))
}
