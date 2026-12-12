package runnerharness_test

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/sourcecontent"
	"github.com/stokaro/ptah-operator/internal/workload"
	"github.com/stokaro/ptah-operator/test/e2e/httpsfixture"
)

const (
	// httpsBoundsPath is the name the bound rows give their download, a
	// schema file: the one format whose selection is the whole download.
	httpsBoundsPath     = "schema.sql"
	httpsFetchContainer = "fetch-https-source"
	// httpsCAConfigMap holds the CA the HTTPS server's certificate chains to.
	httpsCAConfigMap = "harness-https-ca"
)

// httpsBoundRows are downloads at the bound of Ptah's HTTPS pull, which the
// builder sizes an HTTPS fetch's work volume from: exactly
// workload.PtahHTTPSDownloadBytes, which the pull has to admit and report at
// that size, and one byte more, which it has to refuse with its own reason.
// The server generates both and declares no length, so the pull writes the
// byte past its bound into the work volume before it refuses: the room the
// builder leaves for it. A Ptah release that moves the bound fails one of
// them.
//
// Ptah has one download bound for every format, and the same selection bound
// for a file and an archive. An archive's own bounds, on its entries and on
// what its gzip stream expands to, are read in memory, and the builder sizes
// no volume from them. A schema File selects the whole download, so the row
// at the bound sits at the selection bound as well, and fills both volumes
// as far as an HTTPS fetch can.
var httpsBoundRows = []struct {
	name, file string
	size       int64
	refused    bool
}{
	{name: "at-the-bound", file: "bound.sql", size: workload.PtahHTTPSDownloadBytes},
	{name: "one-byte-more", file: "bound-one-byte-more.sql", size: workload.PtahHTTPSDownloadBytes + 1, refused: true},
}

// httpsBoundsServed is what the HTTPS server is told to generate for the
// rows, as its -generated flags.
func httpsBoundsServed() []string {
	var flags []string
	for _, row := range httpsBoundRows {
		flags = append(flags, "-generated", row.file+"="+strconv.FormatInt(row.size, 10))
	}
	return flags
}

// httpsBounds runs each row's fetch as a schema's Observe runs it, alone, so
// nothing reads the 64 MiB schema afterwards. The download is public, so the
// fetch holds the CA and no credential.
//
// The rows add nothing to the captures: the documents an HTTPS pull prints
// are captured by the https-pull rows. What these hold is where Ptah's bound
// falls.
func httpsBounds(t *testing.T, l *lab) {
	t.Helper()
	for _, row := range httpsBoundRows {
		t.Run(row.name, func(t *testing.T) {
			name := "https-bounds/" + row.name
			data, err := io.ReadAll(httpsfixture.Generated(row.size))
			if err != nil {
				t.Fatal(err)
			}
			content, err := sourcecontent.Digest([]sourcecontent.File{{Path: httpsBoundsPath, Data: data}})
			if err != nil && !row.refused {
				t.Fatal(err)
			}
			if content == "" {
				// More bytes than a digest is taken of: Ptah refuses before
				// it compares one, and the fetch needs one to start.
				content = digestOf("content", name)
			}
			spec := &operatorv1alpha1.HTTPSSourceSpec{
				URL: "https://" + httpsHost + "/public/" + row.file, Digest: httpsfixture.Digest(data),
				Format: operatorv1alpha1.HTTPSFormatFile, Path: httpsBoundsPath,
				Transport: operatorv1alpha1.HTTPSTransportSpec{CAFrom: &corev1.ConfigMapKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: httpsCAConfigMap}, Key: "ca.pem",
				}},
			}
			run := l.newSchema(t, "https-bounds", enginePostgres, l.databaseURL(enginePostgres, "harness_absent"),
				operatorv1alpha1.SourceSpec{HTTPS: spec})
			// schemaRun binds Git and OCI sources; an HTTPS row binds the
			// download a Resolve would have found.
			operation := run.reads(name, operatorv1alpha1.OperationObserve)
			operation.Source = &operatorv1alpha1.SourceAccessBinding{HTTPS: sourcebinding.HTTPSAccess(*spec, operatorv1alpha1.HTTPSSourceRevision{
				URL: spec.URL, Format: spec.Format, Path: spec.Path, Digest: spec.Digest, ContentDigest: content,
			})}
			transcript := fetchAlone(t, l, name, run.build(operation, nil), run.url, httpsFetchContainer, "schema pull")
			if row.refused {
				refusal := fmt.Sprintf("download too large: %s served more than %d bytes", spec.URL, workload.PtahHTTPSDownloadBytes)
				if transcript.ok || transcript.child.Exit == 0 ||
					!strings.HasPrefix(transcript.refusal, runner.CodeHTTPSSourceRefused+": ") || !strings.Contains(transcript.refusal, refusal) {
					t.Errorf("%s: the fetch passed %t, the pull exited %d and the refusal is %q; want %s with Ptah's %q",
						name, transcript.ok, transcript.child.Exit, transcript.refusal, runner.CodeHTTPSSourceRefused, refusal)
				}
				return
			}
			if !transcript.ok || transcript.child.Exit != 0 || transcript.refusal != "" {
				t.Fatalf("%s: the fetch passed %t, the pull exited %d and the refusal is %q; want the file delivered\n%s",
					name, transcript.ok, transcript.child.Exit, transcript.refusal, transcript.child.Stderr)
			}
			var report struct {
				DownloadSize int64 `json:"download_size"`
				Files        []struct {
					Path string `json:"path"`
					Size int64  `json:"size"`
				} `json:"files"`
			}
			if err := json.Unmarshal(transcript.stdout, &report); err != nil {
				t.Fatalf("%s: read the pull's report: %v", name, err)
			}
			if report.DownloadSize != workload.PtahHTTPSDownloadBytes || len(report.Files) != 1 ||
				report.Files[0].Path != httpsBoundsPath || report.Files[0].Size != workload.PtahHTTPSDownloadBytes {
				t.Errorf("%s: the pull read a download of %d bytes and wrote %+v, want %d bytes in %s alone",
					name, report.DownloadSize, report.Files, workload.PtahHTTPSDownloadBytes, httpsBoundsPath)
			}
		})
	}
}
