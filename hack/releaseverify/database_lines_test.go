package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	databaseLineFixtureRun   = "123"
	databaseLineFixtureSHA   = "0123456789abcdef0123456789abcdef01234567"
	databaseLineFixtureImage = "postgres:18-alpine@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	databaseLineFixtureToken = "fixture-token"
	// databaseLineFixtureExecutor is the Ptah build both the run's commit and the
	// commit under release pin, unless a row moves one of them.
	databaseLineFixtureExecutor = "ghcr.io/stokaro/ptah@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// databaseLineFixture is a repository root and a fake of the API a run is read
// from. The catalog comes from the fixture hack's own tests read, which names a
// line that never moves. The minors and suites are the repository's, so a run
// green on this window stays described by the same files the check reads.
type databaseLineFixture struct {
	root    string
	catalog map[string]any
	run     map[string]any
	jobs    []map[string]any
	then    []map[string]any

	// executor is support/ptah.json at the commit under release and thenExecutor
	// the same file at the run's commit. executorAnswer, when set, is what the
	// contents API answers for the second in place of it.
	executor       map[string]any
	thenExecutor   map[string]any
	executorAnswer map[string]any

	// What the fake answers beyond those: a status for a path that fails, a total
	// that disagrees with the jobs, and how many jobs fit on a page.
	failures  map[string]int
	totalJobs int
	pageSize  int

	mutex    sync.Mutex
	requests []string
}

func newDatabaseLineFixture(t *testing.T, state string) *databaseLineFixture {
	t.Helper()
	fixture := &databaseLineFixture{root: t.TempDir(), failures: map[string]int{}, pageSize: databaseLineJobsPage}
	if err := os.Mkdir(filepath.Join(fixture.root, "support"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kubernetes.json", "e2e-suites.json"} {
		content, err := os.ReadFile(filepath.Join("..", "..", "support", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture.root, "support", name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "database-lines", "databases.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture.catalog); err != nil {
		t.Fatal(err)
	}
	line := fixture.line()
	line["state"] = state
	if state == databaseLineSupported {
		line["evidenceRun"] = databaseLineFixtureRun
	}
	fixture.writeCatalog(t)
	fixture.executor = ptahCatalogFixture(databaseLineFixtureExecutor)
	fixture.writeExecutor(t)
	fixture.thenExecutor = ptahCatalogFixture(databaseLineFixtureExecutor)

	// A run dispatched on a branch, which calls ci.yml at the commit it is
	// recorded at.
	fixture.run = map[string]any{
		"id": 123, "run_attempt": 1, "head_sha": databaseLineFixtureSHA, "event": "workflow_dispatch",
		"path": databaseLinesWorkflow, "status": "completed", "conclusion": "success",
		"head_repository": map[string]any{"full_name": repositoryName},
		"referenced_workflows": []any{map[string]any{
			"path": repositoryName + "/.github/workflows/ci.yml@" + databaseLineFixtureSHA,
			"ref":  "refs/heads/database-lines", "sha": databaseLineFixtureSHA,
		}},
	}
	lines, err := readDatabaseCatalogLines(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	required, err := requiredDatabaseLineJobs(fixture.root, lines[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range required {
		fixture.addJob(name, "success")
	}
	fixture.then = []map[string]any{{"engine": "postgresql", "line": "18.x", "image": databaseLineFixtureImage, "state": "pending"}}
	return fixture
}

// newestMinors are the newest minor the fixture's window supports and the one
// before it.
func (f *databaseLineFixture) newestMinors(t *testing.T) (newest, older string) {
	t.Helper()
	window, err := repositoryKubernetesSupportWindow(f.root)
	if err != nil {
		t.Fatal(err)
	}
	minors := strings.Split(window, ",")
	if len(minors) < 2 {
		t.Fatalf("the window %q has no minor before its newest", window)
	}
	return minors[len(minors)-1], minors[len(minors)-2]
}

// rewriteSuites changes the fixture's support/e2e-suites.json.
func (f *databaseLineFixture) rewriteSuites(t *testing.T, change func(map[string]any)) {
	t.Helper()
	path := filepath.Join(f.root, filepath.FromSlash(acceptanceSuitesPath))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]any
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	change(catalog)
	document, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, document, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *databaseLineFixture) addJob(name, conclusion string) {
	f.jobs = append(f.jobs, map[string]any{
		"id": len(f.jobs) + 1, "run_id": 123, "run_attempt": 1, "name": name, "head_sha": databaseLineFixtureSHA,
		"status": "completed", "conclusion": conclusion,
	})
}

func (f *databaseLineFixture) line() map[string]any {
	return f.catalog["added"].([]any)[0].(map[string]any)
}

func (f *databaseLineFixture) writeCatalog(t *testing.T) {
	t.Helper()
	document, err := json.Marshal(f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, filepath.FromSlash(databaseCatalogPath)), document, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ptahCatalogFixture is a compatibility catalog whose edge row pins image first.
func ptahCatalogFixture(image string) map[string]any {
	return map[string]any{"schemaVersion": 1, "releases": []any{map[string]any{
		"operator": "edge",
		"verified": []any{ptahBuildFixture(image)},
	}}}
}

func ptahBuildFixture(image string) map[string]any {
	return map[string]any{"ptahCommit": strings.Repeat("b", 40), "ptahDescribe": "v0.35.1", "ptahImage": image}
}

func (f *databaseLineFixture) writeExecutor(t *testing.T) {
	t.Helper()
	document, err := json.Marshal(f.executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, filepath.FromSlash(ptahCatalogPath)), document, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *databaseLineFixture) job(t *testing.T, fragment string) map[string]any {
	t.Helper()
	for _, job := range f.jobs {
		if strings.Contains(job["name"].(string), fragment) {
			return job
		}
	}
	t.Fatalf("no job names %q", fragment)
	return nil
}

func (f *databaseLineFixture) requested(fragment string) int {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	count := 0
	for _, request := range f.requests {
		if strings.Contains(request, fragment) {
			count++
		}
	}
	return count
}

// serve answers the way the GitHub API does, and refuses a request with no token.
func (f *databaseLineFixture) serve(t *testing.T) *httptest.Server {
	t.Helper()
	prefix := "/repos/" + repositoryName
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		f.mutex.Lock()
		f.requests = append(f.requests, request.URL.RequestURI())
		f.mutex.Unlock()
		if request.Header.Get("Authorization") != "Bearer "+databaseLineFixtureToken {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := strings.TrimPrefix(request.URL.Path, prefix)
		if status, failing := f.failures[path]; failing {
			writer.WriteHeader(status)
			return
		}
		var answer any
		switch path {
		case "/actions/runs/" + databaseLineFixtureRun:
			answer = f.run
		case "/actions/runs/" + databaseLineFixtureRun + "/jobs":
			if request.URL.Query().Get("filter") != "latest" {
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			page, err := strconv.Atoi(request.URL.Query().Get("page"))
			if err != nil || page < 1 {
				writer.WriteHeader(http.StatusBadRequest)
				return
			}
			start, end := min((page-1)*f.pageSize, len(f.jobs)), min(page*f.pageSize, len(f.jobs))
			total := f.totalJobs
			if total == 0 {
				total = len(f.jobs)
			}
			answer = map[string]any{"total_count": total, "jobs": f.jobs[start:end]}
		case "/contents/" + databaseCatalogPath:
			document, err := json.Marshal(map[string]any{"added": f.then})
			if err != nil {
				writer.WriteHeader(http.StatusInternalServerError)
				return
			}
			if request.URL.Query().Get("ref") != f.run["head_sha"] {
				writer.WriteHeader(http.StatusNotFound)
				return
			}
			answer = map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(document) + "\n"}
		case "/contents/" + ptahCatalogPath:
			if request.URL.Query().Get("ref") != f.run["head_sha"] {
				writer.WriteHeader(http.StatusNotFound)
				return
			}
			if f.executorAnswer != nil {
				answer = f.executorAnswer
				break
			}
			document, err := json.Marshal(f.thenExecutor)
			if err != nil {
				writer.WriteHeader(http.StatusInternalServerError)
				return
			}
			answer = map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(document) + "\n"}
		default:
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(writer).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (f *databaseLineFixture) verify(t *testing.T) error {
	t.Helper()
	server := f.serve(t)
	return verifySupportedDatabaseLines(context.Background(), server.Client(), server.URL, repositoryName, f.root, databaseLineFixtureToken)
}

func TestASupportedLineNeedsItsOwnJobsGreenAtACommitThatNamesItsImage(t *testing.T) {
	t.Parallel()
	if err := newDatabaseLineFixture(t, databaseLineSupported).verify(t); err != nil {
		t.Fatalf("a run green on the line was refused: %v", err)
	}
	relabeled := newDatabaseLineFixture(t, databaseLineSupported)
	relabeled.then[0]["line"] = "18.x, before a label"
	if err := relabeled.verify(t); err != nil {
		t.Fatalf("a run whose row read differently for the same release was refused: %v", err)
	}

	for name, test := range map[string]struct {
		mutate func(*testing.T, *databaseLineFixture)
		want   string
	}{
		"a run of another workflow": {
			func(_ *testing.T, f *databaseLineFixture) { f.run["path"] = ".github/workflows/ci.yml" }, "not " + databaseLinesWorkflow,
		},
		"a run from a fork": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.run["head_repository"] = map[string]any{"full_name": "someone/ptah-operator"}
			}, "it ran from",
		},
		"the record of another run": {
			func(_ *testing.T, f *databaseLineFixture) { f.run["id"] = 124 }, "the record read is of run 124",
		},
		"a run still going": {
			func(_ *testing.T, f *databaseLineFixture) { f.run["status"] = "in_progress" }, "it is in_progress",
		},
		// Measured on run 48370349765: recorded at the pull request's head,
		// c2940f73, with ci.yml run at the merge commit 1b1f5a08.
		"a pull request's run, whose jobs ran at the merge commit": {
			func(_ *testing.T, f *databaseLineFixture) {
				merge := strings.Repeat("1", 40)
				f.run["event"] = "pull_request"
				f.run["referenced_workflows"] = []any{map[string]any{
					"path": repositoryName + "/.github/workflows/ci.yml@" + merge, "ref": "refs/pull/1237/merge", "sha": merge,
				}}
			}, "its jobs ran .github/workflows/ci.yml at " + strings.Repeat("1", 40) + " (refs/pull/1237/merge), not at its head commit " + databaseLineFixtureSHA,
		},
		"a run that calls no ci.yml": {
			func(_ *testing.T, f *databaseLineFixture) { f.run["referenced_workflows"] = []any{} },
			"it calls .github/workflows/ci.yml 0 times, expected once",
		},
		"a run that calls another repository's ci.yml": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.run["referenced_workflows"] = []any{map[string]any{
					"path": "someone/ptah-operator/.github/workflows/ci.yml@" + databaseLineFixtureSHA,
					"ref":  "refs/heads/database-lines", "sha": databaseLineFixtureSHA,
				}}
			}, "it calls .github/workflows/ci.yml 0 times, expected once",
		},
		"a run that calls ci.yml twice": {
			func(_ *testing.T, f *databaseLineFixture) {
				called := f.run["referenced_workflows"].([]any)
				f.run["referenced_workflows"] = append(called, called[0])
			}, "it calls .github/workflows/ci.yml 2 times, expected once",
		},
		"a commit that is not one": {
			func(_ *testing.T, f *databaseLineFixture) { f.run["head_sha"] = "master" }, "names commit",
		},
		"a commit that ran another image": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.then[0]["image"] = "postgres:18-alpine@sha256:" + strings.Repeat("d", 64)
			}, "this commit pins",
		},
		"a commit that does not have the line": {
			func(_ *testing.T, f *databaseLineFixture) { f.then = nil }, "this commit pins",
		},
		"a re-pin that kept the old run": {
			func(t *testing.T, f *databaseLineFixture) {
				f.line()["image"] = "postgres:18-alpine@sha256:" + strings.Repeat("e", 64)
				f.writeCatalog(t)
			}, "this commit pins",
		},
		"a word for a run": {
			func(t *testing.T, f *databaseLineFixture) {
				f.line()["evidenceRun"] = "green"
				f.writeCatalog(t)
			}, "names run",
		},
		"a failed smoke on this line": {
			func(t *testing.T, f *databaseLineFixture) {
				f.job(t, "on PostgreSQL 18 line-smoke-postgresql")["conclusion"] = "failure"
			}, "concluded \"failure\"",
		},
		"a canceled smoke on this line": {
			func(t *testing.T, f *databaseLineFixture) {
				f.job(t, "on PostgreSQL 18 line-smoke-postgresql")["conclusion"] = "cancelled"
			}, "concluded \"cancelled\"",
		},
		"a smoke still going": {
			func(t *testing.T, f *databaseLineFixture) {
				job := f.job(t, "on PostgreSQL 18 line-smoke-postgresql")
				job["status"], job["conclusion"] = "in_progress", nil
			}, "status \"in_progress\"",
		},
		"a failed shared job": {
			func(t *testing.T, f *databaseLineFixture) {
				f.job(t, "Build the shared task images")["conclusion"] = "failure"
			}, "concluded \"failure\"",
		},
		"a run that missed the smoke": {
			func(_ *testing.T, f *databaseLineFixture) {
				var kept []map[string]any
				for _, job := range f.jobs {
					if !strings.HasSuffix(job["name"].(string), " line-smoke-postgresql") {
						kept = append(kept, job)
					}
				}
				f.jobs = kept
			}, "line-smoke-postgresql",
		},
		// The smoke runs on the newest minor. The same smoke on an older one,
		// or the other engine's smoke, is not this line's job.
		"a smoke on an older minor": {
			func(t *testing.T, f *databaseLineFixture) {
				newest, older := f.newestMinors(t)
				job := f.job(t, "on PostgreSQL 18 line-smoke-postgresql")
				job["name"] = strings.Replace(job["name"].(string), "Kubernetes "+newest+" ", "Kubernetes "+older+" ", 1)
			}, "line-smoke-postgresql\" 0 times",
		},
		"a catalog with no smoke for the engine": {
			func(t *testing.T, f *databaseLineFixture) {
				f.rewriteSuites(t, func(catalog map[string]any) { catalog["lineSmokes"] = []any{} })
			}, "declares 0 line smokes for engine postgresql",
		},
		"a catalog with two smokes for the engine": {
			func(t *testing.T, f *databaseLineFixture) {
				f.rewriteSuites(t, func(catalog map[string]any) {
					smokes := catalog["lineSmokes"].([]any)
					catalog["lineSmokes"] = append(smokes, map[string]any{"name": "line-smoke-again", "engine": "postgresql"})
				})
			}, "declares 2 line smokes for engine postgresql",
		},
		"the other engine's smoke": {
			func(t *testing.T, f *databaseLineFixture) {
				job := f.job(t, "on PostgreSQL 18 line-smoke-postgresql")
				job["name"] = strings.Replace(job["name"].(string), "line-smoke-postgresql", "line-smoke-mysql", 1)
			}, "line-smoke-postgresql",
		},
		"a window that moved since the run": {
			func(t *testing.T, f *databaseLineFixture) {
				newest, _ := f.newestMinors(t)
				var kept []map[string]any
				for _, job := range f.jobs {
					if !strings.Contains(job["name"].(string), "Kubernetes "+newest+" ") {
						kept = append(kept, job)
					}
				}
				f.jobs = kept
			}, "a minor or a smoke that moved",
		},
		"a smoke listed twice": {
			func(t *testing.T, f *databaseLineFixture) {
				f.jobs = append(f.jobs, f.job(t, "on PostgreSQL 18 line-smoke-postgresql"))
			}, "2 times",
		},
		"a partial page": {
			func(_ *testing.T, f *databaseLineFixture) { f.totalJobs = len(f.jobs) + 1 }, "partial page",
		},
		"a job of another run": {
			func(t *testing.T, f *databaseLineFixture) { f.job(t, "Race detector")["run_id"] = 124 }, "belongs to run 124",
		},
		"a job of another commit": {
			func(t *testing.T, f *databaseLineFixture) {
				f.job(t, "Race detector")["head_sha"] = strings.Repeat("f", 40)
			}, "belongs to run",
		},
		"a token that cannot read the run": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.failures["/actions/runs/"+databaseLineFixtureRun] = http.StatusForbidden
			}, "answered 403",
		},
		"a run that no longer exists": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.failures["/actions/runs/"+databaseLineFixtureRun] = http.StatusNotFound
			}, "answered 404",
		},
		"a token that cannot read its jobs": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.failures["/actions/runs/"+databaseLineFixtureRun+"/jobs"] = http.StatusForbidden
			}, "answered 403",
		},
		"a catalog that cannot be read at its commit": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.failures["/contents/"+databaseCatalogPath] = http.StatusNotFound
			}, "answered 404",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newDatabaseLineFixture(t, databaseLineSupported)
			test.mutate(t, fixture)
			err := fixture.verify(t)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("verifySupportedDatabaseLines() error = %v, want %q", err, test.want)
			}
		})
	}

	t.Run("no token", func(t *testing.T) {
		t.Parallel()
		fixture := newDatabaseLineFixture(t, databaseLineSupported)
		server := fixture.serve(t)
		err := verifySupportedDatabaseLines(context.Background(), server.Client(), server.URL, repositoryName, fixture.root, "")
		if err == nil || !strings.Contains(err.Error(), "authenticated token") {
			t.Fatalf("a supported line with no token: %v", err)
		}
	})
	t.Run("another repository", func(t *testing.T) {
		t.Parallel()
		fixture := newDatabaseLineFixture(t, databaseLineSupported)
		server := fixture.serve(t)
		err := verifySupportedDatabaseLines(context.Background(), server.Client(), server.URL, "someone/ptah-operator", fixture.root, databaseLineFixtureToken)
		if err == nil || !strings.Contains(err.Error(), "release repository") {
			t.Fatalf("another repository: %v", err)
		}
	})
}

// A run proves a line with the executor its commit pinned, so after a Ptah repin
// the run that made a line supported says nothing about the build the release
// ships, however green it is. The build is read by the rule the release names its
// own by: the first verified build of the edge row.
func TestARunAtAnotherPtahExecutorIsNotALinesEvidence(t *testing.T) {
	t.Parallel()
	const other = "ghcr.io/stokaro/ptah@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	digest := func(image string) string {
		_, digest, _ := strings.Cut(image, "@")
		return digest
	}

	for name, mutate := range map[string]func(*testing.T, *databaseLineFixture){
		"the same build": func(*testing.T, *databaseLineFixture) {},
		"a release declared after the run, at another build": func(t *testing.T, f *databaseLineFixture) {
			f.executor["releases"] = append(f.executor["releases"].([]any),
				map[string]any{"operator": "v0.2.18", "verified": []any{ptahBuildFixture(other)}})
			f.writeExecutor(t)
		},
		"an older build listed after the pinned one": func(_ *testing.T, f *databaseLineFixture) {
			edge := f.thenExecutor["releases"].([]any)[0].(map[string]any)
			edge["verified"] = append(edge["verified"].([]any), ptahBuildFixture(other))
		},
	} {
		t.Run("admits "+name, func(t *testing.T) {
			t.Parallel()
			fixture := newDatabaseLineFixture(t, databaseLineSupported)
			mutate(t, fixture)
			if err := fixture.verify(t); err != nil {
				t.Fatalf("a run at the executor this commit pins was refused: %v", err)
			}
		})
	}

	encoded := func(document string) map[string]any {
		return map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(document))}
	}
	atRun := "read the executor commit " + databaseLineFixtureSHA + " pins: "
	for name, test := range map[string]struct {
		mutate func(*testing.T, *databaseLineFixture)
		want   []string
	}{
		"a run at the build before a repin": {
			func(t *testing.T, f *databaseLineFixture) {
				f.executor = ptahCatalogFixture(other)
				f.writeExecutor(t)
			},
			[]string{"commit " + databaseLineFixtureSHA + " pins the Ptah executor " + digest(databaseLineFixtureExecutor) +
				", and this commit pins " + digest(other) + "; a repin needs a new run"},
		},
		"a run at another build": {
			func(_ *testing.T, f *databaseLineFixture) { f.thenExecutor = ptahCatalogFixture(other) },
			[]string{"pins the Ptah executor " + digest(other) + ", and this commit pins " + digest(databaseLineFixtureExecutor), "a repin needs a new run"},
		},
		// The mirror of the admitted older build listed after the pinned one:
		// the first verified build is the one the run's commit pins.
		"the pinned build listed after another": {
			func(_ *testing.T, f *databaseLineFixture) {
				edge := f.thenExecutor["releases"].([]any)[0].(map[string]any)
				edge["verified"] = append([]any{ptahBuildFixture(other)}, edge["verified"].([]any)...)
			},
			[]string{"pins the Ptah executor " + digest(other) + ", and this commit pins " + digest(databaseLineFixtureExecutor), "a repin needs a new run"},
		},
		"a commit with no executor catalog": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.failures["/contents/"+ptahCatalogPath] = http.StatusNotFound
			},
			[]string{"contents/" + ptahCatalogPath + "?ref=" + databaseLineFixtureSHA + " answered 404"},
		},
		"an executor catalog in another encoding": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.executorAnswer = map[string]any{"encoding": "none", "content": "{}"}
			},
			[]string{ptahCatalogPath + " at " + databaseLineFixtureSHA + ` came in encoding "none"`},
		},
		"an executor catalog that is not base64": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.executorAnswer = map[string]any{"encoding": "base64", "content": "not base64!"}
			},
			[]string{"decode " + ptahCatalogPath + " at " + databaseLineFixtureSHA},
		},
		"an executor catalog that is not JSON": {
			func(_ *testing.T, f *databaseLineFixture) { f.executorAnswer = encoded("releases: []") },
			[]string{atRun + "parse " + ptahCatalogPath},
		},
		"a commit with no edge row": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.thenExecutor = map[string]any{"schemaVersion": 1, "releases": []any{}}
			},
			[]string{atRun + ptahCatalogPath + " names the edge row 0 times"},
		},
		"a commit whose edge row pins no build": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.thenExecutor["releases"].([]any)[0].(map[string]any)["verified"] = []any{}
			},
			[]string{atRun + ptahCatalogPath + " records no verified Ptah build for edge"},
		},
		"a commit that pins its executor by tag": {
			func(_ *testing.T, f *databaseLineFixture) {
				f.thenExecutor = ptahCatalogFixture("ghcr.io/stokaro/ptah:0.35.1")
			},
			[]string{atRun + ptahCatalogPath + ` pins the Ptah image "ghcr.io/stokaro/ptah:0.35.1"`},
		},
		"no executor at the commit under release": {
			func(t *testing.T, f *databaseLineFixture) {
				if err := os.Remove(filepath.Join(f.root, filepath.FromSlash(ptahCatalogPath))); err != nil {
					t.Fatal(err)
				}
			},
			[]string{"read the Ptah compatibility catalog"},
		},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			fixture := newDatabaseLineFixture(t, databaseLineSupported)
			test.mutate(t, fixture)
			err := fixture.verify(t)
			if err == nil {
				t.Fatal("verifySupportedDatabaseLines() accepted the run")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("verifySupportedDatabaseLines() error = %v, want %q", err, want)
				}
			}
		})
	}
}

// A failed cell on another line fails the run's gate and so the run, and neither
// says anything about this line. Both have to pass here, or one pending line would
// hold every supported one.
func TestAFailureOnAnotherLineDoesNotHoldASupportedOne(t *testing.T) {
	t.Parallel()
	fixture := newDatabaseLineFixture(t, databaseLineSupported)
	fixture.run["conclusion"] = "failure"
	newest, _ := fixture.newestMinors(t)
	fixture.addJob("Added lines / Kubernetes "+newest+" on PostgreSQL 16 line-smoke-postgresql", "failure")
	fixture.addJob("Added lines / Kubernetes support gate", "failure")
	if err := fixture.verify(t); err != nil {
		t.Fatalf("a failure on another line held this one: %v", err)
	}
}

// No line is supported yet, and a pending line's run is nobody's evidence, so the
// preflight asks the API nothing and needs no token to do it.
func TestAPendingLineNeedsNoRun(t *testing.T) {
	t.Parallel()
	fixture := newDatabaseLineFixture(t, "pending")
	server := fixture.serve(t)
	if err := verifySupportedDatabaseLines(context.Background(), server.Client(), server.URL, repositoryName, fixture.root, ""); err != nil {
		t.Fatalf("a pending line needed a run: %v", err)
	}
	if fixture.requested("/") != 0 {
		t.Fatalf("a pending line asked the API %v", fixture.requests)
	}
}

// A run's jobs can span pages, and a check that read one would report a job on the
// second as missing.
func TestADatabaseLineRunIsReadPageByPage(t *testing.T) {
	t.Parallel()
	fixture := newDatabaseLineFixture(t, databaseLineSupported)
	fixture.pageSize = 2
	if err := fixture.verify(t); err != nil {
		t.Fatalf("a run on several pages was refused: %v", err)
	}
	if pages := fixture.requested("/jobs?"); pages < 2 {
		t.Fatalf("the jobs came from %d pages; this row measures nothing unless they span two", pages)
	}
}

// A MariaDB line runs under engine mysql, and its jobs and its row at the run's
// commit are told from a MySQL line's by its server.
func TestAMariaDBLineIsHeldToItsOwnServersJobs(t *testing.T) {
	t.Parallel()
	image := "mariadb:12.3@sha256:" + strings.Repeat("e", 64)
	mariadb := func(t *testing.T) *databaseLineFixture {
		t.Helper()
		fixture := newDatabaseLineFixture(t, databaseLineSupported)
		line := fixture.line()
		line["engine"], line["server"], line["line"], line["image"] = "mysql", "mariadb", "12.3.x", image
		fixture.writeCatalog(t)
		lines, err := readDatabaseCatalogLines(fixture.root)
		if err != nil {
			t.Fatal(err)
		}
		required, err := requiredDatabaseLineJobs(fixture.root, lines[0])
		if err != nil {
			t.Fatal(err)
		}
		// A MariaDB line runs the smoke of its engine, mysql.
		newest, _ := fixture.newestMinors(t)
		smokes := required[len(gatePrerequisiteJobs):]
		if len(smokes) != 1 || smokes[0] != "Added lines / Kubernetes "+newest+" on MariaDB 12.3 line-smoke-mysql" {
			t.Fatalf("the release reads jobs %q for the MariaDB line", smokes)
		}
		fixture.jobs = nil
		for _, name := range required {
			fixture.addJob(name, "success")
		}
		fixture.then = []map[string]any{{"engine": "mysql", "server": "mariadb", "line": "12.3.x", "image": image, "state": "pending"}}
		return fixture
	}
	if err := mariadb(t).verify(t); err != nil {
		t.Fatalf("a run green on the MariaDB line was refused: %v", err)
	}
	for name, test := range map[string]struct {
		mutate func(*testing.T, *databaseLineFixture)
		want   string
	}{
		// The jobs a MySQL line of the release would run are not this line's.
		"jobs named after MySQL": {
			func(_ *testing.T, f *databaseLineFixture) {
				for _, job := range f.jobs {
					job["name"] = strings.Replace(job["name"].(string), " on MariaDB 12.3 ", " on MySQL 12.3 ", 1)
				}
			}, "on MariaDB 12.3",
		},
		"a commit whose row is the same release of MySQL": {
			func(_ *testing.T, f *databaseLineFixture) { delete(f.then[0], "server") }, "this commit pins",
		},
		"a server no job is named after": {
			func(t *testing.T, f *databaseLineFixture) {
				f.line()["server"] = "percona"
				f.writeCatalog(t)
			}, "names a server no job is named after",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := mariadb(t)
			test.mutate(t, fixture)
			err := fixture.verify(t)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("verify() error = %v, want %q", err, test.want)
			}
		})
	}
}

// A line of the engine's own server names no server, and a row of the run's
// commit that names MariaDB is another line even with the same release and
// image, so it proves nothing about the MySQL one.
func TestAMySQLLineIsNotProvenByAMariaDBRow(t *testing.T) {
	t.Parallel()
	image := "mysql:12.3@sha256:" + strings.Repeat("e", 64)
	mysql := func(t *testing.T, then map[string]any) *databaseLineFixture {
		t.Helper()
		fixture := newDatabaseLineFixture(t, databaseLineSupported)
		line := fixture.line()
		line["engine"], line["line"], line["image"] = "mysql", "12.3.x", image
		delete(line, "server")
		fixture.writeCatalog(t)
		lines, err := readDatabaseCatalogLines(fixture.root)
		if err != nil {
			t.Fatal(err)
		}
		required, err := requiredDatabaseLineJobs(fixture.root, lines[0])
		if err != nil {
			t.Fatal(err)
		}
		fixture.jobs = nil
		for _, name := range required {
			fixture.addJob(name, "success")
		}
		fixture.then = []map[string]any{then}
		return fixture
	}
	own := map[string]any{"engine": "mysql", "line": "12.3.x", "image": image, "state": "pending"}
	if err := mysql(t, own).verify(t); err != nil {
		t.Fatalf("a run green on the MySQL line was refused: %v", err)
	}
	mariadb := map[string]any{"engine": "mysql", "server": "mariadb", "line": "12.3.x", "image": image, "state": "pending"}
	if err := mysql(t, mariadb).verify(t); err == nil || !strings.Contains(err.Error(), "this commit pins") {
		t.Fatalf("a MySQL line proven by a MariaDB row: %v", err)
	}
}

// Two lines proven by one run read it once, and each is held to its own jobs.
func TestTwoLinesOnOneRunAreEachHeldToTheirOwnJobs(t *testing.T) {
	t.Parallel()
	fixture := newDatabaseLineFixture(t, databaseLineSupported)
	second := map[string]any{"engine": "postgresql", "line": "16.x", "image": "postgres:16-alpine@sha256:" + strings.Repeat("a", 64),
		"state": databaseLineSupported, "evidenceRun": databaseLineFixtureRun}
	fixture.catalog["added"] = append(fixture.catalog["added"].([]any), second)
	fixture.writeCatalog(t)
	fixture.then = append(fixture.then, map[string]any{"engine": "postgresql", "line": "16.x", "image": second["image"], "state": "pending"})

	err := fixture.verify(t)
	if err == nil || !strings.Contains(err.Error(), "on PostgreSQL 16") {
		t.Fatalf("a second line with no jobs of its own: %v", err)
	}

	lines, err := readDatabaseCatalogLines(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	required, err := requiredDatabaseLineJobs(fixture.root, lines[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range required[len(gatePrerequisiteJobs):] {
		fixture.addJob(name, "success")
	}
	before := fixture.requested("/actions/runs/" + databaseLineFixtureRun + "/jobs")
	if err := fixture.verify(t); err != nil {
		t.Fatalf("two lines green on one run: %v", err)
	}
	// One read of the run takes as many requests as its jobs fill pages.
	pages := (len(fixture.jobs) + fixture.pageSize - 1) / fixture.pageSize
	if reads := fixture.requested("/actions/runs/"+databaseLineFixtureRun+"/jobs") - before; reads != pages {
		t.Fatalf("the run's jobs took %d requests, and one read of its %d jobs takes %d", reads, len(fixture.jobs), pages)
	}
}

// requiredDatabaseLineJobs and hack/verify-kubernetes-support.go derive the same
// names from the same catalogs in two programs. This holds the two together, and
// the name of the job that prefixes them, the way the acceptance jobs are held.
func TestTheDatabaseLineJobsAreTheOnesTheWorkflowRuns(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	workflow, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(databaseLinesWorkflow)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(workflow), "\n    name: "+databaseLinesCallerJob+"\n") {
		t.Fatalf("%s does not name its job %q", databaseLinesWorkflow, databaseLinesCallerJob)
	}
	lines, err := readDatabaseCatalogLines(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("the catalog adds no line, so this has nothing to compare; move the row to a fixture when the last line leaves")
	}
	command := exec.Command("go", "run", "./hack/verify-kubernetes-support.go", "-output=database-lines")
	command.Dir = root
	output, err := command.Output()
	if err != nil {
		t.Fatalf("hack/verify-kubernetes-support.go -output=database-lines: %v", err)
	}
	var matrix []struct {
		Minor    string `json:"minor"`
		Suite    string `json:"suite"`
		Postgres string `json:"postgres_source_image"`
		MySQL    string `json:"mysql_source_image"`
	}
	if err := json.Unmarshal(output, &matrix); err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		required, err := requiredDatabaseLineJobs(root, line)
		if err != nil {
			t.Fatal(err)
		}
		lifecycles := required[len(gatePrerequisiteJobs):]
		var want []string
		for _, entry := range matrix {
			if map[string]string{"postgresql": entry.Postgres, "mysql": entry.MySQL}[line.Engine] == line.Image {
				want = append(want, databaseLinesCallerJob+" / Kubernetes "+entry.Minor+" "+entry.Suite)
			}
		}
		if len(want) == 0 || strings.Join(lifecycles, "\n") != strings.Join(want, "\n") {
			t.Fatalf("the release reads %q for %s, and the workflow runs %q", lifecycles, line.Line, want)
		}
	}
}
