package s3fixture

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestARequestIsSignedAsAWSSignsIt holds the fixture client's signer to five
// signatures: the PUT Object example AWS publishes for Signature Version 4,
// and four the AWS SDK for Go v2 (v1.48.0, aws/signer/v4 with URI path
// escaping off) computed outside this repository for the same requests with
// no Content-Length signed. The lifecycle and list rows are also the GET
// Bucket Lifecycle and GET Bucket examples AWS publishes; the trace and
// versioning rows are the requests the phase sends MinIO.
func TestARequestIsSignedAsAWSSignsIt(t *testing.T) {
	t.Parallel()
	documented := time.Date(2013, time.May, 24, 0, 0, 0, 0, time.UTC)
	phase := time.Date(2026, time.November, 23, 10, 0, 0, 0, time.UTC)
	versioning := `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Enabled</Status></VersioningConfiguration>`
	for _, row := range []struct {
		name, base, method, path string
		query                    url.Values
		header                   http.Header
		body                     string
		at                       time.Time
		line, signed, signature  string
	}{
		{
			name: "the documented PUT Object example", base: "https://examplebucket.s3.amazonaws.com", method: http.MethodPut,
			path: "/test$file.text", body: "Welcome to Amazon S3.", at: documented,
			header: http.Header{"Date": {"Fri, 24 May 2013 00:00:00 GMT"}, "X-Amz-Storage-Class": {"REDUCED_REDUNDANCY"}},
			line:   "/test%24file.text", signed: "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			signature: "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			name: "a subresource with no value", base: "https://examplebucket.s3.amazonaws.com", method: http.MethodGet,
			path: "/", query: url.Values{"lifecycle": {""}}, at: documented,
			line: "/?lifecycle=", signed: "host;x-amz-content-sha256;x-amz-date",
			signature: "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			name: "two parameters out of order", base: "https://examplebucket.s3.amazonaws.com", method: http.MethodGet,
			path: "/", query: url.Values{"prefix": {"J"}, "max-keys": {"2"}}, at: documented,
			line: "/?max-keys=2&prefix=J", signed: "host;x-amz-content-sha256;x-amz-date",
			signature: "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
		{
			name: "the MinIO trace", base: "https://127.0.0.1:9000", method: http.MethodGet,
			path: "/minio/admin/v3/trace", query: url.Values{"s3": {"true"}}, at: phase,
			line: "/minio/admin/v3/trace?s3=true", signed: "host;x-amz-content-sha256;x-amz-date",
			signature: "c5bcfc660424a597dc4ccead70b30ebb70717cc9b49d11176cf45b39599bf2d2",
		},
		{
			name: "a bucket configuration with its body", base: "https://127.0.0.1:9000", method: http.MethodPut,
			path: "/e2e-s3-private", query: url.Values{"versioning": {""}}, header: http.Header{"Content-Md5": {"placeholder"}},
			body: versioning, at: phase,
			line: "/e2e-s3-private?versioning=", signed: "content-md5;host;x-amz-content-sha256;x-amz-date",
			signature: "30c69a62548c5d65f7fb8b608d6caeeda4d3fd69bcf9f615531907636469a1dd",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := &Client{
				BaseURL: row.base, Region: "us-east-1",
				AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
				Now: func() time.Time { return row.at },
			}
			request, err := client.request(context.Background(), row.method, row.path, row.query, row.header, []byte(row.body))
			if err != nil {
				t.Fatalf("request() = %v", err)
			}
			if line := request.URL.RequestURI(); line != row.line {
				t.Errorf("the request line names %s, want %s", line, row.line)
			}
			scope := "AKIAIOSFODNN7EXAMPLE/" + row.at.Format("20060102") + "/us-east-1/s3/aws4_request"
			want := "AWS4-HMAC-SHA256 Credential=" + scope + ", SignedHeaders=" + row.signed + ", Signature=" + row.signature
			if got := request.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization is\n%s\nwant\n%s", got, want)
			}
			if date := request.Header.Get("X-Amz-Date"); date != row.at.Format("20060102T150405Z") {
				t.Errorf("X-Amz-Date is %q", date)
			}
		})
	}
}

// TestAQueryIsOrderedByName holds the canonical query to sorting by name
// before value: a name another name extends comes first, which sorting the
// joined pairs gets wrong, since '-' sorts before '='.
func TestAQueryIsOrderedByName(t *testing.T) {
	t.Parallel()
	if got, want := canonicalQuery(url.Values{"a-b": {"2"}, "a": {"1"}}), "a=1&a-b=2"; got != want {
		t.Errorf("canonicalQuery() = %q, want %q", got, want)
	}
	if got, want := canonicalQuery(url.Values{"k": {"b/c", "a b"}}), "k=a%20b&k=b%2Fc"; got != want {
		t.Errorf("canonicalQuery() = %q, want %q", got, want)
	}
}

// traceStream is a MinIO trace as madmin-go v3.0.109 encodes TraceInfo for
// RELEASE.2025-10-15T17-29-55Z: one JSON value per record, and a space
// written every second while nothing happens. The signed request carries its
// Authorization header, as MinIO traces every request header.
const traceStream = `  {"type":1,"nodename":"e2e-s3.ns.svc","funcname":"s3.GetObject","time":"2026-11-24T01:00:00Z","path":"/e2e-s3-private/inventory/schema.sql","dur":1000,` +
	`"http":{"request":{"time":"2026-11-24T01:00:00Z","proto":"HTTP/1.1","method":"GET","path":"/e2e-s3-private/inventory/schema.sql",` +
	`"rawquery":"versionId=0c4b9f3e-6a1d-4f8a-9b7e-1d2c3b4a5f60","headers":{"Authorization":["AWS4-HMAC-SHA256 Credential=e2e-root/20261124/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=5ecre7519nature"],` +
	`"Host":["e2e-s3.ns.svc"]},"client":"10.244.0.9"},"response":{"time":"2026-11-24T01:00:00Z","statuscode":200}}}
 {"type":2,"nodename":"e2e-s3.ns.svc","funcname":"admin.Trace","time":"2026-11-24T01:00:01Z","path":"/minio/admin/v3/trace","dur":1,` +
	`"http":{"request":{"method":"GET","path":"/minio/admin/v3/trace","headers":{"Host":["127.0.0.1:41234"]}},"response":{"statuscode":200}}}
   {"type":1,"funcname":"s3.GetObject","path":"/e2e-s3-public/orders/orders-1.0.tar.gz"}
{"type":1,"funcname":"s3.GetObject","http":{"request":{"method":"GET","path":"/e2e-s3-public/orders/orders-1.0.tar.gz",` +
	`"headers":{"Host":["e2e-s3.ns.svc"]}},"response":{"statuscode":403}}}
 `

// TestATraceIsReadAsRequests reads a recorded-shape trace: the S3 requests
// it holds, signed or not, with the version each named and the status it
// got, and nothing of an internal call or a record with no HTTP part. The
// signature the trace carries does not survive the reading.
func TestATraceIsReadAsRequests(t *testing.T) {
	t.Parallel()
	var requests []Request
	if err := decodeTrace(strings.NewReader(traceStream), func(request Request) { requests = append(requests, request) }); err != nil {
		t.Fatalf("decodeTrace() = %v", err)
	}
	want := []Request{
		{
			API: "s3.GetObject", Method: http.MethodGet, Host: "e2e-s3.ns.svc", Path: "/e2e-s3-private/inventory/schema.sql",
			VersionID: "0c4b9f3e-6a1d-4f8a-9b7e-1d2c3b4a5f60", Signed: true, Status: http.StatusOK,
		},
		{API: "s3.GetObject", Method: http.MethodGet, Host: "e2e-s3.ns.svc", Path: "/e2e-s3-public/orders/orders-1.0.tar.gz", Status: http.StatusForbidden},
	}
	if fmt.Sprint(requests) != fmt.Sprint(want) {
		t.Fatalf("the trace reads\n%+v\nwant\n%+v", requests, want)
	}
	if strings.Contains(fmt.Sprintf("%#v", requests), "5ecre7519nature") {
		t.Errorf("the reading kept the signature: %#v", requests)
	}
}

// TestATruncatedTraceFails refuses a trace that ends inside a record: it
// is a stream that broke, not one that held nothing more.
func TestATruncatedTraceFails(t *testing.T) {
	t.Parallel()
	cut := traceStream[:strings.Index(traceStream, `"response"`)]
	count := 0
	if err := decodeTrace(strings.NewReader(cut), func(Request) { count++ }); err == nil {
		t.Fatalf("decodeTrace() of a stream cut inside its first record = nil, after %d requests", count)
	}
}
