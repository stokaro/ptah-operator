// Package gitrepo builds the Git repository the acceptance phase reads
// schemas and migrations from: a linear history described by a Spec, written
// into an in-memory object store with fixed authors and times, so the same
// Spec always gives the same commit ids. The fixture server serves it, and
// the phase computes the ids it expects from the same Spec.
package gitrepo

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
)

// Spec is the repository the server serves: a linear history, each commit a
// whole tree of files, and the refs that name commits by their index.
// Commits are written with a fixed author and a clock that starts at a fixed
// instant, so the same Spec always gives the same commit ids.
type Spec struct {
	Commits  []CommitSpec   `json:"commits"`
	Branches map[string]int `json:"branches"`
	Tags     map[string]int `json:"tags"`
}

// CommitSpec is one commit: its message, every file of its tree, and the
// submodules in it, each a path and the commit id it links to. A submodule's
// commit is not in this repository, as it would not be in a real one.
// Generated are files the tree holds beside Files, described rather than
// spelled out, for a tree too large to keep in a spec.
type CommitSpec struct {
	Message    string            `json:"message"`
	Files      map[string]string `json:"files"`
	Submodules map[string]string `json:"submodules,omitempty"`
	Generated  []GeneratedFiles  `json:"generated,omitempty"`
}

// GeneratedFiles are Count files in Directory, named by their index from 1
// as migrations are, 0000000001_generated.up.sql and on. Each is Size bytes,
// but the last is Last bytes when Last is not zero. Each starts with a
// comment naming its index, so no two are the same, and is padded with
// comment lines.
type GeneratedFiles struct {
	Directory string `json:"directory"`
	Count     int    `json:"count"`
	Size      int    `json:"size"`
	Last      int    `json:"last,omitempty"`
}

const generatedPadding = "-- padding\n"

// Files are the generated files by their path in the tree.
func (g GeneratedFiles) Files() (map[string]string, error) {
	switch {
	case g.Count < 1:
		return nil, fmt.Errorf("generated files in %q: a count of %d", g.Directory, g.Count)
	case g.Size < len(generatedHeader(g.Count)) || (g.Last != 0 && g.Last < len(generatedHeader(g.Count))):
		return nil, fmt.Errorf("generated files in %q: a size too small to tell %d files apart", g.Directory, g.Count)
	}
	files := make(map[string]string, g.Count)
	var content strings.Builder
	for index := 1; index <= g.Count; index++ {
		size := g.Size
		if index == g.Count && g.Last != 0 {
			size = g.Last
		}
		content.Reset()
		content.Grow(size)
		content.WriteString(generatedHeader(index))
		for content.Len() < size {
			content.WriteString(generatedPadding[:min(len(generatedPadding), size-content.Len())])
		}
		files[path.Join(g.Directory, fmt.Sprintf("%010d_generated.up.sql", index))] = content.String()
	}
	return files, nil
}

func generatedHeader(index int) string { return fmt.Sprintf("-- generated file %010d\n", index) }

// Repository is a built Spec.
type Repository struct {
	storage *memory.Storage
	refs    map[plumbing.ReferenceName]plumbing.Hash
	// commits are the ids, in the Spec's order.
	commits []plumbing.Hash
}

// Storage is the repository's object store.
func (r *Repository) Storage() *memory.Storage { return r.storage }

// Refs is every branch and tag, by its full name. The caller may change the
// map it gets: it is a copy.
func (r *Repository) Refs() map[plumbing.ReferenceName]plumbing.Hash {
	refs := make(map[plumbing.ReferenceName]plumbing.Hash, len(r.refs))
	for name, hash := range r.refs {
		refs[name] = hash
	}
	return refs
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// ParseSpec reads a Spec and refuses one whose refs name no commit.
func ParseSpec(data []byte) (Spec, error) {
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return Spec{}, fmt.Errorf("decode the repository spec: %w", err)
	}
	if len(spec.Commits) == 0 {
		return Spec{}, errors.New("the repository spec has no commit")
	}
	for kind, refs := range map[string]map[string]int{"branch": spec.Branches, "tag": spec.Tags} {
		for name, index := range refs {
			if index < 0 || index >= len(spec.Commits) {
				return Spec{}, fmt.Errorf("%s %s names commit %d of %d", kind, name, index, len(spec.Commits))
			}
		}
	}
	if _, ok := spec.Branches["main"]; !ok {
		return Spec{}, errors.New("the repository spec has no main branch")
	}
	return spec, nil
}

// Build writes every commit of a Spec into a fresh object store.
func Build(spec Spec) (*Repository, error) {
	repository := &Repository{storage: memory.NewStorage(), refs: map[plumbing.ReferenceName]plumbing.Hash{}}
	var parent plumbing.Hash
	for index, commit := range spec.Commits {
		files, err := commit.files()
		if err != nil {
			return nil, fmt.Errorf("commit %d: %w", index, err)
		}
		tree, err := repository.writeTree(files, commit.Submodules)
		if err != nil {
			return nil, fmt.Errorf("commit %d: %w", index, err)
		}
		signature := object.Signature{Name: "Ptah E2E", Email: "e2e@ptah.run", When: epoch.Add(time.Duration(index) * time.Minute)}
		written := &object.Commit{Author: signature, Committer: signature, Message: commit.Message + "\n", TreeHash: tree}
		if !parent.IsZero() {
			written.ParentHashes = []plumbing.Hash{parent}
		}
		hash, err := repository.write(written)
		if err != nil {
			return nil, err
		}
		repository.commits = append(repository.commits, hash)
		parent = hash
	}
	for name, index := range spec.Branches {
		repository.refs[plumbing.NewBranchReferenceName(name)] = repository.commits[index]
	}
	for name, index := range spec.Tags {
		repository.refs[plumbing.NewTagReferenceName(name)] = repository.commits[index]
	}
	return repository, nil
}

// files are every file of the commit's tree, the generated ones included.
func (c CommitSpec) files() (map[string]string, error) {
	if len(c.Generated) == 0 {
		return c.Files, nil
	}
	files := make(map[string]string, len(c.Files))
	for name, content := range c.Files {
		files[name] = content
	}
	for _, generated := range c.Generated {
		more, err := generated.Files()
		if err != nil {
			return nil, err
		}
		for name, content := range more {
			if _, taken := files[name]; taken {
				return nil, fmt.Errorf("%s is generated and spelled out both", name)
			}
			files[name] = content
		}
	}
	return files, nil
}

type encodable interface {
	Encode(plumbing.EncodedObject) error
}

func (r *Repository) write(value encodable) (plumbing.Hash, error) {
	encoded := r.storage.NewEncodedObject()
	if err := value.Encode(encoded); err != nil {
		return plumbing.ZeroHash, err
	}
	return r.storage.SetEncodedObject(encoded)
}

// writeTree writes the trees of a set of files and submodules and returns
// the root's id.
func (r *Repository) writeTree(files, submodules map[string]string) (plumbing.Hash, error) {
	type directory struct {
		files       map[string]plumbing.Hash
		links       map[string]plumbing.Hash
		directories map[string]*directory
	}
	newDirectory := func() *directory {
		return &directory{files: map[string]plumbing.Hash{}, links: map[string]plumbing.Hash{}, directories: map[string]*directory{}}
	}
	root := newDirectory()
	clean := func(name string) error {
		if name == "" || strings.HasPrefix(name, "/") || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("the file name %q is not a clean relative path", name)
		}
		return nil
	}
	parent := func(name string) (*directory, string) {
		current := root
		elements := strings.Split(name, "/")
		for _, element := range elements[:len(elements)-1] {
			next, ok := current.directories[element]
			if !ok {
				next = newDirectory()
				current.directories[element] = next
			}
			current = next
		}
		return current, elements[len(elements)-1]
	}
	for name, commit := range submodules {
		if err := clean(name); err != nil {
			return plumbing.ZeroHash, err
		}
		if _, isFile := files[name]; isFile {
			return plumbing.ZeroHash, fmt.Errorf("%s is both a file and a submodule", name)
		}
		if !plumbing.IsHash(commit) {
			return plumbing.ZeroHash, fmt.Errorf("the submodule %s links to %q, which is not a commit id", name, commit)
		}
		directory, base := parent(name)
		directory.links[base] = plumbing.NewHash(commit)
	}
	for name, content := range files {
		if err := clean(name); err != nil {
			return plumbing.ZeroHash, err
		}
		blob := r.storage.NewEncodedObject()
		blob.SetType(plumbing.BlobObject)
		writer, err := blob.Writer()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			return plumbing.ZeroHash, err
		}
		if err := writer.Close(); err != nil {
			return plumbing.ZeroHash, err
		}
		hash, err := r.storage.SetEncodedObject(blob)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		current, base := parent(name)
		current.files[base] = hash
	}
	var write func(*directory) (plumbing.Hash, error)
	write = func(current *directory) (plumbing.Hash, error) {
		tree := &object.Tree{}
		for name, hash := range current.files {
			tree.Entries = append(tree.Entries, object.TreeEntry{Name: name, Mode: filemode.Regular, Hash: hash})
		}
		for name, hash := range current.links {
			tree.Entries = append(tree.Entries, object.TreeEntry{Name: name, Mode: filemode.Submodule, Hash: hash})
		}
		for name, child := range current.directories {
			hash, err := write(child)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			tree.Entries = append(tree.Entries, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: hash})
		}
		// Git orders a tree's entries by name, a directory's name as if it
		// ended in "/".
		sortKey := func(entry object.TreeEntry) string {
			if entry.Mode == filemode.Dir {
				return entry.Name + "/"
			}
			return entry.Name
		}
		sort.Slice(tree.Entries, func(i, j int) bool { return sortKey(tree.Entries[i]) < sortKey(tree.Entries[j]) })
		return r.write(tree)
	}
	return write(root)
}

// Commit returns the id of the commit at index.
func (r *Repository) Commit(index int) plumbing.Hash { return r.commits[index] }
