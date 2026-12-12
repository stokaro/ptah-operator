package sourcearchive_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/stokaro/ptah-operator/internal/sourcearchive"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
)

// stream runs Stream with sink over object.
func stream(object []byte, o sourcearchive.Options, sink sourcearchive.Sink) error {
	return sourcearchive.Stream(bytes.NewReader(object), int64(len(object)), o, sink)
}

// Stream refuses every object Read refuses, in Read's words, whether the sink
// reads a file to its end or reads none of it: what the sink leaves unread is
// read for the archive's own checks, the zip CRC among them.
func TestStream_FailurePath(t *testing.T) {
	sinks := map[string]sourcearchive.Sink{
		"a sink that reads nothing": func(string, io.Reader) error { return nil },
		"a sink that reads a byte at a time": func(_ string, content io.Reader) error {
			_, err := io.Copy(io.Discard, iotest.OneByteReader(content))
			return err
		},
	}
	for _, test := range failureCases(t) {
		for name, sink := range sinks {
			t.Run(test.name+"/"+name, func(t *testing.T) {
				refusedAs(t, stream(test.object, test.options, sink), test.is, test.says)
			})
		}
	}
}

// What the sink returns is what Stream returns, and is not reported as the
// archive's failure.
func TestStream_ReturnsTheSinkErrorAsItIs(t *testing.T) {
	t.Parallel()
	failed := errors.New("no space left on the volume")
	for name, test := range map[string]struct {
		object  []byte
		options sourcearchive.Options
	}{
		"tar.gz": {object: tarGzip(t, packed...), options: withFormat(migrations, sourcearchive.FormatTarGzip)},
		"zip":    {object: zipOf(t, packed...), options: withFormat(migrations, sourcearchive.FormatZip)},
		"file": {object: []byte("table \"orders\" {}\n"),
			options: sourcearchive.Options{Format: sourcearchive.FormatFile, Path: "schema.hcl", Kind: sourcearchive.File}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := stream(test.object, test.options, func(_ string, content io.Reader) error {
				_, _ = io.CopyN(io.Discard, content, 1)
				return failed
			})
			if err != failed { // the sink's own error, not one that wraps it
				t.Fatalf("Stream() = %v, want the sink's %v as it is", err, failed)
			}
		})
	}
}

// Stream hands a file over as it reads it, before it has seen the rest of the
// object, so a refusal can follow files the sink has already taken.
func TestStream_ARefusalCanFollowATakenFile(t *testing.T) {
	t.Parallel()
	good := entry{name: "db/migrations/0001_a.sql", data: "a"}
	object := tarGzip(t, good, entry{name: "db/migrations/0002_b.sql", typeflag: tar.TypeSymlink})
	var taken []string
	err := stream(object, withFormat(migrations, sourcearchive.FormatTarGzip), func(path string, content io.Reader) error {
		taken = append(taken, path)
		_, err := io.Copy(io.Discard, content)
		return err
	})
	refusedAs(t, err, sourcearchive.ErrEntryType, `.*is a symbolic link`)
	if len(taken) != 1 || taken[0] != "0001_a.sql" {
		t.Fatalf("the sink took %q before the refusal, want the one file before the link", taken)
	}
}

// A sink that writes the files gives the content digest Read's files give.
func TestStream_WritesWhatReadReads(t *testing.T) {
	t.Parallel()
	for _, format := range []sourcearchive.Format{sourcearchive.FormatTarGzip, sourcearchive.FormatZip} {
		t.Run(string(format), func(t *testing.T) {
			t.Parallel()
			object := tarGzip(t, packed...)
			if format == sourcearchive.FormatZip {
				object = zipOf(t, packed...)
			}
			options := withFormat(migrations, format)
			files, err := read(object, options)
			must(t, err)
			want, err := sourcecontent.Digest(files)
			must(t, err)
			writer, err := sourcecontent.NewWriter(t.TempDir(), sourcearchive.MaxSelectedBytes)
			must(t, err)
			must(t, stream(object, options, writer.Write))
			if got, err := writer.Digest(); err != nil || got != want {
				t.Fatalf("the written files give %q, %v; want %q", got, err, want)
			}
		})
	}
}
