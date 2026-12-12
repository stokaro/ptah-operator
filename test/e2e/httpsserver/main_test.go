package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/stokaro/ptah-operator/test/e2e/httpsfixture"
)

func fixture(t *testing.T) (*server, *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "schema.hcl"), []byte("table {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &server{root: root, user: "deploy", password: "secret-password", token: "secret-token", otherOrigin: "https://other.example"}
	httpServer := httptest.NewServer(s)
	t.Cleanup(httpServer.Close)
	return s, httpServer
}

func TestTheServerAnswersEachAccessByItsRule(t *testing.T) {
	t.Parallel()
	_, httpServer := fixture(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for name, row := range map[string]struct {
		path, user, password, token string
		status                      int
		location                    string
	}{
		"a public file":                  {path: "/public/schema.hcl", status: http.StatusOK},
		"Basic with the password":        {path: "/basic/schema.hcl", user: "deploy", password: "secret-password", status: http.StatusOK},
		"Basic with another password":    {path: "/basic/schema.hcl", user: "deploy", password: "other", status: http.StatusUnauthorized},
		"Basic with no credential":       {path: "/basic/schema.hcl", status: http.StatusUnauthorized},
		"Bearer with the token":          {path: "/bearer/schema.hcl", token: "secret-token", status: http.StatusOK},
		"Bearer with another token":      {path: "/bearer/schema.hcl", token: "other", status: http.StatusUnauthorized},
		"a file that is not there":       {path: "/public/other.hcl", status: http.StatusNotFound},
		"a nested name":                  {path: "/public/a/schema.hcl", status: http.StatusNotFound},
		"an unknown access":              {path: "/private/schema.hcl", status: http.StatusNotFound},
		"a redirect on the same origin":  {path: "/same/basic/schema.hcl", status: http.StatusFound, location: "/basic/schema.hcl"},
		"a redirect to the other origin": {path: "/away/basic/schema.hcl", status: http.StatusFound, location: "https://other.example/basic/schema.hcl"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, httpServer.URL+row.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.user != "" {
				request.SetBasicAuth(row.user, row.password)
			}
			if row.token != "" {
				request.Header.Set("Authorization", "Bearer "+row.token)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != row.status || response.Header.Get("Location") != row.location {
				t.Fatalf("status %d, Location %q; want %d, %q", response.StatusCode, response.Header.Get("Location"), row.status, row.location)
			}
			if row.status == http.StatusOK && string(body) != "table {}\n" {
				t.Fatalf("body %q, want the file", body)
			}
		})
	}
}

// The log names the host each request asked for, so a row can show that the
// other origin received nothing; it does not log its own reads.
func TestTheRequestLogNamesTheHostAndTheCredential(t *testing.T) {
	t.Parallel()
	_, httpServer := fixture(t)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, httpServer.URL+"/bearer/schema.hcl", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "artifacts.example"
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	for range 2 {
		response, err = http.Get(httpServer.URL + "/requests") // #nosec G107 -- the test's own server
		if err != nil {
			t.Fatal(err)
		}
		var requests []Request
		err = json.NewDecoder(response.Body).Decode(&requests)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		want := Request{Host: "artifacts.example", Path: "/bearer/schema.hcl", Credential: "Bearer", Status: http.StatusOK}
		if len(requests) != 1 || requests[0] != want {
			t.Fatalf("requests = %+v, want only %+v", requests, want)
		}
	}
}

func TestServedNameRefusesAnythingButOneElement(t *testing.T) {
	t.Parallel()
	for rest, want := range map[string]bool{
		"schema.hcl": true, "orders-1.4.0.tar.gz": true,
		"": false, ".": false, "..": false, "../schema.hcl": false, "a/b": false, `a\b`: false, "..x": false,
	} {
		if _, ok := servedName(rest); ok != want {
			t.Errorf("servedName(%q) = %v, want %v", rest, ok, want)
		}
	}
}

// A file is announced once for each content it has held, and a ConfigMap
// volume's own entries are not.
func TestAnnounceLogsEachFileOnceForEachContent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, data := range map[string]string{"schema.zip": "first", "..data": "", "..2026_11_13": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	logf := func(format string, arguments ...any) { lines = append(lines, fmt.Sprintf(format, arguments...)) }
	seen := map[string]string{}
	for range 2 {
		if err := announce(root, seen, logf); err != nil {
			t.Fatal(err)
		}
	}
	first := "file schema.zip is sha256:a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e"
	if len(lines) != 1 || lines[0] != first {
		t.Fatalf("lines = %q, want only %q", lines, first)
	}
	if err := os.WriteFile(filepath.Join(root, "schema.zip"), []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := announce(root, seen, logf); err != nil {
		t.Fatal(err)
	}
	second := "file schema.zip is sha256:16367aacb67a4a017c8da8ab95682ccb390863780f7114dda0a0e0c55644c7c4"
	if len(lines) != 2 || lines[1] != second {
		t.Fatalf("lines = %q, want %q after %q", lines, second, first)
	}
}

// A generated download is served by the access rules a file is, as exactly
// the bytes httpsfixture.Generated gives, and with no declared length over
// HTTP/1.1 and HTTP/2 both, so a client that bounds what it reads has to read
// past its bound to refuse it. Ptah's client negotiates HTTP/2. Go's server
// declares the length of a body the handler writes whole before it returns,
// so the small download is the one that shows the header goes first.
func TestAGeneratedDownloadIsServedWithNoDeclaredLength(t *testing.T) {
	t.Parallel()
	sizes := map[string]int64{"bound.sql": 1<<20 + 1, "small.sql": 7}
	s := &server{
		root: t.TempDir(), user: "deploy", password: "secret-password", token: "secret-token",
		otherOrigin: "https://other.example", generated: sizes,
	}
	plain := httptest.NewServer(s)
	t.Cleanup(plain.Close)
	h2 := httptest.NewUnstartedServer(s)
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)
	for name, row := range map[string]struct {
		server *httptest.Server
		path   string
		token  string
		status int
		proto  int
	}{
		"public over HTTP/1.1":         {server: plain, path: "/public/bound.sql", status: http.StatusOK, proto: 1},
		"public over HTTP/2":           {server: h2, path: "/public/bound.sql", status: http.StatusOK, proto: 2},
		"a small one over HTTP/1.1":    {server: plain, path: "/public/small.sql", status: http.StatusOK, proto: 1},
		"a small one over HTTP/2":      {server: h2, path: "/public/small.sql", status: http.StatusOK, proto: 2},
		"Bearer over HTTP/2":           {server: h2, path: "/bearer/bound.sql", token: "secret-token", status: http.StatusOK, proto: 2},
		"Bearer with no token":         {server: h2, path: "/bearer/bound.sql", status: http.StatusUnauthorized, proto: 2},
		"a name nothing generates":     {server: h2, path: "/public/other.sql", status: http.StatusNotFound, proto: 2},
		"a generated name nested once": {server: h2, path: "/public/x/bound.sql", status: http.StatusNotFound, proto: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, row.server.URL+row.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.token != "" {
				request.Header.Set("Authorization", "Bearer "+row.token)
			}
			response, err := row.server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != row.status || response.ProtoMajor != row.proto {
				t.Fatalf("status %d over HTTP/%d, want %d over HTTP/%d", response.StatusCode, response.ProtoMajor, row.status, row.proto)
			}
			if row.status != http.StatusOK {
				return
			}
			if response.ContentLength != -1 || response.Header.Get("Content-Length") != "" {
				t.Errorf("the response declares %d bytes (%q), want no length", response.ContentLength, response.Header.Get("Content-Length"))
			}
			want, err := io.ReadAll(httpsfixture.Generated(sizes[path.Base(row.path)]))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body, want) {
				t.Errorf("the body is %d bytes, not the %d generated", len(body), len(want))
			}
		})
	}
}

func TestAddGeneratedTakesOneNameOnceAtASizeAboveZero(t *testing.T) {
	t.Parallel()
	generated := map[string]int64{}
	if err := addGenerated(generated, "bound.sql=67108865"); err != nil || generated["bound.sql"] != 67108865 {
		t.Fatalf("addGenerated(bound.sql=67108865) = %v, %v", err, generated)
	}
	for _, value := range []string{
		"bound.sql=1", "other.sql", "other.sql=", "other.sql=0", "other.sql=-1", "other.sql=1e3",
		"a/b.sql=1", "..=1", "=1",
	} {
		if err := addGenerated(generated, value); err == nil {
			t.Errorf("addGenerated(%q) accepted it", value)
		}
	}
	if len(generated) != 1 {
		t.Fatalf("generated = %v, want bound.sql alone", generated)
	}
}
