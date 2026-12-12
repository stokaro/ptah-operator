package s3fixture_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/sourcecontent"
	"github.com/stokaro/ptah-operator/test/e2e/s3fixture"
)

// TestAnObjectIsTheSameOnEveryBuild holds every object to one set of bytes,
// so the digest a spec pins on one run is the digest of the next.
func TestAnObjectIsTheSameOnEveryBuild(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func() ([]byte, error){
		"the migration archive":           s3fixture.MigrationArchive,
		"the rewritten migration archive": s3fixture.MigrationArchiveRewritten,
		"a zip of the schema":             func() ([]byte, error) { return s3fixture.SchemaZip("first") },
		"a zip of 4096 bytes":             func() ([]byte, error) { return s3fixture.SchemaZipOfSize(4096) },
	} {
		first, err := build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		second, err := build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s3fixture.Digest(first) != s3fixture.Digest(second) {
			t.Errorf("%s gave %s and then %s", name, s3fixture.Digest(first), s3fixture.Digest(second))
		}
	}
}

// TestTheLargestObjectsAreOfTheBound holds the two objects the size rows
// store to exactly the bound and one byte past it, each a zip whose only
// selected file is the schema and whose padding is stored outside the
// selected path.
func TestTheLargestObjectsAreOfTheBound(t *testing.T) {
	t.Parallel()
	for _, size := range []int{s3fixture.MaxObjectBytes, s3fixture.MaxObjectBytes + 1} {
		archive, err := s3fixture.SchemaZipOfSize(size)
		if err != nil {
			t.Fatalf("SchemaZipOfSize(%d) = %v", size, err)
		}
		if len(archive) != size {
			t.Fatalf("SchemaZipOfSize(%d) holds %d bytes", size, len(archive))
		}
		files := readZip(t, archive)
		if string(files[s3fixture.SchemaInZip]) != s3fixture.Schema {
			t.Errorf("the zip of %d bytes holds %q at %s", size, files[s3fixture.SchemaInZip], s3fixture.SchemaInZip)
		}
		for name := range files {
			if name != s3fixture.SchemaInZip && strings.HasPrefix(name, path.Dir(s3fixture.SchemaInZip)+"/") {
				t.Errorf("the zip of %d bytes holds %s beside the schema", size, name)
			}
		}
	}
	if s3fixture.MaxObjectBytes != 64<<20 {
		t.Errorf("MaxObjectBytes is %d, and the phase's rows are written for 64 MiB", s3fixture.MaxObjectBytes)
	}
	if _, err := s3fixture.SchemaZipOfSize(16); err == nil {
		t.Error("SchemaZipOfSize(16) = nil, and no zip of the schema is that small")
	}
}

// TestARewrittenObjectChangesItsDigest holds each object the phase writes
// over another to other bytes, and the zip written again to the same
// selected file: the rows read the first as a refusal and the second as the
// same content.
func TestARewrittenObjectChangesItsDigest(t *testing.T) {
	t.Parallel()
	first, err := s3fixture.MigrationArchive()
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := s3fixture.MigrationArchiveRewritten()
	if err != nil {
		t.Fatal(err)
	}
	if s3fixture.Digest(first) == s3fixture.Digest(rewritten) {
		t.Error("the rewritten migration archive is the first one")
	}
	firstFiles, rewrittenFiles := readTarGzip(t, first), readTarGzip(t, rewritten)
	if len(rewrittenFiles) != len(firstFiles)+1 || rewrittenFiles[s3fixture.MigrationPath+"/"+s3fixture.MigrationRewrittenFile] == nil {
		t.Errorf("the rewritten archive holds %d files, not the first %d and %s", len(rewrittenFiles), len(firstFiles), s3fixture.MigrationRewrittenFile)
	}
	if s3fixture.Schema == s3fixture.SchemaRewritten {
		t.Error("the rewritten schema is the first one")
	}
	again, err := s3fixture.SchemaZip("again")
	if err != nil {
		t.Fatal(err)
	}
	zipped, err := s3fixture.SchemaZip("first")
	if err != nil {
		t.Fatal(err)
	}
	if s3fixture.Digest(zipped) == s3fixture.Digest(again) {
		t.Error("two notes gave the same zip")
	}
	if a, b := readZip(t, zipped)[s3fixture.SchemaInZip], readZip(t, again)[s3fixture.SchemaInZip]; !bytes.Equal(a, b) {
		t.Error("two notes changed the selected schema")
	}
}

// TestTheContentDigestsAreOfWhatTheObjectsSelect holds the content digests
// the rows expect to the files the archives carry.
func TestTheContentDigestsAreOfWhatTheObjectsSelect(t *testing.T) {
	t.Parallel()
	archive, err := s3fixture.MigrationArchive()
	if err != nil {
		t.Fatal(err)
	}
	var selected []sourcecontent.File
	for name, data := range readTarGzip(t, archive) {
		selected = append(selected, sourcecontent.File{Path: strings.TrimPrefix(name, s3fixture.MigrationPath+"/"), Data: data})
	}
	slices.SortFunc(selected, func(a, b sourcecontent.File) int { return strings.Compare(a.Path, b.Path) })
	digest, err := sourcecontent.Digest(selected)
	if err != nil {
		t.Fatal(err)
	}
	if want, err := s3fixture.MigrationContent(); err != nil || digest != want {
		t.Errorf("the archive's directory digests to %s, and MigrationContent() is %s, %v", digest, want, err)
	}
	schema, err := sourcecontent.Digest([]sourcecontent.File{{Path: s3fixture.SchemaFile, Data: []byte(s3fixture.Schema)}})
	if err != nil {
		t.Fatal(err)
	}
	if want, err := s3fixture.SchemaContent(); err != nil || schema != want {
		t.Errorf("the schema digests to %s, and SchemaContent() is %s, %v", schema, want, err)
	}
}

func readZip(t *testing.T, archive []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("read the zip: %v", err)
	}
	files := map[string][]byte{}
	for _, file := range reader.File {
		opened, err := file.Open()
		if err != nil {
			t.Fatalf("open %s: %v", file.Name, err)
		}
		data, err := io.ReadAll(opened)
		_ = opened.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file.Name, err)
		}
		files[file.Name] = data
	}
	return files
}

func readTarGzip(t *testing.T, archive []byte) map[string][]byte {
	t.Helper()
	compressed, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("read the gzip: %v", err)
	}
	reader := tar.NewReader(compressed)
	files := map[string][]byte{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatalf("read the tar: %v", err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read %s: %v", header.Name, err)
		}
		files[header.Name] = data
	}
}
