package sourcecontent_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/sourcecontent"
)

func entriesOf(files []sourcecontent.File) []sourcecontent.Entry {
	entries := make([]sourcecontent.Entry, len(files))
	for i, file := range files {
		sum := sha256.Sum256(file.Data)
		entries[i] = sourcecontent.Entry{Path: file.Path, Size: int64(len(file.Data)), SHA256: hex.EncodeToString(sum[:])}
	}
	return entries
}

// A report that lists its files without their bytes gives the digest the
// files give, on every shared case.
func TestDigestOfEntriesMatchesEveryCase(t *testing.T) {
	t.Parallel()
	cases := readFixtures(t)
	for _, c := range append(append([]fixtureCase(nil), cases.Accepted...), cases.Generated...) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			digest, err := sourcecontent.DigestOfEntries(entriesOf(c.files(t)))
			if err != nil || digest != c.Digest {
				t.Fatalf("DigestOfEntries() = %q, %v; want %q", digest, err, c.Digest)
			}
		})
	}
	refusals := map[string]error{
		"empty":          sourcecontent.ErrEmpty,
		"too-many-files": sourcecontent.ErrTooManyFiles,
		"invalid-path":   sourcecontent.ErrInvalidPath,
		"duplicate":      sourcecontent.ErrDuplicate,
		"path-conflict":  sourcecontent.ErrPathConflict,
	}
	for _, c := range cases.Refused {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			if digest, err := sourcecontent.DigestOfEntries(entriesOf(c.files(t))); !errors.Is(err, refusals[c.Refusal]) || digest != "" {
				t.Fatalf("DigestOfEntries() = %q, %v; want %v", digest, err, refusals[c.Refusal])
			}
		})
	}
}

func TestDigestOfEntriesRefusesAMalformedLine(t *testing.T) {
	t.Parallel()
	valid := strings.Repeat("a", 64)
	for name, entry := range map[string]sourcecontent.Entry{
		"negative size":     {Path: "a.sql", Size: -1, SHA256: valid},
		"uppercase digest":  {Path: "a.sql", Size: 1, SHA256: strings.Repeat("A", 64)},
		"short digest":      {Path: "a.sql", Size: 1, SHA256: valid[:63]},
		"non-hex digest":    {Path: "a.sql", Size: 1, SHA256: strings.Repeat("g", 64)},
		"digest with space": {Path: "a.sql", Size: 1, SHA256: valid[:63] + " "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := sourcecontent.DigestOfEntries([]sourcecontent.Entry{entry}); !errors.Is(err, sourcecontent.ErrInvalidEntry) {
				t.Fatalf("DigestOfEntries() = %v, want %v", err, sourcecontent.ErrInvalidEntry)
			}
		})
	}
}
