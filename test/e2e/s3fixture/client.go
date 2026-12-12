package s3fixture

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5" // #nosec G501 -- Content-MD5 is what the S3 API asks a configuration body to carry, not a security check
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Client stores the phase's buckets and objects in MinIO, signed with
// Signature Version 4 as the root user. It reaches the server through a port
// forward, so BaseURL names the forwarded address and the transport names the
// Service the certificate was issued for.
type Client struct {
	// BaseURL is https:// and the forwarded authority, with no path.
	BaseURL string
	// HTTP sends the requests; its transport trusts the phase's CA.
	HTTP *http.Client
	// Region is the region the requests are signed for.
	Region string
	// AccessKeyID and SecretAccessKey are the root user's key pair.
	AccessKeyID, SecretAccessKey string
	// Now dates each signature; nil is the wall clock.
	Now func() time.Time
}

// maxResponseBytes bounds what the client reads of an answer: an error
// document or an empty body.
const maxResponseBytes = 64 << 10

// CreateBucket creates bucket, and accepts one the root user already owns,
// so a phase that runs again finds its buckets as it left them.
func (c *Client) CreateBucket(ctx context.Context, bucket string) error {
	status, body, _, err := c.send(ctx, http.MethodPut, "/"+bucket, nil, nil, nil)
	switch {
	case err != nil:
		return err
	case status == http.StatusOK:
		return nil
	case status == http.StatusConflict && strings.Contains(string(body), "<Code>BucketAlreadyOwnedByYou</Code>"):
		return nil
	}
	return answerError("create bucket "+bucket, status, body)
}

// EnableVersioning has bucket keep every version of each key.
func (c *Client) EnableVersioning(ctx context.Context, bucket string) error {
	body := []byte(`<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Enabled</Status></VersioningConfiguration>`)
	return c.configure(ctx, bucket, "versioning", body)
}

// AllowAnonymousRead lets an unsigned request read any object of bucket, and
// any version of one.
func (c *Client) AllowAnonymousRead(ctx context.Context, bucket string) error {
	policy, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect": "Allow", "Principal": map[string]any{"AWS": []string{"*"}},
			"Action":   []string{"s3:GetObject", "s3:GetObjectVersion"},
			"Resource": []string{"arn:aws:s3:::" + bucket + "/*"},
		}},
	})
	if err != nil {
		return err
	}
	return c.configure(ctx, bucket, "policy", policy)
}

func (c *Client) configure(ctx context.Context, bucket, subresource string, body []byte) error {
	sum := md5.Sum(body) // #nosec G401 -- see the import
	header := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}}
	status, answer, _, err := c.send(ctx, http.MethodPut, "/"+bucket, url.Values{subresource: {""}}, header, body)
	switch {
	case err != nil:
		return err
	case status == http.StatusOK || status == http.StatusNoContent:
		return nil
	}
	return answerError("set the "+subresource+" of "+bucket, status, answer)
}

// Put stores data under key and returns the version the server gave it,
// which is empty in a bucket that keeps no versions.
func (c *Client) Put(ctx context.Context, bucket, key string, data []byte) (string, error) {
	status, body, header, err := c.send(ctx, http.MethodPut, "/"+bucket+"/"+key, nil, nil, data)
	switch {
	case err != nil:
		return "", err
	case status != http.StatusOK:
		return "", answerError("put s3://"+bucket+"/"+key, status, body)
	}
	version := header.Get("X-Amz-Version-Id")
	if version == "null" {
		version = ""
	}
	return version, nil
}

func (c *Client) send(ctx context.Context, method, path string, query url.Values, header http.Header, body []byte) (int, []byte, http.Header, error) {
	request, err := c.request(ctx, method, path, query, header, body)
	if err != nil {
		return 0, nil, nil, err
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	return response.StatusCode, answer, response.Header, nil
}

// request is a signed request for path under BaseURL.
func (c *Client) request(ctx context.Context, method, path string, query url.Values, header http.Header, body []byte) (*http.Request, error) {
	target := strings.TrimSuffix(c.BaseURL, "/") + escapePath(path)
	if len(query) > 0 {
		target += "?" + canonicalQuery(query)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.ContentLength = int64(len(body))
	for name, values := range header {
		request.Header[name] = slices.Clone(values)
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	sum := sha256.Sum256(body)
	sign(request, c.AccessKeyID, c.SecretAccessKey, c.Region, hex.EncodeToString(sum[:]), now())
	return request, nil
}

// sign adds the Signature Version 4 headers to request: the date, the payload
// digest, and an Authorization that covers the host and every header the
// request carries.
func sign(request *http.Request, accessKeyID, secretAccessKey, region, payload string, at time.Time) {
	stamp := at.UTC().Format("20060102T150405Z")
	day := stamp[:8]
	request.Header.Set("X-Amz-Date", stamp)
	request.Header.Set("X-Amz-Content-Sha256", payload)
	host := request.Host
	if host == "" {
		host = request.URL.Host
	}
	values := map[string]string{"host": host}
	for name, value := range request.Header {
		lower := strings.ToLower(name)
		if lower == "authorization" {
			continue
		}
		trimmed := make([]string, len(value))
		for index, each := range value {
			trimmed[index] = strings.Join(strings.Fields(each), " ")
		}
		values[lower] = strings.Join(trimmed, ",")
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	var headers strings.Builder
	for _, name := range names {
		headers.WriteString(name + ":" + values[name] + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{
		request.Method, escapePath(request.URL.Path), canonicalQuery(request.URL.Query()), headers.String(), signed, payload,
	}, "\n")
	scope := day + "/" + region + "/s3/aws4_request"
	digest := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(digest[:])
	key := hmacOf([]byte("AWS4"+secretAccessKey), day)
	key = hmacOf(key, region)
	key = hmacOf(key, "s3")
	key = hmacOf(key, "aws4_request")
	signature := hex.EncodeToString(hmacOf(key, toSign))
	request.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKeyID+"/"+scope+
		", SignedHeaders="+signed+", Signature="+signature)
}

func hmacOf(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

// escapePath encodes every byte of path but the unreserved ones and the
// slash, as the canonical request and the request line both need.
func escapePath(path string) string {
	var out strings.Builder
	for index := range len(path) {
		b := path[index]
		if b == '/' || unreserved(b) {
			out.WriteByte(b)
			continue
		}
		fmt.Fprintf(&out, "%%%02X", b)
	}
	return out.String()
}

// canonicalQuery is query sorted by encoded name and then value, each encoded
// as a path element is, slashes included. The pairs sort as two fields: a
// name that another name extends sorts first, which "name=value" strings do
// not, since '-' sorts before '='.
func canonicalQuery(query url.Values) string {
	pairs := make([][2]string, 0, len(query))
	for name, values := range query {
		for _, value := range values {
			pairs = append(pairs, [2]string{escapeElement(name), escapeElement(value)})
		}
	}
	slices.SortFunc(pairs, func(a, b [2]string) int {
		if order := strings.Compare(a[0], b[0]); order != 0 {
			return order
		}
		return strings.Compare(a[1], b[1])
	})
	joined := make([]string, len(pairs))
	for index, pair := range pairs {
		joined[index] = pair[0] + "=" + pair[1]
	}
	return strings.Join(joined, "&")
}

func escapeElement(value string) string {
	return strings.ReplaceAll(escapePath(value), "/", "%2F")
}

func unreserved(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '-' || b == '_' || b == '.' || b == '~'
}

// answerError names an answer the client did not expect by its status and
// the error code the server gave, never the document itself.
func answerError(what string, status int, body []byte) error {
	code := "no error code"
	if _, rest, found := strings.Cut(string(body), "<Code>"); found {
		if value, _, closed := strings.Cut(rest, "</Code>"); closed && len(value) <= 64 {
			code = value
		}
	}
	return errors.New(what + ": answered " + http.StatusText(status) + ", " + code)
}
