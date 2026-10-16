package httpapi

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// 注入器只属于专项测试实例；不改写主机网络、签名、R2 返回内容或全局客户端。
type r2FaultRule struct {
	Operation, Key, Mode string
	ContinuationOnly     bool
	Part                 string
	MaxHits              int
	Limit                int64
	Before, After        func(int) error
	hits                 int
	injected             int
}

type r2WireEvent struct {
	Seq           int               `json:"seq"`
	Phase         string            `json:"phase"`
	Operation     string            `json:"operation"`
	Key           string            `json:"key,omitempty"`
	Continuation  bool              `json:"continuation,omitempty"`
	Part          string            `json:"part,omitempty"`
	Fault         string            `json:"fault,omitempty"`
	Hit           int               `json:"hit,omitempty"`
	Injected      bool              `json:"injected,omitempty"`
	Forwarded     bool              `json:"forwarded"`
	Status        int               `json:"upstreamStatus,omitempty"`
	ETag          string            `json:"etag,omitempty"`
	RequestBytes  int64             `json:"requestBytes"`
	ResponseBytes int64             `json:"responseBytes"`
	Error         string            `json:"error,omitempty"`
	Listed        []r2ListedVersion `json:"listed,omitempty"`
}

type r2ListedVersion struct {
	Key  string `json:"key"`
	ETag string `json:"etag"`
	Size int64  `json:"size"`
}

type r2FaultClient struct {
	base                     aws.HTTPClient
	endpoint, bucket, prefix string
	mu                       sync.Mutex
	rule                     *r2FaultRule
	phase                    string
	events                   []*r2WireEvent
}

func (c *r2FaultClient) set(rule *r2FaultRule) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rule = rule
}
func (c *r2FaultClient) setPhase(phase string) { c.mu.Lock(); c.phase = phase; c.mu.Unlock() }
func (c *r2FaultClient) evidence() []r2WireEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]r2WireEvent, len(c.events))
	for i, e := range c.events {
		out[i] = *e
	}
	return out
}
func (c *r2FaultClient) update(e *r2WireEvent, fn func(*r2WireEvent)) {
	c.mu.Lock()
	fn(e)
	c.mu.Unlock()
}

func r2Operation(r *http.Request, bucket string) (string, string) {
	q := r.URL.Query()
	key := strings.TrimPrefix(r.URL.Path, "/"+bucket+"/")
	if r.URL.Path == "/"+bucket || r.URL.Path == "/"+bucket+"/" {
		key = ""
	}
	switch {
	case q.Get("list-type") == "2":
		return "ListObjectsV2", ""
	case q.Has("uploads") && r.Method == "POST":
		return "CreateMultipartUpload", key
	case q.Has("uploadId") && r.Method == "PUT":
		return "UploadPart", key
	case q.Has("uploadId") && r.Method == "POST":
		return "CompleteMultipartUpload", key
	case q.Has("uploadId") && r.Method == "DELETE":
		return "AbortMultipartUpload", key
	case r.Method == "PUT":
		return "PutObject", key
	case r.Method == "GET":
		return "GetObject", key
	case r.Method == "DELETE":
		return "DeleteObject", key
	case r.Method == "HEAD" && key == "":
		return "HeadBucket", key
	default:
		return r.Method, key
	}
}

type r2Timeout struct{}

func (r2Timeout) Error() string   { return "injected client timeout" }
func (r2Timeout) Timeout() bool   { return true }
func (r2Timeout) Temporary() bool { return true }
func r2TimedFault(ctx context.Context) error {
	timer := time.NewTimer(30 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return r2Timeout{}
	}
}

// r2FaultBody 保留实际流式读取，达到已记录的字节边界后才注入错误。
type r2FaultBody struct {
	io.ReadCloser
	ctx       context.Context
	remaining int64
	mode      string
	observed  func(int64)
	inject    func()
}

func (b *r2FaultBody) Read(p []byte) (int, error) {
	if b.mode != "" && b.remaining <= 0 {
		if b.inject != nil {
			b.inject()
		}
		if strings.Contains(b.mode, "timeout") {
			return 0, r2TimedFault(b.ctx)
		}
		return 0, io.ErrUnexpectedEOF
	}
	if b.mode != "" && int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	if b.observed != nil {
		b.observed(int64(n))
	}
	return n, err
}

func (c *r2FaultClient) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme+"://"+req.URL.Host != c.endpoint {
		return nil, errors.New("test endpoint guard rejected request")
	}
	op, key := r2Operation(req, c.bucket)
	if key != "" && !strings.HasPrefix(key, c.prefix) {
		return nil, errors.New("test prefix guard rejected request")
	}
	if req.URL.Path != "/"+c.bucket && !strings.HasPrefix(req.URL.Path, "/"+c.bucket+"/") {
		return nil, errors.New("test bucket guard rejected request")
	}
	c.mu.Lock()
	e := &r2WireEvent{Seq: len(c.events) + 1, Phase: c.phase, Operation: op, Key: key, Continuation: req.URL.Query().Get("continuation-token") != "", Part: req.URL.Query().Get("partNumber")}
	rule := c.rule
	if rule != nil && rule.Operation == op && (rule.Key == "" || rule.Key == key) && (!rule.ContinuationOnly || e.Continuation) && (rule.Part == "" || e.Part == rule.Part) && (rule.MaxHits == 0 || rule.hits < rule.MaxHits) {
		rule.hits++
		e.Hit = rule.hits
		e.Fault = rule.Mode
	} else {
		rule = nil
	}
	c.events = append(c.events, e)
	c.mu.Unlock()
	inject := func() {
		c.update(e, func(e *r2WireEvent) {
			if !e.Injected {
				e.Injected = true
				rule.injected++
			}
		})
	}
	fail := func(err error) (*http.Response, error) {
		// 仅保存分类，原始 URL、请求头和错误串不进入证据。
		c.update(e, func(e *r2WireEvent) { e.Error = "transport-or-injected-error" })
		return nil, err
	}
	if rule != nil && rule.Before != nil {
		if err := rule.Before(e.Hit); err != nil {
			return fail(err)
		}
	}
	if rule != nil {
		switch rule.Mode {
		case "before":
			inject()
			return fail(syscall.ECONNRESET)
		case "timeout":
			inject()
			return fail(r2TimedFault(req.Context()))
		}
	}
	copyReq := req.Clone(req.Context())
	if req.Body != nil {
		mode := ""
		limit := int64(0)
		if rule != nil && strings.HasPrefix(rule.Mode, "request-") {
			mode, limit = rule.Mode, rule.Limit
		}
		copyReq.Body = &r2FaultBody{ReadCloser: req.Body, ctx: req.Context(), mode: mode, remaining: limit, inject: inject, observed: func(n int64) { c.update(e, func(e *r2WireEvent) { e.RequestBytes += n }) }}
	}
	c.update(e, func(e *r2WireEvent) { e.Forwarded = true })
	response, err := c.base.Do(copyReq)
	if err != nil {
		return fail(err)
	}
	c.update(e, func(e *r2WireEvent) { e.Status = response.StatusCode; e.ETag = response.Header.Get("ETag") })
	if op == "ListObjectsV2" && response.StatusCode == 200 {
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return fail(err)
		}
		var listed struct{ Contents []r2ListedVersion }
		if err = xml.Unmarshal(data, &listed); err != nil {
			return fail(err)
		}
		for _, item := range listed.Contents {
			if !strings.HasPrefix(item.Key, c.prefix) {
				return fail(errors.New("foreign object appeared; whole sync rejected"))
			}
		}
		c.update(e, func(e *r2WireEvent) { e.Listed = listed.Contents })
		response.Body = io.NopCloser(bytes.NewReader(data))
	}
	if rule != nil && rule.After != nil {
		if err := rule.After(e.Hit); err != nil {
			response.Body.Close()
			return fail(err)
		}
	}
	if rule != nil && rule.Mode == "lost" {
		n, readErr := io.Copy(io.Discard, response.Body)
		response.Body.Close()
		c.update(e, func(e *r2WireEvent) { e.ResponseBytes = n })
		if readErr != nil {
			return fail(readErr)
		}
		inject()
		return fail(syscall.ECONNRESET)
	}
	mode := ""
	limit := int64(0)
	if rule != nil && strings.HasPrefix(rule.Mode, "body") {
		mode, limit = rule.Mode, rule.Limit
	}
	response.Body = &r2FaultBody{ReadCloser: response.Body, ctx: req.Context(), remaining: limit, mode: mode, inject: inject, observed: func(n int64) { c.update(e, func(e *r2WireEvent) { e.ResponseBytes += n }) }}
	return response, nil
}

// 离线检查注入点确实位于转发前、流中或响应后，而不是仅改变测试期望。
func TestR2FaultClientBoundaries(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == "PUT" {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		w.Header().Set("Content-Length", "8")
		_, _ = io.WriteString(w, "12345678")
	}))
	defer server.Close()
	for _, mode := range []string{"before", "timeout", "lost", "body", "body-timeout", "request-body", "request-timeout"} {
		t.Run(mode, func(t *testing.T) {
			client := &r2FaultClient{base: server.Client(), endpoint: server.URL, bucket: "bucket", prefix: "test-"}
			method, op := "GET", "GetObject"
			if strings.HasPrefix(mode, "request-") {
				method, op = "PUT", "PutObject"
			}
			rule := &r2FaultRule{Operation: op, Key: "test-key", Mode: mode, Limit: 3}
			client.set(rule)
			req, _ := http.NewRequest(method, server.URL+"/bucket/test-key", strings.NewReader("abcdefgh"))
			before := calls.Load()
			response, err := client.Do(req)
			if response != nil {
				data, readErr := io.ReadAll(response.Body)
				response.Body.Close()
				if len(data) != 3 || readErr == nil {
					t.Fatalf("body fault bytes=%d error=%v", len(data), readErr)
				}
			} else if err == nil {
				t.Fatal("fault did not return error")
			}
			events := client.evidence()
			if len(events) != 1 || events[0].Hit != 1 || !events[0].Injected {
				t.Fatal(events)
			}
			if mode == "before" || mode == "timeout" {
				if calls.Load() != before || events[0].Forwarded {
					t.Fatal("preflight fault reached upstream")
				}
			} else if !events[0].Forwarded {
				t.Fatal("stream/response fault did not forward")
			}
			if mode == "lost" && events[0].Status != 200 {
				t.Fatal("lost response lacked upstream success")
			}
		})
	}
	client := &r2FaultClient{base: server.Client(), endpoint: server.URL, bucket: "bucket", prefix: "test-"}
	req, _ := http.NewRequest("DELETE", server.URL+"/bucket/foreign", nil)
	before := calls.Load()
	if _, err := client.Do(req); err == nil || calls.Load() != before {
		t.Fatal("scope guard forwarded foreign mutation")
	}
}

// 全桶列举遇到外来 key 必须拒绝整份清单，不能过滤后交给同步算法。
func TestR2FaultClientRejectsForeignListing(t *testing.T) {
	body := `<ListBucketResult><Contents><Key>test-owned</Key></Contents><Contents><Key>foreign</Key></Contents></ListBucketResult>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	client := &r2FaultClient{base: server.Client(), endpoint: server.URL, bucket: "bucket", prefix: "test-"}
	req, _ := http.NewRequest("GET", server.URL+"/bucket?list-type=2", nil)
	if response, err := client.Do(req); err == nil || response != nil {
		t.Fatal("foreign listing was filtered or accepted")
	}
	if events := client.evidence(); len(events) != 1 || !events[0].Forwarded || events[0].Status != 200 || events[0].Error == "" {
		t.Fatal("missing actual listing and rejection evidence")
	}
}
