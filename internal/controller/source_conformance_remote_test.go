package controller

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcearchive"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
	"github.com/stokaro/ptah-operator/test/e2e/gitrepo"
)

// oversizeBytes is one byte past what a fetch writes of the selected files,
// the bound the runner holds a Git and an HTTPS fetch to. It is the same
// number as sourcearchive.MaxSelectedBytes, which the S3 read is held to.
const oversizeBytes = sourcearchive.MaxSelectedBytes + 1

// oversizeContent is the content of the file a pull past the bound selects:
// oversizeBytes of a repeated line, generated rather than held.
func oversizeContent() io.Reader {
	return io.LimitReader(repeatedReader("-- a line of a schema too large to deliver\n"), oversizeBytes)
}

type repeated struct {
	line   []byte
	offset int
}

func repeatedReader(line string) io.Reader { return &repeated{line: []byte(line)} }

func (r *repeated) Read(buffer []byte) (int, error) {
	read := 0
	for read < len(buffer) {
		copied := copy(buffer[read:], r.line[r.offset:])
		read += copied
		r.offset = (r.offset + copied) % len(r.line)
	}
	return read, nil
}

// gitRemote is a Git repository the stand-in for Ptah pulls from: the
// acceptance phase's own fixture repository, a linear history on main.
type gitRemote struct {
	mu   sync.Mutex
	spec gitrepo.Spec
	repo *gitrepo.Repository
	// substitute answers a pull of the first commit with the second, as a
	// server that does not hold the commit asked for to its id would.
	substitute map[plumbing.Hash]plumbing.Hash
}

func newGitRemote(t *testing.T, files map[string]string) *gitRemote {
	t.Helper()
	remote := &gitRemote{substitute: map[plumbing.Hash]plumbing.Hash{}}
	remote.commit(t, files)
	return remote
}

// commit appends a commit holding files and moves main to it. The commits
// before it keep their ids.
func (r *gitRemote) commit(t *testing.T, files map[string]string) plumbing.Hash {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spec.Commits = append(r.spec.Commits, gitrepo.CommitSpec{Message: fmt.Sprintf("commit %d", len(r.spec.Commits)+1), Files: files})
	r.spec.Branches = map[string]int{"main": len(r.spec.Commits) - 1}
	repo, err := gitrepo.Build(r.spec)
	if err != nil {
		t.Fatal(err)
	}
	r.repo = repo
	return repo.Commit(len(r.spec.Commits) - 1)
}

func (r *gitRemote) head() plumbing.Hash {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.repo.Commit(len(r.spec.Commits) - 1)
}

// answerWith makes a pull of asked read served.
func (r *gitRemote) answerWith(asked, served plumbing.Hash) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.substitute[asked] = served
}

// read selects selection at the commit the flags name, or the one the
// remote answers for it.
func (r *gitRemote) read(flags map[string]string, selection string, schema bool) (string, []sourcecontent.File, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var hash plumbing.Hash
	switch {
	case flags["--commit"] != "":
		hash = plumbing.NewHash(flags["--commit"])
	case flags["--branch"] != "":
		hash = r.repo.Refs()[plumbing.NewBranchReferenceName(flags["--branch"])]
	case flags["--tag"] != "":
		hash = r.repo.Refs()[plumbing.NewTagReferenceName(flags["--tag"])]
	}
	if served, ok := r.substitute[hash]; ok {
		hash = served
	}
	commit, err := object.GetCommit(r.repo.Storage(), hash)
	if err != nil {
		return "", nil, fmt.Errorf("object not found: %s", hash)
	}
	tree, err := commit.Tree()
	if err != nil {
		return "", nil, err
	}
	if schema {
		file, err := tree.File(selection)
		if err != nil {
			return "", nil, fmt.Errorf("the path %s is not a file at %s", selection, hash)
		}
		content, err := file.Contents()
		if err != nil {
			return "", nil, err
		}
		return hash.String(), []sourcecontent.File{{Path: path.Base(selection), Data: []byte(content)}}, nil
	}
	directory, err := tree.Tree(selection)
	if err != nil {
		return "", nil, fmt.Errorf("the path %s is not a directory at %s", selection, hash)
	}
	var files []sourcecontent.File
	err = directory.Files().ForEach(func(file *object.File) error {
		content, err := file.Contents()
		files = append(files, sourcecontent.File{Path: file.Name, Data: []byte(content)})
		return err
	})
	return hash.String(), files, err
}

// httpsRemote is what HTTPS URLs serve: the bytes stored at each.
type httpsRemote struct {
	mu        sync.Mutex
	downloads map[string][]byte
}

func (r *httpsRemote) serve(url string, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.downloads == nil {
		r.downloads = map[string][]byte{}
	}
	r.downloads[url] = bytes.Clone(data)
}

func (r *httpsRemote) download(url string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, ok := r.downloads[url]
	if !ok {
		return nil, fmt.Errorf("GET %s: 404 Not Found", url)
	}
	return bytes.Clone(data), nil
}

// pullFault is what goes wrong in the stand-in's next pulls.
type pullFault int

const (
	pullHonest pullFault = iota
	// pullInterrupted writes part of what it selected and then fails, as a
	// connection that drops during the transfer leaves it.
	pullInterrupted
	// pullOversize selects a file of oversizeBytes in place of what the
	// source holds, as a source past the bound would give.
	pullOversize
	// pullWritesOther reports what it read, and writes other bytes than it
	// reports.
	pullWritesOther
	// pullReportsOther reads the commit or the download asked for and
	// reports, and writes, other content than it holds.
	pullReportsOther
)

// otherContent is files with every file's bytes changed.
func otherContent(files []sourcecontent.File) []sourcecontent.File {
	changed := make([]sourcecontent.File, 0, len(files))
	for _, file := range files {
		changed = append(changed, sourcecontent.File{Path: file.Path, Data: append(bytes.Clone(file.Data), "-- not what was read\n"...)})
	}
	return changed
}

// ptahStandIn plays Ptah's pull for the runner, through the runner's own
// Executor seam: it reads the remote, selects the path, writes the files to
// --out and prints the report Ptah prints, in the shape of the captured
// reports under internal/dataplane/testdata.
//
// It honors none of Ptah's own checks: --expect-download-digest,
// --expect-digest and Ptah's size bound are read and ignored, and a commit
// pin is read as the remote answers it. Every refusal a row asserts is then
// the runner's or the manager's, not the stand-in's; Ptah's own refusals are
// proved against the real binary by the captures in internal/dataplane.
type ptahStandIn struct {
	git   *gitRemote
	https *httpsRemote

	mu    sync.Mutex
	fault pullFault
	pulls int
}

func (p *ptahStandIn) setFault(fault pullFault) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fault = fault
}

func (p *ptahStandIn) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pulls
}

func (p *ptahStandIn) Execute(_ context.Context, spec runner.CommandSpec, stdout, stderr io.Writer) (int, error) {
	p.mu.Lock()
	p.pulls++
	fault := p.fault
	p.mu.Unlock()
	if len(spec.Args) < 3 || spec.Args[1] != "pull" {
		return 2, fmt.Errorf("the stand-in only pulls: %q", spec.Args)
	}
	schema := spec.Args[0] == "schema"
	reference := spec.Args[2]
	flags := map[string]string{}
	for index := 3; index < len(spec.Args); index++ {
		if spec.Args[index] == "--json" {
			continue
		}
		if index+1 >= len(spec.Args) {
			return 2, fmt.Errorf("the flag %s has no value", spec.Args[index])
		}
		flags[spec.Args[index]] = spec.Args[index+1]
		index++
	}
	out, selection := flags["--out"], flags["--path"]
	report := dataplane.SourcePullReport{Reference: reference, Path: selection, Written: []string{out}}
	var files []sourcecontent.File
	var err error
	switch {
	case strings.HasPrefix(reference, "git+"):
		report.Source = dataplane.PullSourceGit
		report.Commit, files, err = p.git.read(flags, selection, schema)
	default:
		report.Source = dataplane.PullSourceHTTPS
		report.Format = flags["--format"]
		var download []byte
		download, err = p.https.download(reference)
		if err == nil {
			report.DownloadDigest, report.DownloadSize = downloadDigest(download), int64(len(download))
			files, err = selectDownload(download, report.Format, selection, schema)
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1, nil
	}
	switch fault {
	case pullInterrupted:
		// Half of the first selected file reaches the output before the
		// transfer drops.
		partial := []sourcecontent.File{{Path: files[0].Path, Data: files[0].Data[:len(files[0].Data)/2]}}
		if err := writePulled(out, partial, schema); err != nil {
			return 2, err
		}
		_, _ = io.WriteString(stderr, "pulling\nerror: unexpected EOF: the connection closed during the transfer\n")
		return 1, nil
	case pullOversize:
		return p.pullOversize(out, schema, report, stdout)
	}
	written := files
	switch fault {
	case pullWritesOther:
		written = otherContent(files)
	case pullReportsOther:
		files = otherContent(files)
		written = files
	}
	if err := writePulled(out, written, schema); err != nil {
		return 2, err
	}
	for _, file := range files {
		sum := sha256.Sum256(file.Data)
		report.Files = append(report.Files, dataplane.PulledFile{Path: file.Path, Size: int64(len(file.Data)), SHA256: hex.EncodeToString(sum[:])})
	}
	if report.ContentDigest, err = sourcecontent.Digest(files); err != nil {
		return 2, err
	}
	return 0, json.NewEncoder(stdout).Encode(report)
}

// pullOversize writes one file of oversizeBytes, streamed, under the name of
// the selected schema file or as the only file of the migration directory,
// and reports it.
func (p *ptahStandIn) pullOversize(out string, schema bool, report dataplane.SourcePullReport, stdout io.Writer) (int, error) {
	name := "0001_too_large.up.sql"
	target := filepath.Join(out, name)
	if schema {
		name, target = filepath.Base(out), out
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return 2, err
	}
	file, err := os.Create(target) // #nosec G304 -- the runner's own scratch directory
	if err != nil {
		return 2, err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), oversizeContent())
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 2, err
	}
	entry := sourcecontent.Entry{Path: name, Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))}
	report.Files = []dataplane.PulledFile{{Path: entry.Path, Size: entry.Size, SHA256: entry.SHA256}}
	if report.ContentDigest, err = sourcecontent.DigestOfEntries([]sourcecontent.Entry{entry}); err != nil {
		return 2, err
	}
	return 0, json.NewEncoder(stdout).Encode(report)
}

// writePulled writes files as a pull does: a schema file at out itself, a
// migration directory under out.
func writePulled(out string, files []sourcecontent.File, schema bool) error {
	for _, file := range files {
		target := filepath.Join(out, filepath.FromSlash(file.Path))
		if schema {
			target = out
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, file.Data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// selectDownload selects what a download carries, by the format the pull
// names.
func selectDownload(download []byte, format, selection string, schema bool) ([]sourcecontent.File, error) {
	parsed, err := sourcearchive.ParseFormat(format)
	if err != nil {
		return nil, err
	}
	kind := sourcearchive.Directory
	if schema {
		kind = sourcearchive.File
	}
	name := selection
	if parsed == sourcearchive.FormatFile {
		name = path.Base(selection)
	}
	return sourcearchive.Read(bytes.NewReader(download), int64(len(download)), sourcearchive.Options{Format: parsed, Path: name, Kind: kind})
}

func downloadDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// tarGzip packs files under root, as a release archive does.
func tarGzip(t *testing.T, root string, files []sourcecontent.File) []byte {
	t.Helper()
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	writer := tar.NewWriter(compressed)
	for _, file := range files {
		header := &tar.Header{Name: root + "/" + file.Path, Mode: 0o644, Size: int64(len(file.Data)), Typeflag: tar.TypeReg}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(file.Data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

// s3Bucket is a versioned, path-style S3 bucket behind TLS, for the runner's
// own S3 client: GET /<bucket>/<key> serves the current version, and
// ?versionId= the version named.
type s3Bucket struct {
	server *httptest.Server
	ca     []byte

	mu       sync.Mutex
	versions map[string][]s3Version
	gets     int
}

type s3Version struct {
	id   string
	body []byte
	// truncate serves this many bytes of the body under the whole body's
	// Content-Length, as a connection that drops does.
	truncate int
	// streamed is a body of this many bytes the server sends in place of
	// the body, with no Content-Length.
	streamed int64
}

const conformanceBucket = "app-releases"

func newS3Bucket(t *testing.T) *s3Bucket {
	t.Helper()
	bucket := &s3Bucket{versions: map[string][]s3Version{}}
	bucket.server = httptest.NewTLSServer(http.HandlerFunc(bucket.serve))
	t.Cleanup(bucket.server.Close)
	bucket.ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: bucket.server.Certificate().Raw})
	return bucket
}

// put stores a new current version of key.
func (b *s3Bucket) put(key string, version s3Version) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.versions[key] = append(b.versions[key], version)
}

// replace changes what an existing version serves, as no conforming server
// does and a misbehaving one can.
func (b *s3Bucket) replace(key, id string, change func(*s3Version)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for index := range b.versions[key] {
		if b.versions[key][index].id == id {
			change(&b.versions[key][index])
		}
	}
}

func (b *s3Bucket) requests() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gets
}

func (b *s3Bucket) serve(writer http.ResponseWriter, request *http.Request) {
	b.mu.Lock()
	b.gets++
	key := strings.TrimPrefix(request.URL.Path, "/"+conformanceBucket+"/")
	versions := b.versions[key]
	var found *s3Version
	if asked := request.URL.Query().Get("versionId"); asked != "" {
		for index := range versions {
			if versions[index].id == asked {
				found = &versions[index]
			}
		}
	} else if len(versions) > 0 {
		found = &versions[len(versions)-1]
	}
	var version s3Version
	if found != nil {
		version = *found
		version.body = bytes.Clone(found.body)
	}
	b.mu.Unlock()
	if found == nil {
		writer.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(writer, "<Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>")
		return
	}
	writer.Header().Set("x-amz-version-id", version.id)
	switch {
	case version.streamed != 0:
		writer.WriteHeader(http.StatusOK)
		_, _ = io.Copy(writer, io.LimitReader(repeatedReader("-- an object past the bound\n"), version.streamed))
		return
	case version.truncate != 0:
		writer.Header().Set("Content-Length", fmt.Sprint(len(version.body)))
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write(version.body[:version.truncate])
		// Ending the handler with fewer bytes than announced makes the
		// server close the connection, which the client reads as an
		// unexpected EOF.
		return
	}
	_, _ = writer.Write(version.body)
}
