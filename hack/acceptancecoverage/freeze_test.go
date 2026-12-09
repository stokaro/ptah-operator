package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

type frozenFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	// UnpinnedFields names the members the digest leaves out. The only one
	// allowed is lastVerified in support/kubernetes.json: the scheduled
	// updater moves that date every three weeks when nothing else changes,
	// and qualification measures the minors and images, not the day someone
	// last confirmed them.
	UnpinnedFields []string `json:"unpinnedFields,omitempty"`
}

const unpinnedManifest = "support/kubernetes.json"

// lastVerifiedLine is the one line of support/kubernetes.json whose value the
// digest leaves out: a top-level member, at the indentation the updater
// writes, holding a date and followed by more members.
var lastVerifiedLine = regexp.MustCompile(`(?m)^  "lastVerified": "[0-9]{4}-[0-9]{2}-[0-9]{2}",$`)

// frozenDigest is the SHA-256 the freeze records for entry: the file's bytes,
// or for an entry that unpins lastVerified, the bytes with that date replaced
// by the empty string. support/qualification/probes/profile_lab.py computes
// the same digest.
func frozenDigest(entry frozenFile, content []byte) (string, error) {
	switch {
	case len(entry.UnpinnedFields) == 0:
	case entry.Path == unpinnedManifest && slices.Equal(entry.UnpinnedFields, []string{"lastVerified"}):
		if bytes.Count(content, []byte(`"lastVerified"`)) != 1 || len(lastVerifiedLine.FindAllIndex(content, -1)) != 1 {
			return "", fmt.Errorf("%s must hold lastVerified once, as a top-level date line, for the freeze to leave it out", entry.Path)
		}
		content = lastVerifiedLine.ReplaceAll(content, []byte(`  "lastVerified": "",`))
	default:
		return "", fmt.Errorf("%s: the freeze may leave out only lastVerified of %s, not %q", entry.Path, unpinnedManifest, entry.UnpinnedFields)
	}
	return fmt.Sprintf("%x", sha256.Sum256(content)), nil
}

type qualificationFreeze struct {
	SourceFiles      []frozenFile `json:"sourceFiles"`
	FunctionalMatrix frozenFile   `json:"functionalMatrix"`
}

// The acceptance record is not an input: qualification fills it, and the
// targets it restates are frozen here through the profile.
var frozenInputs = []string{
	"support/qualification/0.2.0.md",
	"support/qualification/0.2.0-coverage.md",
	"support/qualification/0.2.0-monitoring.yaml",
	"support/qualification/kindnet/Dockerfile",
	"support/qualification/kindnet/pending-pod.patch",
	"support/qualification/kindnet/pending_pod_test.go.txt",
	"support/qualification/kindnet/README.md",
	"support/kubernetes.json",
	"support/e2e-suites.json",
	"support/ptah.json",
	"docs/site/src/content/docs/support/databases.md",
}

// Keep the declared input inventory independent of the freeze: deleting a row
// must not turn an unchecked requirement into a passing hash verification.
func verifyQualificationFreeze(files fs.FS, freeze qualificationFreeze) error {
	if len(freeze.SourceFiles) != len(frozenInputs) {
		return fmt.Errorf("freeze has %d source files, require %d", len(freeze.SourceFiles), len(frozenInputs))
	}
	seen := map[string]bool{}
	for _, entry := range freeze.SourceFiles {
		if !slices.Contains(frozenInputs, entry.Path) || seen[entry.Path] {
			return fmt.Errorf("unexpected or repeated frozen input %q", entry.Path)
		}
		seen[entry.Path] = true
	}
	if freeze.FunctionalMatrix.Path != "support/qualification/0.2.0-functional-matrix.md" {
		return fmt.Errorf("freeze must include the functional matrix")
	}
	for _, entry := range append(slices.Clone(freeze.SourceFiles), freeze.FunctionalMatrix) {
		content, err := fs.ReadFile(files, entry.Path)
		if err != nil {
			return err
		}
		actual, err := frozenDigest(entry, content)
		if err != nil {
			return err
		}
		if actual != entry.SHA256 {
			return fmt.Errorf("%s differs from its qualification freeze: got %s, want %s; preserve the prior freeze and record a new revision before qualification", entry.Path, actual, entry.SHA256)
		}
	}
	return nil
}

func TestQualificationFreezeMatchesCurrentInputs(t *testing.T) {
	files := os.DirFS(repositoryRoot)
	raw, err := fs.ReadFile(files, "support/qualification/0.2.0-freeze.json")
	if err != nil {
		t.Fatal(err)
	}
	var freeze qualificationFreeze
	if err := json.Unmarshal(raw, &freeze); err != nil {
		t.Fatal(err)
	}
	if err := verifyQualificationFreeze(files, freeze); err != nil {
		t.Fatal(err)
	}
	table, err := buildCoverage(repositoryRoot, "edge")
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := fs.ReadFile(files, freeze.FunctionalMatrix.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(matrix) != table.markdown() {
		t.Fatal("frozen functional matrix differs from current coverage; regenerate it and revise the freeze before qualification")
	}
}

func TestQualificationFreezeRejectsChangedOrMissingEvidence(t *testing.T) {
	fixture := func() (fstest.MapFS, qualificationFreeze) {
		files := fstest.MapFS{}
		freeze := qualificationFreeze{}
		for _, path := range append(slices.Clone(frozenInputs), "support/qualification/0.2.0-functional-matrix.md") {
			files[path] = &fstest.MapFile{Data: []byte(path)}
			entry := frozenFile{Path: path, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(path)))}
			if strings.HasSuffix(path, "-matrix.md") {
				freeze.FunctionalMatrix = entry
			} else {
				freeze.SourceFiles = append(freeze.SourceFiles, entry)
			}
		}
		return files, freeze
	}
	files, freeze := fixture()
	if err := verifyQualificationFreeze(files, freeze); err != nil {
		t.Fatal(err)
	}
	for _, path := range append(slices.Clone(frozenInputs), freeze.FunctionalMatrix.Path) {
		t.Run(path, func(t *testing.T) {
			files, freeze := fixture()
			files[path].Data = []byte("changed requirement")
			if err := verifyQualificationFreeze(files, freeze); err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("changed input accepted or misidentified: %v", err)
			}
			delete(files, path)
			if err := verifyQualificationFreeze(files, freeze); err == nil {
				t.Fatal("missing input accepted")
			}
		})
	}
	for name, mutate := range map[string]func(*qualificationFreeze){
		"empty inventory": func(f *qualificationFreeze) { f.SourceFiles = nil },
		"omitted row":     func(f *qualificationFreeze) { f.SourceFiles = f.SourceFiles[1:] },
		"duplicate row":   func(f *qualificationFreeze) { f.SourceFiles[0] = f.SourceFiles[1] },
		"unexpected row":  func(f *qualificationFreeze) { f.SourceFiles[0].Path = "other.md" },
		"missing matrix":  func(f *qualificationFreeze) { f.FunctionalMatrix = frozenFile{} },
	} {
		t.Run(name, func(t *testing.T) {
			files, freeze := fixture()
			mutate(&freeze)
			if err := verifyQualificationFreeze(files, freeze); err == nil {
				t.Fatal("incomplete freeze accepted")
			}
		})
	}
}

const manifestFixture = `{
  "schemaVersion": 1,
  "lastVerified": "2026-12-08",
  "kindVersion": "v0.33.0",
  "releases": [
    {
      "minor": "1.37"
    }
  ]
}
`

// The freeze leaves out the date the updater moves on its own and nothing
// else: a changed date matches, any other change to the manifest does not, and
// no other file or member can be unpinned.
func TestQualificationFreezeLeavesOutOnlyLastVerified(t *testing.T) {
	manifest := func(content string) (fstest.MapFS, frozenFile) {
		files := fstest.MapFS{unpinnedManifest: &fstest.MapFile{Data: []byte(content)}}
		entry := frozenFile{Path: unpinnedManifest, UnpinnedFields: []string{"lastVerified"}}
		digest, err := frozenDigest(entry, []byte(manifestFixture))
		if err != nil {
			t.Fatal(err)
		}
		entry.SHA256 = digest
		return files, entry
	}
	verify := func(files fstest.MapFS, entry frozenFile) error {
		content, err := fs.ReadFile(files, entry.Path)
		if err != nil {
			return err
		}
		digest, err := frozenDigest(entry, content)
		if err != nil {
			return err
		}
		if digest != entry.SHA256 {
			return fmt.Errorf("%s differs from its qualification freeze", entry.Path)
		}
		return nil
	}

	whole := fmt.Sprintf("%x", sha256.Sum256([]byte(manifestFixture)))
	if digest, _ := frozenDigest(frozenFile{Path: unpinnedManifest, UnpinnedFields: []string{"lastVerified"}}, []byte(manifestFixture)); digest == whole {
		t.Fatal("the digest that leaves out lastVerified equals the digest of the whole file")
	}
	for name, content := range map[string]string{
		"unchanged":    manifestFixture,
		"another date": strings.Replace(manifestFixture, "2026-12-08", "2026-12-29", 1),
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if err := verify(manifest(content)); err != nil {
				t.Fatal(err)
			}
		})
	}
	for name, content := range map[string]string{
		"another kind version":   strings.Replace(manifestFixture, "v0.33.0", "v0.34.0", 1),
		"another minor":          strings.Replace(manifestFixture, `"1.37"`, `"1.38"`, 1),
		"no lastVerified":        strings.Replace(manifestFixture, "  \"lastVerified\": \"2026-12-08\",\n", "", 1),
		"lastVerified twice":     strings.Replace(manifestFixture, "  \"kindVersion\"", "  \"lastVerified\": \"2026-12-08\",\n  \"kindVersion\"", 1),
		"lastVerified nested":    strings.Replace(manifestFixture, "      \"minor\": \"1.37\"", "      \"lastVerified\": \"2026-12-08\",\n      \"minor\": \"1.37\"", 1),
		"lastVerified not dated": strings.Replace(manifestFixture, "2026-12-08", "recently", 1),
		"reformatted":            strings.ReplaceAll(manifestFixture, "\n  ", "\n    "),
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if err := verify(manifest(content)); err == nil || !strings.Contains(err.Error(), unpinnedManifest) {
				t.Fatalf("changed manifest accepted or misidentified: %v", err)
			}
		})
	}
	t.Run("an entry that unpins nothing pins the date", func(t *testing.T) {
		files := fstest.MapFS{unpinnedManifest: &fstest.MapFile{Data: []byte(strings.Replace(manifestFixture, "2026-12-08", "2026-12-29", 1))}}
		if err := verify(files, frozenFile{Path: unpinnedManifest, SHA256: whole}); err == nil {
			t.Fatal("a whole-file digest accepted a moved date")
		}
	})
	for name, entry := range map[string]frozenFile{
		"another file":          {Path: "support/ptah.json", UnpinnedFields: []string{"lastVerified"}},
		"another member":        {Path: unpinnedManifest, UnpinnedFields: []string{"kindVersion"}},
		"a second member":       {Path: unpinnedManifest, UnpinnedFields: []string{"lastVerified", "kindVersion"}},
		"lastVerified repeated": {Path: unpinnedManifest, UnpinnedFields: []string{"lastVerified", "lastVerified"}},
		"an empty member name":  {Path: unpinnedManifest, UnpinnedFields: []string{""}},
		"the functional matrix": {Path: "support/qualification/0.2.0-functional-matrix.md", UnpinnedFields: []string{"lastVerified"}},
	} {
		t.Run("refuses unpinning "+name, func(t *testing.T) {
			if _, err := frozenDigest(entry, []byte(manifestFixture)); err == nil {
				t.Fatalf("freeze unpinned %q of %s", entry.UnpinnedFields, entry.Path)
			}
		})
	}
	t.Run("the verifier refuses an unpinned entry it does not allow", func(t *testing.T) {
		files := fstest.MapFS{}
		freeze := qualificationFreeze{}
		for _, path := range append(slices.Clone(frozenInputs), "support/qualification/0.2.0-functional-matrix.md") {
			files[path] = &fstest.MapFile{Data: []byte(path)}
			entry := frozenFile{Path: path, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(path)))}
			if strings.HasSuffix(path, "-matrix.md") {
				freeze.FunctionalMatrix = entry
			} else {
				freeze.SourceFiles = append(freeze.SourceFiles, entry)
			}
		}
		if err := verifyQualificationFreeze(files, freeze); err != nil {
			t.Fatal(err)
		}
		freeze.SourceFiles[0].UnpinnedFields = []string{"lastVerified"}
		if err := verifyQualificationFreeze(files, freeze); err == nil || !strings.Contains(err.Error(), freeze.SourceFiles[0].Path) {
			t.Fatalf("unpinned %s accepted or misidentified: %v", freeze.SourceFiles[0].Path, err)
		}
	})
}
