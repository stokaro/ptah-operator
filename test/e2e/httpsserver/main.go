// Command e2e-https-server serves files for the acceptance phase and the
// runner harness rows that read schemas and migration directories from an
// HTTPS download pinned by its digest.
//
// It serves every file of one directory, read again on every request, so a
// phase replaces a download's bytes by editing the ConfigMap the directory is
// mounted from. The first path element says how a file is reached:
//
//	/public/<file>      no credential
//	/basic/<file>       HTTP Basic, the user and password the flags name
//	/bearer/<file>      a Bearer token
//	/same/<prefix>/...  a redirect to /<prefix>/... on the host the client asked
//	/away/<prefix>/...  a redirect to /<prefix>/... on the other origin
//
// Every request is logged, and GET /requests answers the log as JSON, so a
// phase can show that a host or a path received nothing. The digest of every
// file is logged when the server starts and whenever the file changes, so a
// phase that replaced a download's bytes knows when the server serves them.
//
// -generated name=size serves httpsfixture.Generated(size) under name, by
// the same access rules, for a download too large to keep in the directory.
// The server sends its header before the body, so the response declares no
// length and a client reads the body to its end.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stokaro/ptah-operator/test/e2e/httpsfixture"
)

// Request is one request the server received, as /requests answers it.
type Request struct {
	Host string `json:"host"`
	Path string `json:"path"`
	// Credential is the scheme of the Authorization header, or empty.
	Credential string `json:"credential,omitempty"`
	Status     int    `json:"status"`
}

type server struct {
	root        string
	user        string
	password    string
	token       string
	otherOrigin string
	// generated holds the size of each generated download by its name.
	generated map[string]int64

	mu       sync.Mutex
	requests []Request
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	root := flag.String("root", "", "the directory whose files are served")
	listen := flag.String("listen", ":8443", "where to serve HTTPS")
	certificate := flag.String("tls-certificate", "", "the server certificate, PEM")
	key := flag.String("tls-key", "", "the server key, PEM")
	user := flag.String("basic-user", "", "the user name Basic authentication takes")
	passwordFile := flag.String("basic-password-file", "", "the file holding the Basic password")
	tokenFile := flag.String("token-file", "", "the file holding the Bearer token")
	otherOrigin := flag.String("other-origin", "", "the origin /away/ redirects to, https://host[:port]")
	generated := map[string]int64{}
	flag.Func("generated", "serve a generated download of size bytes under name, as name=size; repeatable", func(value string) error {
		return addGenerated(generated, value)
	})
	flag.Parse()

	s := &server{root: *root, user: *user, otherOrigin: strings.TrimSuffix(*otherOrigin, "/"), generated: generated}
	for target, file := range map[*string]string{&s.password: *passwordFile, &s.token: *tokenFile} {
		data, err := os.ReadFile(file) // #nosec G304 -- the fixture's own mounted Secret
		if err != nil {
			return fmt.Errorf("read %s: %w", file, err)
		}
		*target = strings.TrimSpace(string(data))
	}
	if s.root == "" || s.user == "" || s.password == "" || s.token == "" || !strings.HasPrefix(s.otherOrigin, "https://") {
		return errors.New("-root, -basic-user, -basic-password-file, -token-file and an https:// -other-origin are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	httpServer := &http.Server{Addr: *listen, Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = httpServer.Close()
	}()
	log.Printf("serving %s over https %s", s.root, *listen)
	for name, size := range s.generated {
		if _, err := os.Stat(filepath.Join(s.root, name)); err == nil {
			return fmt.Errorf("-generated %s names a file %s holds", name, s.root)
		}
		log.Printf("generated %s: %d bytes", name, size)
	}
	seen := map[string]string{}
	if err := announce(s.root, seen, log.Printf); err != nil {
		return err
	}
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := announce(s.root, seen, log.Printf); err != nil {
					log.Printf("read %s: %v", s.root, err)
				}
			}
		}
	}()
	if err := httpServer.ListenAndServeTLS(*certificate, *key); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/requests" && r.Method == http.MethodGet {
		s.mu.Lock()
		answer, err := json.Marshal(s.requests)
		s.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
		return
	}
	recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	s.serve(recorder, r)
	scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	entry := Request{Host: r.Host, Path: r.URL.Path, Credential: scheme, Status: recorder.status}
	s.mu.Lock()
	s.requests = append(s.requests, entry)
	s.mu.Unlock()
	log.Printf("%s %s %s %d", entry.Host, entry.Path, entry.Credential, entry.Status)
}

func (s *server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "only GET", http.StatusMethodNotAllowed)
		return
	}
	access, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch access {
	case "same":
		http.Redirect(w, r, "/"+rest, http.StatusFound)
		return
	case "away":
		http.Redirect(w, r, s.otherOrigin+"/"+rest, http.StatusFound)
		return
	case "public":
	case "basic":
		user, password, ok := r.BasicAuth()
		if !ok || !equal(user, s.user) || !equal(password, s.password) {
			w.Header().Set("WWW-Authenticate", `Basic realm="e2e"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	case "bearer":
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !equal(token, s.token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="e2e"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	name, ok := servedName(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if size, generated := s.generated[name]; generated {
		w.Header().Set("Content-Type", "application/octet-stream")
		// The header goes out before the body, with no length: a client
		// that refuses by a declared length never reads the body, and a
		// download larger than its bound is to be read past that bound.
		if err := http.NewResponseController(w).Flush(); err != nil {
			log.Printf("flush the header of %s: %v", name, err)
			return
		}
		_, _ = io.Copy(w, httpsfixture.Generated(size))
		return
	}
	data, err := os.ReadFile(filepath.Join(s.root, name)) // #nosec G304 -- one element, refused above if it is not a plain name
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

// addGenerated reads one -generated value, name=size, into generated: a
// name the server could serve and a size above zero, each name once.
func addGenerated(generated map[string]int64, value string) error {
	name, size, found := strings.Cut(value, "=")
	if _, ok := servedName(name); !ok || !found {
		return fmt.Errorf("%q is not name=size with one plain name", value)
	}
	bytes, err := strconv.ParseInt(size, 10, 64)
	if err != nil || bytes <= 0 {
		return fmt.Errorf("%q: the size is not a number of bytes above zero", value)
	}
	if _, taken := generated[name]; taken {
		return fmt.Errorf("%q: %s is generated twice", value, name)
	}
	generated[name] = bytes
	return nil
}

// servedName is the file a path names: one plain element, since the files
// come from a ConfigMap, whose keys hold no slash.
func servedName(rest string) (string, bool) {
	if rest == "" || strings.ContainsAny(rest, `/\`) || rest == "." || rest == ".." || strings.HasPrefix(rest, "..") {
		return "", false
	}
	return rest, true
}

// announce logs "file <name> is sha256:<hex>" for every file of root whose
// digest differs from the one seen holds, and records it. A ConfigMap volume
// keeps its own entries under names that begin with "..", which nothing
// serves.
func announce(root string, seen map[string]string, logf func(string, ...any)) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if _, ok := servedName(name); !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, name)) // #nosec G304 -- an entry of the served directory
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		if digest := "sha256:" + hex.EncodeToString(sum[:]); seen[name] != digest {
			seen[name] = digest
			logf("file %s is %s", name, digest)
		}
	}
	return nil
}

func equal(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the connection's own writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
