package s3fixture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// Request is one S3 API request MinIO traced, reduced to what the phase reads
// of it. The trace carries every request header, the Authorization header and
// its signature among them; the reader keeps only whether a request was
// signed, and drops the headers as it decodes each record.
type Request struct {
	// API is MinIO's name for the call, such as s3.GetObject.
	API string
	// Method and Host are the request's, Host as the client named the
	// server: the Service name for a Pod, the forwarded address for this
	// client.
	Method, Host string
	// Path is the request's path, /bucket/key.
	Path string
	// VersionID is the version the request named, if it named one.
	VersionID string
	// Signed is a request that carried a Signature Version 4 Authorization
	// header or a presigned query.
	Signed bool
	// Status is the status MinIO answered with.
	Status int
}

// Trace collects the S3 requests MinIO serves while it is open.
type Trace struct {
	mu       sync.Mutex
	requests []Request
	ended    error
	closed   bool
	cancel   context.CancelFunc
	done     chan struct{}
}

// OpenTrace asks MinIO for the S3 requests it serves from now on, and
// collects them until Close. MinIO starts tracing when the request arrives,
// before it answers, so every request sent after OpenTrace returns is in the
// trace.
func (c *Client) OpenTrace(ctx context.Context) (*Trace, error) {
	ctx, cancel := context.WithCancel(ctx)
	request, err := c.request(ctx, http.MethodGet, "/minio/admin/v3/trace", url.Values{"s3": {"true"}}, nil, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	// The stream outlives any timeout the client sets for one request.
	streaming := *c.HTTP
	streaming.Timeout = 0
	response, err := streaming.Do(request)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open the trace: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
		_ = response.Body.Close()
		cancel()
		return nil, answerError("open the trace", response.StatusCode, body)
	}
	trace := &Trace{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(trace.done)
		defer func() { _ = response.Body.Close() }()
		err := decodeTrace(response.Body, trace.add)
		trace.mu.Lock()
		defer trace.mu.Unlock()
		if err == nil {
			err = errors.New("MinIO ended the trace")
		}
		trace.ended = err
	}()
	return trace, nil
}

func (t *Trace) add(request Request) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = append(t.requests, request)
}

// Requests is every request traced so far. It fails once the stream ended
// other than by Close: a trace that stopped early reads exactly like
// requests that never came.
func (t *Trace) Requests() ([]Request, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended != nil && !t.closed {
		return nil, fmt.Errorf("the trace stopped after %d requests: %w", len(t.requests), t.ended)
	}
	return slices.Clone(t.requests), nil
}

// Close ends the trace and waits for its reader.
func (t *Trace) Close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.cancel()
	<-t.done
}

// traceRecord is the part of a MinIO trace record the reader decodes.
type traceRecord struct {
	FuncName string `json:"funcname"`
	HTTP     *struct {
		Request struct {
			Method   string              `json:"method"`
			Path     string              `json:"path"`
			RawQuery string              `json:"rawquery"`
			Headers  map[string][]string `json:"headers"`
		} `json:"request"`
		Response struct {
			StatusCode int `json:"statuscode"`
		} `json:"response"`
	} `json:"http"`
}

// decodeTrace reads trace records from stream until it ends, and hands add
// each S3 API request. MinIO writes a space between records while it has
// nothing to send, which the decoder skips. A record of an internal call, or
// one with no HTTP part, is not an S3 request.
func decodeTrace(stream io.Reader, add func(Request)) error {
	decoder := json.NewDecoder(stream)
	for {
		var record traceRecord
		if err := decoder.Decode(&record); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if !strings.HasPrefix(record.FuncName, "s3.") || record.HTTP == nil {
			continue
		}
		request := record.HTTP.Request
		query, err := url.ParseQuery(request.RawQuery)
		if err != nil {
			query = url.Values{}
		}
		header := http.Header(request.Headers)
		add(Request{
			API: record.FuncName, Method: request.Method, Host: header.Get("Host"), Path: request.Path,
			VersionID: query.Get("versionId"),
			Signed:    header.Get("Authorization") != "" || query.Get("X-Amz-Signature") != "",
			Status:    record.HTTP.Response.StatusCode,
		})
	}
}
