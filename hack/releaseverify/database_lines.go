package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/stokaro/ptah-operator/test/e2e/phases"
)

// A supported added database line is in the support table on the strength of a
// run in a workflow of its own. The catalog names that run, and
// hack/verify-kubernetes-support.go can only hold the name's shape, because it
// reads no network. This reads what the name points at, for the release preflight.
const (
	databaseCatalogPath   = "support/databases.json"
	databaseLinesWorkflow = ".github/workflows/database-lines.yml"
	// databaseLinesCallerJob is the job in that workflow that calls ci.yml, which
	// prefixes the name of every job it runs.
	databaseLinesCallerJob = "Added lines"
	databaseLineSupported  = "supported"
	// databaseLineJobsPage is how many of a run's jobs one request asks for.
	// The API allows 100, but it builds the whole page before it answers, and
	// for a database-lines run it gives up on a large one: run 45223146080, 139
	// jobs, answered 502 to every request for 75 or more and 200 to 50
	// (measured 2026-12-10). Thirty is the API's own default.
	databaseLineJobsPage = 30
)

var databaseEvidenceRunPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

// databaseEngineNames are the words hack/verify-kubernetes-support.go names a
// line's jobs with, which a release reads them by.
var databaseEngineNames = map[string]string{"postgresql": "PostgreSQL", "mysql": "MySQL"}

// databaseServerNames are the words it names the jobs of a line of another
// server with, in place of the engine's.
var databaseServerNames = map[string]string{"mariadb": "MariaDB"}

type databaseCatalogLine struct {
	Engine string `json:"engine"`
	// Server is empty for a line of the engine's own server.
	Server      string `json:"server"`
	Line        string `json:"line"`
	Image       string `json:"image"`
	State       string `json:"state"`
	EvidenceRun string `json:"evidenceRun"`
}

// databaseLineEvidence is what the API says about one run: the run, its jobs on
// the attempt that last ran each, and the catalog and the executor at the commit
// it ran.
type databaseLineEvidence struct {
	run       workflowRunRecord
	jobs      []workflowJobRecord
	totalJobs int
	catalog   []databaseCatalogLine
	executor  ptahPin
}

func parseDatabaseCatalogLines(document []byte) ([]databaseCatalogLine, error) {
	var catalog struct {
		Added []databaseCatalogLine `json:"added"`
	}
	if err := json.Unmarshal(document, &catalog); err != nil {
		return nil, fmt.Errorf("parse %s: %w", databaseCatalogPath, err)
	}
	return catalog.Added, nil
}

func readDatabaseCatalogLines(root string) ([]databaseCatalogLine, error) {
	document, err := readEvidenceFile(filepath.Join(root, filepath.FromSlash(databaseCatalogPath)))
	if err != nil {
		return nil, err
	}
	return parseDatabaseCatalogLines(document)
}

// verifySupportedDatabaseLines holds each supported line in the catalog at root to
// the run it names. With no supported line it reads nothing and needs no token.
func verifySupportedDatabaseLines(ctx context.Context, client *http.Client, apiURL, repository, root, token string) error {
	lines, err := readDatabaseCatalogLines(root)
	if err != nil {
		return err
	}
	var supported []databaseCatalogLine
	for _, line := range lines {
		if line.State == databaseLineSupported {
			supported = append(supported, line)
		}
	}
	if len(supported) == 0 {
		return nil
	}
	base, err := releaseAPIBase(client, apiURL, repository, token)
	if err != nil {
		return err
	}
	executor, err := repositoryPtahPin(root)
	if err != nil {
		return err
	}
	fetched := map[string]databaseLineEvidence{}
	for _, line := range supported {
		if !databaseEvidenceRunPattern.MatchString(line.EvidenceRun) {
			return fmt.Errorf("%s %s is supported and names run %q", line.Engine, line.Line, line.EvidenceRun)
		}
		required, err := requiredDatabaseLineJobs(root, line)
		if err != nil {
			return err
		}
		evidence, read := fetched[line.EvidenceRun]
		if !read {
			evidence, err = fetchDatabaseLineEvidence(ctx, client, base, token, repository, line.EvidenceRun)
			if err != nil {
				return fmt.Errorf("%s %s names run %s, which could not be read: %w", line.Engine, line.Line, line.EvidenceRun, err)
			}
			fetched[line.EvidenceRun] = evidence
		}
		if err := checkDatabaseLineEvidence(evidence, line, required, executor); err != nil {
			return fmt.Errorf("%s %s names run %s, which cannot be its evidence: %w", line.Engine, line.Line, line.EvidenceRun, err)
		}
	}
	return nil
}

// requiredDatabaseLineJobs are the jobs a run has to have concluded in success
// for this line: the ones every line of the run shares, and the line smoke of
// its engine on the newest minor this commit supports. The gate is not among
// them and the run's own conclusion is not read, because a failed smoke on
// another line fails both. A window that moved since the run, or a smoke renamed,
// leaves the job missing.
func requiredDatabaseLineJobs(root string, line databaseCatalogLine) ([]string, error) {
	release, err := phases.DatabaseImageLine(line.Engine, line.Image)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", databaseCatalogPath, err)
	}
	engine, known := databaseEngineNames[line.Engine]
	if !known {
		return nil, fmt.Errorf("%s: %s %s names an engine no job is named after", databaseCatalogPath, line.Engine, line.Line)
	}
	if line.Server != "" {
		if engine, known = databaseServerNames[line.Server]; !known {
			return nil, fmt.Errorf("%s: %s %s names a server no job is named after", databaseCatalogPath, line.Engine, line.Line)
		}
	}
	window, err := repositoryKubernetesSupportWindow(root)
	if err != nil {
		return nil, err
	}
	// The window is ordered and consecutive, so the newest minor is its last.
	minors := strings.Split(window, ",")
	newest := minors[len(minors)-1]
	smoke, err := readLineSmoke(root, line.Engine)
	if err != nil {
		return nil, err
	}
	jobs := make([]string, 0, len(gatePrerequisiteJobs)+1)
	for _, name := range gatePrerequisiteJobs {
		jobs = append(jobs, databaseLinesCallerJob+" / "+name)
	}
	jobs = append(jobs, fmt.Sprintf("%s / Kubernetes %s on %s %s %s", databaseLinesCallerJob, newest, engine, release, smoke))
	return jobs, nil
}

// readLineSmoke is the name of the line smoke support/e2e-suites.json declares
// for engine, which names the job that smoke runs as.
func readLineSmoke(root, engine string) (string, error) {
	document, err := readEvidenceFile(filepath.Join(root, filepath.FromSlash(acceptanceSuitesPath)))
	if err != nil {
		return "", err
	}
	var catalog struct {
		LineSmokes []struct {
			Name   string `json:"name"`
			Engine string `json:"engine"`
		} `json:"lineSmokes"`
	}
	if err := json.Unmarshal(document, &catalog); err != nil {
		return "", fmt.Errorf("parse %s: %w", acceptanceSuitesPath, err)
	}
	var names []string
	for _, smoke := range catalog.LineSmokes {
		if smoke.Engine == engine {
			names = append(names, smoke.Name)
		}
	}
	if len(names) != 1 || !acceptanceSlugPattern.MatchString(names[0]) {
		return "", fmt.Errorf("%s declares %d line smokes for engine %s, %q, and a line runs exactly one, named as a job can be",
			acceptanceSuitesPath, len(names), engine, names)
	}
	return names[0], nil
}

func fetchDatabaseLineEvidence(ctx context.Context, client *http.Client, base *url.URL, token, repository, run string) (databaseLineEvidence, error) {
	read := func(path string, target any) error {
		body, status, err := readReleaseAPI(ctx, client, base, token, path)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("%s answered %d", path, status)
		}
		if err := json.Unmarshal(body, target); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		return nil
	}
	prefix := "repos/" + repository
	var evidence databaseLineEvidence
	if err := read(prefix+"/actions/runs/"+run, &evidence.run); err != nil {
		return evidence, err
	}
	// The commit goes into a URL below, so its shape is settled first.
	if !commitPattern.MatchString(evidence.run.HeadSHA) {
		return evidence, fmt.Errorf("it names commit %q", evidence.run.HeadSHA)
	}
	for page := 1; ; page++ {
		var listing struct {
			TotalCount int                 `json:"total_count"`
			Jobs       []workflowJobRecord `json:"jobs"`
		}
		path := fmt.Sprintf("%s/actions/runs/%s/jobs?filter=latest&per_page=%d&page=%d", prefix, run, databaseLineJobsPage, page)
		if err := read(path, &listing); err != nil {
			return evidence, err
		}
		evidence.jobs = append(evidence.jobs, listing.Jobs...)
		evidence.totalJobs = listing.TotalCount
		if len(listing.Jobs) == 0 || len(evidence.jobs) >= listing.TotalCount {
			break
		}
	}
	readAtRun := func(path string) ([]byte, error) {
		var file struct {
			Encoding string `json:"encoding"`
			Content  string `json:"content"`
		}
		if err := read(prefix+"/contents/"+path+"?ref="+evidence.run.HeadSHA, &file); err != nil {
			return nil, err
		}
		if file.Encoding != "base64" {
			return nil, fmt.Errorf("%s at %s came in encoding %q", path, evidence.run.HeadSHA, file.Encoding)
		}
		document, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
		if err != nil {
			return nil, fmt.Errorf("decode %s at %s: %w", path, evidence.run.HeadSHA, err)
		}
		return document, nil
	}
	document, err := readAtRun(databaseCatalogPath)
	if err != nil {
		return evidence, err
	}
	if evidence.catalog, err = parseDatabaseCatalogLines(document); err != nil {
		return evidence, err
	}
	// The run's lifecycles took their executor from the catalog at its commit, by
	// the rule the release names its own by, so the same parser reads both.
	if document, err = readAtRun(ptahCatalogPath); err != nil {
		return evidence, err
	}
	if evidence.executor, err = parsePtahPin(document); err != nil {
		return evidence, fmt.Errorf("read the executor commit %s pins: %w", evidence.run.HeadSHA, err)
	}
	return evidence, nil
}

// checkDatabaseLineEvidence holds one line to the run it names. executor is the
// Ptah build this commit pins, which the release ships.
func checkDatabaseLineEvidence(evidence databaseLineEvidence, line databaseCatalogLine, required []string, executor ptahPin) error {
	run := evidence.run
	if strconv.FormatInt(run.ID, 10) != line.EvidenceRun {
		return fmt.Errorf("the record read is of run %d", run.ID)
	}
	// A pull request from a fork runs that fork's copy of the workflow, so its
	// green says nothing about the jobs this repository runs.
	if run.HeadRepository.FullName != repositoryName {
		return fmt.Errorf("it ran from %q, not %s", run.HeadRepository.FullName, repositoryName)
	}
	if run.Path != databaseLinesWorkflow && !strings.HasPrefix(run.Path, databaseLinesWorkflow+"@") {
		return fmt.Errorf("it is a run of %q, not %s", run.Path, databaseLinesWorkflow)
	}
	if run.Status != "completed" {
		return fmt.Errorf("it is %s", run.Status)
	}
	// The catalog and the pin are read at the run's head commit, so the jobs
	// have to have run there. A pull request's run is recorded at the head of
	// the pull request, and the ci.yml it calls runs at the merge commit GitHub
	// makes with the base, which can name another image or pin: run 48370349765
	// is recorded at c2940f73 and ran ci.yml at 1b1f5a08.
	calls := 0
	for _, called := range run.ReferencedWorkflows {
		if !strings.HasPrefix(called.Path, repositoryName+"/"+acceptanceEvidenceWorkflow+"@") {
			continue
		}
		calls++
		if called.SHA != run.HeadSHA {
			return fmt.Errorf("its jobs ran %s at %s (%s), not at its head commit %s; dispatch the workflow for a run a line can name",
				acceptanceEvidenceWorkflow, called.SHA, called.Ref, run.HeadSHA)
		}
	}
	if calls != 1 {
		return fmt.Errorf("it calls %s %d times, expected once", acceptanceEvidenceWorkflow, calls)
	}
	// The run's row is found by the release its image names rather than by its
	// text, so a label added after the run, such as a MySQL line's LTS, keeps
	// the run as the line's evidence.
	release, err := phases.DatabaseImageLine(line.Engine, line.Image)
	if err != nil {
		return err
	}
	image := ""
	for _, candidate := range evidence.catalog {
		// MariaDB 12.3 and a MySQL 12.3 would name one release, so the server
		// tells them apart.
		if candidate.Engine != line.Engine || candidate.Server != line.Server {
			continue
		}
		if named, err := phases.DatabaseImageLine(candidate.Engine, candidate.Image); err == nil && named == release {
			image = candidate.Image
		}
	}
	if image != line.Image {
		return fmt.Errorf("commit %s runs %q for this line, and this commit pins %s", run.HeadSHA, image, line.Image)
	}
	// A run at another Ptah build proves this line with an executor the release
	// does not ship. The build is the image's digest; its commit and version only
	// describe it.
	_, ran, _ := strings.Cut(evidence.executor.Image, "@")
	_, pinned, _ := strings.Cut(executor.Image, "@")
	if ran != pinned {
		return fmt.Errorf("commit %s pins the Ptah executor %s, and this commit pins %s; a repin needs a new run", run.HeadSHA, ran, pinned)
	}
	if len(evidence.jobs) != evidence.totalJobs {
		return fmt.Errorf("the job listing holds %d of %d jobs, so it is a partial page", len(evidence.jobs), evidence.totalJobs)
	}
	byName := make(map[string][]workflowJobRecord, len(evidence.jobs))
	for _, job := range evidence.jobs {
		byName[job.Name] = append(byName[job.Name], job)
	}
	for _, name := range required {
		matches := byName[name]
		if len(matches) != 1 {
			return fmt.Errorf("it lists job %q %d times, expected once; a minor or a smoke that moved since the run needs a new one", name, len(matches))
		}
		job := matches[0]
		conclusion := ""
		if job.Conclusion != nil {
			conclusion = *job.Conclusion
		}
		if job.RunID != run.ID || job.HeadSHA != run.HeadSHA {
			return fmt.Errorf("job %q belongs to run %d of %s", name, job.RunID, job.HeadSHA)
		}
		if job.Status != "completed" || conclusion != "success" {
			return fmt.Errorf("job %q concluded %q (status %q); only a success passes", name, conclusion, job.Status)
		}
	}
	return nil
}
