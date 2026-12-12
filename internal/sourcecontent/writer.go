package sourcecontent

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// ErrTooLarge refuses files that hold more than a Writer's bound together.
var ErrTooLarge = errors.New("source files hold more than the bound")

// ErrNotRegular refuses a tree that holds anything but directories and
// regular files.
var ErrNotRegular = errors.New("source tree holds something other than a regular file or a directory")

// A Writer creates the files of one source as it reads them, and records the
// manifest line of each from the bytes it wrote. No file is held in memory,
// and the digest names exactly the bytes a later reader of the destination
// finds. A Writer with no destination writes nothing and only records the
// lines, for a reader that needs the digest and not the files.
//
// The caller compares the digest with the one it is held to and calls Discard
// when the two differ or anything else failed: until then the destination
// holds files no digest has vouched for.
type Writer struct {
	destination string
	created     bool
	maxBytes    int64
	written     int64
	entries     []Entry
}

// NewWriter returns a Writer that creates files under destination, which has
// to be empty or absent, and refuses more than maxBytes of file content
// together. With destination "", it writes nothing.
func NewWriter(destination string, maxBytes int64) (*Writer, error) {
	w := &Writer{destination: destination, maxBytes: maxBytes}
	if destination == "" {
		return w, nil
	}
	if _, err := os.Lstat(destination); errors.Is(err, fs.ErrNotExist) {
		w.created = true
	}
	if err := os.MkdirAll(destination, 0o750); err != nil {
		return nil, fmt.Errorf("create %s: %w", destination, err)
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", destination, err)
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("%s is not empty", destination)
	}
	return w, nil
}

// Write creates the file at path, relative and slash-separated, from what
// content holds, and records its manifest line. It refuses a path the
// manifest does not admit, a file past MaxFiles, a file that already exists,
// and content past the Writer's bound, of which it writes nothing: the byte
// that shows content is larger is read and dropped. Content that holds less
// is read to its end, so a reader that checks what it read on the way, as an
// archive entry's does, has checked it.
func (w *Writer) Write(path string, content io.Reader) error {
	if err := validPath(path); err != nil {
		return err
	}
	if len(w.entries) == MaxFiles {
		return fmt.Errorf("%w: more than %d", ErrTooManyFiles, MaxFiles)
	}
	sum := sha256.New()
	var out io.Writer = sum
	var file *os.File
	if w.destination != "" {
		target := filepath.Join(w.destination, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return fmt.Errorf("create the directory of %s: %w", path, err)
		}
		created, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o440) // #nosec G304 -- a checked relative path under the Writer's own destination
		if err != nil {
			return fmt.Errorf("create %s: %w", path, err)
		}
		file = created
		out = io.MultiWriter(file, sum)
	}
	size, err := w.copy(out, content)
	if file != nil {
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	w.entries = append(w.entries, Entry{Path: path, Size: size, SHA256: hex.EncodeToString(sum.Sum(nil))})
	return nil
}

// copy copies content to out within what the bound leaves, and reports how
// much it copied. It never writes past the bound: the one byte read past it
// only shows that content is larger.
func (w *Writer) copy(out io.Writer, content io.Reader) (int64, error) {
	left := w.maxBytes - w.written
	copied, err := io.Copy(out, io.LimitReader(content, left))
	w.written += copied
	if err != nil {
		return copied, err
	}
	var next [1]byte
	read, err := io.ReadFull(content, next[:])
	switch {
	case read > 0:
		return copied, fmt.Errorf("%w: more than %d bytes", ErrTooLarge, w.maxBytes)
	case errors.Is(err, io.EOF):
		return copied, nil
	default:
		return copied, err
	}
}

// Entries returns the manifest line of every file written so far, in the
// order they were written.
func (w *Writer) Entries() []Entry { return slices.Clone(w.entries) }

// Digest returns the content digest of the files written, refusing a set the
// manifest rules do not admit.
func (w *Writer) Digest() (string, error) { return DigestOfEntries(w.entries) }

// Discard removes everything the Writer wrote, and the destination itself if
// the Writer created it, so a refused source leaves nothing a later reader
// could take for the files.
func (w *Writer) Discard() error {
	if w.destination == "" {
		return nil
	}
	if w.created {
		return os.RemoveAll(w.destination)
	}
	entries, err := os.ReadDir(w.destination)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(w.destination, entry.Name())))
	}
	return errors.Join(errs...)
}

// MoveTree writes every file under root to w, with its path relative to root,
// and removes each from root once it is written, so root and w's destination
// together never hold more than one copy of the files and the one being
// written. It refuses a symbolic link, a device or any other entry that is
// not a regular file or a directory, more than MaxFiles files, more than w's
// bound, and a tree with no file. A tree Ptah wrote is moved this way, so the
// bytes an operation reads are the ones that gave the digest.
func MoveTree(root string, w *Writer) error {
	moved := 0
	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, current)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%w: %q", ErrNotRegular, relative)
		}
		if err := move(current, relative, w); err != nil {
			return err
		}
		moved++
		return nil
	})
	if err != nil {
		return err
	}
	if moved == 0 {
		return ErrEmpty
	}
	return nil
}

// MoveFile writes the one regular file at file to w as the source file name,
// and removes it once it is written. It refuses a symbolic link.
func MoveFile(file, name string, w *Writer) error {
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q", ErrNotRegular, name)
	}
	return move(file, name, w)
}

func move(file, name string, w *Writer) error {
	opened, err := os.Open(file) // #nosec G304 -- a file the caller's own pull wrote
	if err != nil {
		return fmt.Errorf("read %q: %w", name, err)
	}
	err = w.Write(name, opened)
	_ = opened.Close()
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return fmt.Errorf("remove %q once written: %w", name, err)
	}
	return nil
}
