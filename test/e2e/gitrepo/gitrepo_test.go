package gitrepo_test

import (
	"testing"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/stokaro/ptah-operator/test/e2e/gitrepo"
)

func TestParseSpecRefusesRefsToNothing(t *testing.T) {
	t.Parallel()
	for name, spec := range map[string]string{
		"no commit":        `{"commits": [], "branches": {"main": 0}}`,
		"no main":          `{"commits": [{"message": "m", "files": {"a": "b"}}], "branches": {"dev": 0}}`,
		"a branch too far": `{"commits": [{"message": "m", "files": {"a": "b"}}], "branches": {"main": 1}}`,
		"a negative tag":   `{"commits": [{"message": "m", "files": {"a": "b"}}], "branches": {"main": 0}, "tags": {"v": -1}}`,
		"not JSON":         `commits`,
	} {
		if _, err := gitrepo.ParseSpec([]byte(spec)); err == nil {
			t.Errorf("ParseSpec accepted %s", name)
		}
	}
	spec, err := gitrepo.ParseSpec([]byte(`{"commits": [{"message": "m", "files": {"../a": "b"}}], "branches": {"main": 0}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitrepo.Build(spec); err == nil {
		t.Error("Build wrote a file outside the tree")
	}
}

// A submodule is a link in the tree to a commit of another repository, which
// is what Ptah must find at a selected path to refuse it.
func TestBuildWritesASubmoduleAsALink(t *testing.T) {
	t.Parallel()
	linked := "0123456789abcdef0123456789abcdef01234567"
	spec, err := gitrepo.ParseSpec([]byte(`{"commits": [{"message": "m", "files": {"db/schema.sql": "x"}, ` +
		`"submodules": {"db/vendor": "` + linked + `"}}], "branches": {"main": 0}}`))
	if err != nil {
		t.Fatal(err)
	}
	built, err := gitrepo.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := object.GetCommit(built.Storage(), built.Commit(0))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	entry, err := tree.FindEntry("db/vendor")
	if err != nil || entry.Mode != filemode.Submodule || entry.Hash.String() != linked {
		t.Fatalf("db/vendor = %+v, %v; want a submodule linking to %s", entry, err, linked)
	}
	for name, document := range map[string]string{
		"a link to no commit id":   `{"commits": [{"message": "m", "files": {"a": "b"}, "submodules": {"v": "main"}}], "branches": {"main": 0}}`,
		"a file and a link at one": `{"commits": [{"message": "m", "files": {"v": "b"}, "submodules": {"v": "` + linked + `"}}], "branches": {"main": 0}}`,
	} {
		spec, err := gitrepo.ParseSpec([]byte(document))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gitrepo.Build(spec); err == nil {
			t.Errorf("Build accepted %s", name)
		}
	}
}

// Generated files have exactly the count and the sizes the spec gives, differ
// from one another, and land in the tree beside the files spelled out.
func TestBuildWritesGeneratedFiles(t *testing.T) {
	t.Parallel()
	spec, err := gitrepo.ParseSpec([]byte(`{"commits": [{"message": "m", "files": {"db/schema.sql": "x"}, ` +
		`"generated": [{"directory": "db/bound", "count": 3, "size": 100, "last": 101}]}], "branches": {"main": 0}}`))
	if err != nil {
		t.Fatal(err)
	}
	files, err := spec.Commits[0].Generated[0].Files()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for name, size := range map[string]int{
		"db/bound/0000000001_generated.up.sql": 100,
		"db/bound/0000000002_generated.up.sql": 100,
		"db/bound/0000000003_generated.up.sql": 101,
	} {
		content, ok := files[name]
		if !ok || len(content) != size || seen[content] {
			t.Errorf("%s: %d bytes, present %t, a repeat %t; want %d bytes of its own", name, len(content), ok, seen[content], size)
		}
		seen[content] = true
	}
	if len(files) != 3 {
		t.Errorf("generated %d files, want 3", len(files))
	}
	built, err := gitrepo.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := object.GetCommit(built.Storage(), built.Commit(0))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"db/schema.sql", "db/bound/0000000003_generated.up.sql"} {
		if _, err := tree.FindEntry(name); err != nil {
			t.Errorf("the tree has no %s: %v", name, err)
		}
	}
}

func TestGeneratedFilesRefuseWhatTheyCannotWrite(t *testing.T) {
	t.Parallel()
	for name, generated := range map[string]gitrepo.GeneratedFiles{
		"no file":                   {Directory: "db", Count: 0, Size: 100},
		"files too small to differ": {Directory: "db", Count: 2, Size: 8},
		"a last file too small":     {Directory: "db", Count: 2, Size: 100, Last: 8},
	} {
		if _, err := generated.Files(); err == nil {
			t.Errorf("Files() wrote %s", name)
		}
	}
	spec, err := gitrepo.ParseSpec([]byte(`{"commits": [{"message": "m", "files": {"db/0000000001_generated.up.sql": "x"}, ` +
		`"generated": [{"directory": "db", "count": 1, "size": 100}]}], "branches": {"main": 0}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitrepo.Build(spec); err == nil {
		t.Error("Build wrote a file both spelled out and generated")
	}
}
