// Package s3fixture is what the s3-sources acceptance phase stores in MinIO,
// the client it stores it with, and the reader of MinIO's request trace that
// shows what reached the server.
//
// Every object is built with fixed times, owners and modes, so the same
// definition gives the same bytes and the same object digest on every run.
package s3fixture

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/stokaro/ptah-operator/internal/s3source"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
)

// MaxObjectBytes is the most an S3 source's object may hold.
const MaxObjectBytes = s3source.MaxDownloadBytes

// The names the objects select.
const (
	// SchemaFile is the name a schema stored as one file is given.
	SchemaFile = "schema.sql"
	// MigrationPath is the migration directory inside the gzip tar.
	MigrationPath = "orders-1.0/db/migrations"
	// SchemaInZip is the schema inside every zip; nothing else in a zip is
	// selected.
	SchemaInZip = "app-1.0/db/schema.sql"
)

// archiveTime is every entry's time, so a rebuild gives the same bytes.
var archiveTime = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// Schema is the desired schema every schema object carries.
const Schema = "CREATE TABLE e2e_s3_items (\n  id bigint NOT NULL PRIMARY KEY,\n  name text NOT NULL\n);\n"

// SchemaRewritten is what the phase writes over the schema's key while its
// plan waits for review: another schema, which no plan may read.
const SchemaRewritten = "CREATE TABLE e2e_s3_rewritten (\n  id bigint NOT NULL PRIMARY KEY\n);\n"

// MigrationFiles is the migration directory the first archive carries.
var MigrationFiles = map[string]string{
	"0000000001_create_s3_parts.up.sql":   "CREATE TABLE e2e_s3_parts (\n    id INTEGER PRIMARY KEY,\n    name TEXT NOT NULL\n);\n",
	"0000000001_create_s3_parts.down.sql": "DROP TABLE e2e_s3_parts;\n",
	"0000000002_add_s3_sku.up.sql":        "ALTER TABLE e2e_s3_parts ADD COLUMN sku TEXT;\n",
	"0000000002_add_s3_sku.down.sql":      "ALTER TABLE e2e_s3_parts DROP COLUMN sku;\n",
}

// MigrationRewrittenFile is the migration the archive written over the first
// one adds; a history that applied it read the wrong version.
const MigrationRewrittenFile = "0000000003_add_s3_rewritten.up.sql"

// entry is one member of an archive.
type entry struct {
	name   string
	data   []byte
	stored bool
}

// MigrationArchive is the gzip tar of the migration directory.
func MigrationArchive() ([]byte, error) {
	return tarGzip(migrationEntries(MigrationFiles))
}

// MigrationArchiveRewritten is the archive the phase writes over the first
// one's key while its plan waits for review: the same directory with a third
// migration.
func MigrationArchiveRewritten() ([]byte, error) {
	files := make(map[string]string, len(MigrationFiles)+1)
	for name, data := range MigrationFiles {
		files[name] = data
	}
	files[MigrationRewrittenFile] = "ALTER TABLE e2e_s3_parts ADD COLUMN rewritten TEXT;\n"
	return tarGzip(migrationEntries(files))
}

func migrationEntries(files map[string]string) []entry {
	entries := make([]entry, 0, len(files))
	for _, name := range sortedNames(files) {
		entries = append(entries, entry{name: MigrationPath + "/" + name, data: []byte(files[name])})
	}
	return entries
}

// SchemaZip is a zip of the schema at SchemaInZip beside a note no source
// selects. Two notes give two objects whose selected file is the same.
func SchemaZip(note string) ([]byte, error) {
	return zipArchive([]entry{{name: SchemaInZip, data: []byte(Schema)}, {name: "app-1.0/README", data: []byte(note + "\n")}})
}

// SchemaZipOfSize is a zip of exactly size bytes: the schema at SchemaInZip,
// and padding stored uncompressed outside the selected path, so the selection
// stays one small file whatever the object's size.
func SchemaZipOfSize(size int) ([]byte, error) {
	build := func(padding int) ([]byte, error) {
		return zipArchive([]entry{
			{name: SchemaInZip, data: []byte(Schema)},
			{name: "app-1.0/padding.bin", data: make([]byte, padding), stored: true},
		})
	}
	// A stored entry adds its bytes and nothing else, so the archive grows
	// one byte for each byte of padding.
	empty, err := build(0)
	if err != nil {
		return nil, err
	}
	if size < len(empty) {
		return nil, fmt.Errorf("a zip of the schema takes %d bytes, more than %d", len(empty), size)
	}
	archive, err := build(size - len(empty))
	if err != nil {
		return nil, err
	}
	if len(archive) != size {
		return nil, fmt.Errorf("the zip holds %d bytes, not %d", len(archive), size)
	}
	return archive, nil
}

// Digest is the object digest of bytes: what a spec pins.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// SchemaContent is the content digest of the schema as the operator binds
// it: one file, by its own name, whether it is stored as the object or
// selected from a zip.
func SchemaContent() (string, error) {
	return sourcecontent.Digest([]sourcecontent.File{{Path: SchemaFile, Data: []byte(Schema)}})
}

// MigrationContent is the content digest of the first archive's migration
// directory.
func MigrationContent() (string, error) {
	files := make([]sourcecontent.File, 0, len(MigrationFiles))
	for _, name := range sortedNames(MigrationFiles) {
		files = append(files, sourcecontent.File{Path: name, Data: []byte(MigrationFiles[name])})
	}
	return sourcecontent.Digest(files)
}

func tarGzip(entries []entry) ([]byte, error) {
	var out bytes.Buffer
	compressed, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	compressed.ModTime = archiveTime
	archive := tar.NewWriter(compressed)
	for _, each := range entries {
		header := &tar.Header{
			Name: each.name, ModTime: archiveTime, Mode: 0o644, Format: tar.FormatPAX, Typeflag: tar.TypeReg, Size: int64(len(each.data)),
		}
		if err := archive.WriteHeader(header); err != nil {
			return nil, fmt.Errorf("write %s: %w", each.name, err)
		}
		if _, err := archive.Write(each.data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := compressed.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func zipArchive(entries []entry) ([]byte, error) {
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, each := range entries {
		method := zip.Deflate
		if each.stored {
			method = zip.Store
		}
		writer, err := archive.CreateHeader(&zip.FileHeader{Name: each.name, Method: method, Modified: archiveTime})
		if err != nil {
			return nil, err
		}
		if _, err := writer.Write(each.data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func sortedNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
