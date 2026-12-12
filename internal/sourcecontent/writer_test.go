package sourcecontent_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/sourcecontent"
)

var writerFiles = []sourcecontent.File{
	{Path: "0001.up.sql", Data: []byte("one\n")},
	{Path: "nested/0002.up.sql", Data: []byte("two\r\n")},
	{Path: "nested/deeper/0003.up.sql", Data: []byte{}},
}

// plant writes files under root, as a pull would leave them.
func plant(t *testing.T, root string, files []sourcecontent.File) {
	t.Helper()
	for _, file := range files {
		target := filepath.Join(root, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, file.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// treeDigest reads every file under root back and gives their content
// digest.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	var files []sourcecontent.File
	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(root, current)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(current) // #nosec G304 -- the test's own temporary tree
		files = append(files, sourcecontent.File{Path: filepath.ToSlash(relative), Data: data})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := sourcecontent.Digest(files)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// writeAll writes files through a new Writer at destination.
func writeAll(t *testing.T, destination string, maxBytes int64, files []sourcecontent.File) *sourcecontent.Writer {
	t.Helper()
	writer, err := sourcecontent.NewWriter(destination, maxBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if err := writer.Write(file.Path, bytes.NewReader(file.Data)); err != nil {
			t.Fatal(err)
		}
	}
	return writer
}

// The digest a Writer reports is the one Digest gives the same files, and the
// destination holds exactly those files, read-only.
func TestAWriterDigestsWhatItWrote(t *testing.T) {
	t.Parallel()
	destination := filepath.Join(t.TempDir(), "source")
	writer := writeAll(t, destination, 1<<10, writerFiles)
	want, err := sourcecontent.Digest(writerFiles)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := writer.Digest(); err != nil || got != want {
		t.Fatalf("Digest() = %q, %v; want %q", got, err, want)
	}
	if got := treeDigest(t, destination); got != want {
		t.Fatalf("the destination gives %q, want %q", got, want)
	}
	info, err := os.Stat(filepath.Join(destination, "nested", "0002.up.sql"))
	if err != nil || info.Mode().Perm() != 0o440 {
		t.Fatalf("a written file is %v, %v; want mode 0440", info, err)
	}
	entries := writer.Entries()
	if len(entries) != len(writerFiles) || entries[1].Path != "nested/0002.up.sql" || entries[1].Size != 5 {
		t.Fatalf("Entries() = %+v", entries)
	}
}

// A Writer with no destination gives the same digest and writes nothing, not
// even into the working directory a relative path would name.
func TestAWriterWithNoDestinationOnlyDigests(t *testing.T) {
	working := t.TempDir()
	t.Chdir(working)
	writer := writeAll(t, "", 1<<10, writerFiles)
	want, _ := sourcecontent.Digest(writerFiles)
	if got, err := writer.Digest(); err != nil || got != want {
		t.Fatalf("Digest() = %q, %v; want %q", got, err, want)
	}
	if entries, err := os.ReadDir(working); err != nil || len(entries) != 0 {
		t.Fatalf("a Writer with no destination wrote %v, %v", entries, err)
	}
	if err := writer.Discard(); err != nil {
		t.Fatal(err)
	}
}

// stagedReader gives data in reads of at most step bytes and, before every
// read after the first, has check look at what has reached the disk.
type stagedReader struct {
	data  []byte
	step  int
	given int
	check func(given int)
}

func (r *stagedReader) Read(p []byte) (int, error) {
	if r.given == len(r.data) {
		return 0, io.EOF
	}
	if r.given > 0 {
		r.check(r.given)
	}
	n := copy(p[:min(len(p), r.step)], r.data[r.given:])
	r.given += n
	return n, nil
}

// A Writer streams: the bytes of a file reach the destination before its
// reader has given its last one, so the file is never held in memory whole.
func TestAWriterStreamsAFileToDisk(t *testing.T) {
	t.Parallel()
	destination := filepath.Join(t.TempDir(), "source")
	writer, err := sourcecontent.NewWriter(destination, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	reader := &stagedReader{data: bytes.Repeat([]byte("x"), 3<<10), step: 1 << 10, check: func(given int) {
		info, err := os.Stat(filepath.Join(destination, "schema.hcl"))
		if err != nil || info.Size() != int64(given) {
			t.Errorf("with %d bytes given the file is %v, %v; want those bytes on disk", given, info, err)
		}
		checked++
	}}
	if err := writer.Write("schema.hcl", reader); err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("looked at the disk %d times, want 2", checked)
	}
}

func TestAWriterRefusesWhatTheManifestDoesNotAdmit(t *testing.T) {
	t.Parallel()
	t.Run("an invalid path", func(t *testing.T) {
		t.Parallel()
		writer, err := sourcecontent.NewWriter(filepath.Join(t.TempDir(), "source"), 1<<10)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"../escape.sql", "/absolute.sql", "a//b.sql", "back\\slash.sql", ""} {
			if err := writer.Write(path, strings.NewReader("x")); !errors.Is(err, sourcecontent.ErrInvalidPath) {
				t.Errorf("Write(%q) = %v, want %v", path, err, sourcecontent.ErrInvalidPath)
			}
		}
	})
	t.Run("a file twice", func(t *testing.T) {
		t.Parallel()
		writer := writeAll(t, filepath.Join(t.TempDir(), "source"), 1<<10, writerFiles[:1])
		if err := writer.Write(writerFiles[0].Path, strings.NewReader("again")); !errors.Is(err, fs.ErrExist) {
			t.Fatalf("Write() of an existing file = %v, want %v", err, fs.ErrExist)
		}
	})
	t.Run("a file past the count", func(t *testing.T) {
		t.Parallel()
		writer, err := sourcecontent.NewWriter("", 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		for index := range sourcecontent.MaxFiles {
			if err := writer.Write(fmt.Sprintf("f%04d.sql", index), strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Write("one-more.sql", strings.NewReader("x")); !errors.Is(err, sourcecontent.ErrTooManyFiles) {
			t.Fatalf("Write() of file %d = %v, want %v", sourcecontent.MaxFiles+1, err, sourcecontent.ErrTooManyFiles)
		}
	})
	t.Run("a destination that holds a file", func(t *testing.T) {
		t.Parallel()
		destination := t.TempDir()
		if err := os.WriteFile(filepath.Join(destination, "left.sql"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := sourcecontent.NewWriter(destination, 1<<10); err == nil {
			t.Fatal("NewWriter() took a destination that holds a file")
		}
	})
}

// The bound counts the files together, and a file that would pass it is
// refused without a byte past it reaching the disk.
func TestAWriterWritesNothingPastItsBound(t *testing.T) {
	t.Parallel()
	destination := filepath.Join(t.TempDir(), "source")
	writer := writeAll(t, destination, 10, []sourcecontent.File{{Path: "first.sql", Data: []byte("1234")}})
	err := writer.Write("second.sql", strings.NewReader("1234567"))
	if !errors.Is(err, sourcecontent.ErrTooLarge) {
		t.Fatalf("Write() past the bound = %v, want %v", err, sourcecontent.ErrTooLarge)
	}
	info, statErr := os.Stat(filepath.Join(destination, "second.sql"))
	if statErr != nil || info.Size() != 6 {
		t.Fatalf("the refused file is %v, %v; want the 6 bytes the bound left", info, statErr)
	}
	// Exactly the bound is admitted.
	exact := writeAll(t, filepath.Join(t.TempDir(), "source"), 10, []sourcecontent.File{{Path: "ten.sql", Data: []byte("0123456789")}})
	if entries := exact.Entries(); len(entries) != 1 || entries[0].Size != 10 {
		t.Fatalf("a file of exactly the bound gives %+v", entries)
	}
}

// Discard takes away what the Writer wrote: the destination it created, or
// the files it put into an empty one it was given.
func TestDiscardLeavesNothingToRead(t *testing.T) {
	t.Parallel()
	created := filepath.Join(t.TempDir(), "source")
	if err := writeAll(t, created, 1<<10, writerFiles).Discard(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(created); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the destination the Writer created is still there: %v", err)
	}
	given := t.TempDir()
	if err := writeAll(t, given, 1<<10, writerFiles).Discard(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(given); err != nil || len(entries) != 0 {
		t.Fatalf("the destination the Writer was given holds %v, %v", entries, err)
	}
}

// MoveTree leaves the root without a file and the destination with all of
// them.
func TestMoveTreeMovesEveryFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	plant(t, root, writerFiles)
	destination := filepath.Join(t.TempDir(), "source")
	writer, err := sourcecontent.NewWriter(destination, 1<<10)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourcecontent.MoveTree(root, writer); err != nil {
		t.Fatal(err)
	}
	want, _ := sourcecontent.Digest(writerFiles)
	if got, err := writer.Digest(); err != nil || got != want {
		t.Fatalf("Digest() = %q, %v; want %q", got, err, want)
	}
	left := 0
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			left++
		}
		return err
	})
	if left != 0 {
		t.Fatalf("the root still holds %d files", left)
	}
}

func TestMoveTreeRefusesWhatIsNotASourceTree(t *testing.T) {
	t.Parallel()
	newWriter := func(t *testing.T) *sourcecontent.Writer {
		t.Helper()
		writer, err := sourcecontent.NewWriter(filepath.Join(t.TempDir(), "source"), 1<<10)
		if err != nil {
			t.Fatal(err)
		}
		return writer
	}
	t.Run("a link", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		plant(t, root, writerFiles[:1])
		if err := os.Symlink("0001.up.sql", filepath.Join(root, "link.sql")); err != nil {
			t.Fatal(err)
		}
		if err := sourcecontent.MoveTree(root, newWriter(t)); !errors.Is(err, sourcecontent.ErrNotRegular) {
			t.Fatalf("MoveTree() = %v, want the link refused", err)
		}
		if err := sourcecontent.MoveFile(filepath.Join(root, "link.sql"), "schema.hcl", newWriter(t)); !errors.Is(err, sourcecontent.ErrNotRegular) {
			t.Fatalf("MoveFile() = %v, want the link refused", err)
		}
	})
	t.Run("an empty tree", func(t *testing.T) {
		t.Parallel()
		if err := sourcecontent.MoveTree(t.TempDir(), newWriter(t)); !errors.Is(err, sourcecontent.ErrEmpty) {
			t.Fatalf("MoveTree() of an empty directory = %v, want %v", err, sourcecontent.ErrEmpty)
		}
	})
	t.Run("more than the bound", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		plant(t, root, writerFiles)
		writer, err := sourcecontent.NewWriter(filepath.Join(t.TempDir(), "source"), 8)
		if err != nil {
			t.Fatal(err)
		}
		if err := sourcecontent.MoveTree(root, writer); !errors.Is(err, sourcecontent.ErrTooLarge) {
			t.Fatalf("MoveTree() past the bound = %v, want %v", err, sourcecontent.ErrTooLarge)
		}
	})
}

// MoveFile writes a pulled schema file under the name the source gives it.
func TestMoveFileNamesTheFile(t *testing.T) {
	t.Parallel()
	pulled := filepath.Join(t.TempDir(), "pulled")
	if err := os.WriteFile(pulled, []byte("table \"orders\" {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "source")
	writer, err := sourcecontent.NewWriter(destination, 1<<10)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourcecontent.MoveFile(pulled, "schema.hcl", writer); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(pulled); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the pulled file is still there: %v", err)
	}
	want, _ := sourcecontent.Digest([]sourcecontent.File{{Path: "schema.hcl", Data: []byte("table \"orders\" {}\n")}})
	if got, err := writer.Digest(); err != nil || got != want {
		t.Fatalf("Digest() = %q, %v; want %q", got, err, want)
	}
}
