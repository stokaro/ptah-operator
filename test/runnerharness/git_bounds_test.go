package runnerharness_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
	"github.com/stokaro/ptah-operator/internal/workload"
	"github.com/stokaro/ptah-operator/test/e2e/gitfixture"
	"github.com/stokaro/ptah-operator/test/e2e/gitrepo"
	"github.com/stokaro/ptah-operator/test/runnerharness"
)

const (
	// gitBoundsSpec is the repository the bound rows read, and gitBoundsPath
	// the migration directory they select in it.
	gitBoundsSpec = "bounds.json"
	gitBoundsPath = "db/bound"
	fetchWorkName = "fetch-work"
)

// gitBoundRows are fetches at the bounds of Ptah's Git pull, which the
// builder sizes a Git fetch's volumes from: the selected files at exactly
// sourcecontent.MaxFiles files and workload.PtahGitContentBytes bytes, which
// the pull has to admit, and one byte more and one file more, which it has to
// refuse with its own reason. A Ptah release that moves either bound fails
// one of them.
var gitBoundRows = []struct {
	name, branch string
	commit       int
	// refusal is Ptah's reason, or empty for the fetch that has to pass.
	refusal string
}{
	{name: "at-the-bound", branch: "main", commit: 0},
	{name: "one-byte-more", branch: "one-byte-more", commit: 1,
		refusal: fmt.Sprintf("source too large: the selected files hold more than %d bytes", workload.PtahGitContentBytes)},
	{name: "one-file-more", branch: "one-file-more", commit: 2,
		refusal: fmt.Sprintf("source too large: %s holds more than %d files", gitBoundsPath, sourcecontent.MaxFiles)},
}

// gitBoundsRepository is the repository the rows read. Commit 0 holds
// MaxFiles files of PtahGitContentBytes together, commit 1 the same with one
// byte more in the last file, and commit 2 one file more, of a few bytes each,
// so that it passes the byte bound and only the count refuses it. Every
// commit holds the schema the server's readiness probe reads.
func gitBoundsRepository() gitrepo.Spec {
	size := workload.PtahGitContentBytes / sourcecontent.MaxFiles
	last := workload.PtahGitContentBytes - (sourcecontent.MaxFiles-1)*size
	probe := map[string]string{gitfixture.SchemaPath: gitfixture.SchemaRevisions[0]}
	commit := func(message string, generated gitrepo.GeneratedFiles) gitrepo.CommitSpec {
		generated.Directory = gitBoundsPath
		return gitrepo.CommitSpec{Message: message, Files: probe, Generated: []gitrepo.GeneratedFiles{generated}}
	}
	return gitrepo.Spec{
		Commits: []gitrepo.CommitSpec{
			commit("At the bound", gitrepo.GeneratedFiles{Count: sourcecontent.MaxFiles, Size: size, Last: last}),
			commit("One byte more", gitrepo.GeneratedFiles{Count: sourcecontent.MaxFiles, Size: size, Last: last + 1}),
			commit("One file more", gitrepo.GeneratedFiles{Count: sourcecontent.MaxFiles + 1, Size: 64}),
		},
		Branches: map[string]int{"main": 0, "one-byte-more": 1, "one-file-more": 2},
	}
}

// gitBounds runs each row's fetch as a migration's History runs it, alone,
// so nothing reads the thousand files afterwards.
//
// The rows add nothing to the captures: the pull's report lists a thousand
// generated files, and the documents a Git pull prints are captured by the
// Git rows. What these hold is where Ptah's bounds fall.
func gitBounds(t *testing.T, l *lab) {
	t.Helper()
	repository := gitBoundsRepository()
	built, err := gitrepo.Build(repository)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range gitBoundRows {
		t.Run(row.name, func(t *testing.T) {
			name := "git-bounds/" + row.name
			files, err := repository.Commits[row.commit].Generated[0].Files()
			if err != nil {
				t.Fatal(err)
			}
			selected := make([]sourcecontent.File, 0, len(files))
			for file, content := range files {
				selected = append(selected, sourcecontent.File{Path: strings.TrimPrefix(file, gitBoundsPath+"/"), Data: []byte(content)})
			}
			content, err := sourcecontent.Digest(selected)
			if err != nil && row.refusal == "" {
				t.Fatal(err)
			}
			if content == "" {
				// More files than a digest is taken of: Ptah refuses before
				// it compares one, and the fetch needs one to start.
				content = digestOf("content", name)
			}
			source := operatorv1alpha1.SourceSpec{Git: l.gitHTTPS(gitBoundsPath, operatorv1alpha1.GitRef{Branch: row.branch})}
			run := l.newMigration(t, "git-bounds", enginePostgres, l.databaseURL(enginePostgres, "harness_absent"), source)
			git := source.Git
			run.migration.Status.Artifact = &operatorv1alpha1.SourceAccessBinding{Git: sourcebinding.GitAccess(*git, operatorv1alpha1.GitSourceRevision{
				URL: git.URL, Ref: git.Ref, Path: git.Path, Commit: built.Commit(row.commit).String(), ContentDigest: content,
			})}
			job := run.build(run.reads(name, operatorv1alpha1.MigrationOperationHistory), nil)
			transcript := fetchAlone(t, l, name, job, run.url, gitFetchContainer, "migrations pull")
			if row.refusal != "" {
				if transcript.ok || transcript.child.Exit == 0 ||
					!strings.Contains(transcript.refusal, runner.CodeGitSourceRefused) || !strings.Contains(transcript.refusal, row.refusal) {
					t.Errorf("%s: the fetch passed %t, the pull exited %d and the refusal is %q; want %s with Ptah's %q",
						name, transcript.ok, transcript.child.Exit, transcript.refusal, runner.CodeGitSourceRefused, row.refusal)
				}
				return
			}
			if !transcript.ok || transcript.child.Exit != 0 || transcript.refusal != "" {
				t.Fatalf("%s: the fetch passed %t, the pull exited %d and the refusal is %q; want the files delivered\n%s",
					name, transcript.ok, transcript.child.Exit, transcript.refusal, transcript.child.Stderr)
			}
			var report struct {
				Files []struct {
					Size int64 `json:"size"`
				} `json:"files"`
			}
			if err := json.Unmarshal(transcript.stdout, &report); err != nil {
				t.Fatalf("%s: read the pull's report: %v", name, err)
			}
			var total int64
			for _, file := range report.Files {
				total += file.Size
			}
			if len(report.Files) != sourcecontent.MaxFiles || total != workload.PtahGitContentBytes {
				t.Errorf("%s: the pull wrote %d files of %d bytes, want %d of %d", name, len(report.Files), total,
					sourcecontent.MaxFiles, workload.PtahGitContentBytes)
			}
		})
	}
}

// fetchTranscript is what a fetch container did when it ran alone.
type fetchTranscript struct {
	ok      bool
	refusal string
	child   runnerharness.Child
	stdout  []byte
}

// fetchAlone runs the named fetch container of job, with the runner from this
// commit and its volumes memory-backed at the sizes the Job gives them, and
// nothing after it: the source volume is the fetch's own tmpfs rather than a
// volume shared with the operation. The fetch has to run one Ptah command,
// the pull, and print what the decoder reads.
func fetchAlone(t *testing.T, l *lab, name string, job *batchv1.Job, url, container, pull string) fetchTranscript {
	t.Helper()
	pod, err := runnerharness.Translate(job, l.cluster(url, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(pod.Containers, func(each runnerharness.Container) bool { return each.Name == container })
	if index < 0 {
		t.Fatalf("%s: the Job has no %s container", name, container)
	}
	fetch := pod.Containers[index]
	pod.Containers = []runnerharness.Container{fetch}
	var transcript fetchTranscript
	l.withVolumes(t, name, pod, "", func(mounts map[string]podVolume) {
		for _, volume := range []string{fetchWorkName, sourceVolumeName} {
			if mounts[volume].tmpfs == "" {
				t.Fatalf("%s: the %s volume is not a memory volume of the Job's size: %+v", name, volume, mounts[volume])
			}
		}
		ran, stderr, ok := l.runContainer(t, name, fetch, pod.InstallTo, mounts, nil)
		if len(ran.Children) != 1 {
			t.Fatalf("%s: the fetch ran %d Ptah commands, want its pull: %s", name, len(ran.Children), stderr)
		}
		child := ran.Children[0]
		transcript = fetchTranscript{
			ok: ok, refusal: ran.Refusal, stdout: child.Stdout,
			child: runnerharness.Child{Command: runnerharness.CommandWords(child.Args), Exit: child.Exit, Stderr: string(child.Stderr)},
		}
		if err := runnerharness.DecodeDocument(child.Args, child.Exit, child.Stdout); err != nil {
			t.Errorf("%s: `ptah %s` exited %d and printed a document the decoder refuses: %v", name, transcript.child.Command, child.Exit, err)
		}
	})
	if transcript.child.Command != pull {
		t.Fatalf("%s: the fetch ran `ptah %s`, want `ptah %s`", name, transcript.child.Command, pull)
	}
	return transcript
}
