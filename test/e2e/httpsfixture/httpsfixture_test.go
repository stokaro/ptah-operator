package httpsfixture_test

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stokaro/ptah-operator/test/e2e/httpsfixture"
)

// The same definition gives the same bytes, so a capture's digest holds on the
// next run; the republished archive gives another digest for the same file.
func TestFilesAreTheSameBytesOnEveryBuild(t *testing.T) {
	t.Parallel()
	first, err := httpsfixture.Files()
	if err != nil {
		t.Fatal(err)
	}
	second, err := httpsfixture.Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 6 {
		t.Fatalf("%d downloads, want 6", len(first))
	}
	for name, data := range first {
		if !bytes.Equal(data, second[name]) {
			t.Errorf("%s differs between two builds", name)
		}
	}
	if httpsfixture.Digest(first[httpsfixture.SchemaArchive]) == httpsfixture.Digest(first[httpsfixture.SchemaArchiveRepublished]) {
		t.Fatal("the republished archive has the digest of the first")
	}
	for _, name := range []string{httpsfixture.SchemaArchive, httpsfixture.SchemaArchiveRepublished} {
		if got := zipMember(t, first[name], httpsfixture.SchemaInArchive); got != httpsfixture.Schema {
			t.Errorf("%s holds %q at the selected path, want the schema", name, got)
		}
	}
}

func zipMember(t *testing.T, data []byte, name string) string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range archive.File {
		if file.Name != name {
			continue
		}
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	return ""
}

// A generated download is exactly the size asked for, the same bytes on every
// read, whatever size the reads take, so the digest a test pins is the digest
// of what the server sends.
func TestGeneratedIsTheSameBytesAtTheSizeAsked(t *testing.T) {
	t.Parallel()
	for _, size := range []int64{0, 7, 64, 1 << 20, 1<<20 + 1} {
		whole, err := io.ReadAll(httpsfixture.Generated(size))
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(whole)) != size {
			t.Fatalf("Generated(%d) gave %d bytes", size, len(whole))
		}
		byByte, err := io.ReadAll(iotest.OneByteReader(httpsfixture.Generated(size)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(whole, byByte) {
			t.Fatalf("Generated(%d) read one byte at a time gives other bytes", size)
		}
	}
	data, err := io.ReadAll(httpsfixture.Generated(100))
	if err != nil {
		t.Fatal(err)
	}
	if want := "-- generated download of 100 bytes\n-- padding\n-- padding\n"; !strings.HasPrefix(string(data), want) {
		t.Fatalf("Generated(100) = %q, want it to start %q", data, want)
	}
}
