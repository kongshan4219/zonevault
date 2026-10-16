package perfbaseline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type client struct {
	base                  string
	http                  *http.Client
	records               *records
	readBytes, writeBytes *atomic.Int64
	fixtureWrites         *atomic.Int64
	fixtureLimit          int64
	fault                 *atomic.Pointer[string]
}

func newClient(base string, r *records) *client {
	jar, _ := cookiejar.New(nil)
	return &client{base: base, records: r, http: &http.Client{Jar: jar, Timeout: 300 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConns: 64, MaxIdleConnsPerHost: 32, MaxConnsPerHost: 32, ForceAttemptHTTP2: false, DisableCompression: true}}}
}
func (c *client) json(ctx context.Context, method, path string, body any, want int, out any) error {
	var r io.Reader
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			return e
		}
		r = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.http.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if e != nil {
		return e
	}
	if resp.StatusCode != want {
		return fmt.Errorf("%s %s: HTTP %d: %.500s", method, path, resp.StatusCode, b)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}
func (c *client) login(ctx context.Context, name, password string) error {
	return c.json(ctx, "POST", "/api/v1/auth/login", map[string]string{"username": name, "password": password}, 200, nil)
}
func (c *client) folder(ctx context.Context, name, parent string) (string, error) {
	var n struct{ ID string }
	var p any
	if parent != "" {
		p = parent
	}
	e := c.json(ctx, "POST", "/api/v1/files/folders", map[string]any{"name": name, "parentId": p}, 201, &n)
	return n.ID, e
}

// upload 流式 multipart，声明准确 Content-Length；不自动重试背压。
func (c *client) upload(ctx context.Context, o *object, phase string, scheduled int64) error {
	if c.writeBytes != nil && c.writeBytes.Add(o.Size) > budgetWriteBytes {
		return c.budgetError("cumulative write budget exceeded")
	}
	if c.fixtureWrites != nil && c.fixtureWrites.Add(o.Size) > c.fixtureLimit {
		return c.budgetError("fixture write budget exceeded")
	}
	var prefix bytes.Buffer
	w := multipart.NewWriter(&prefix)
	_ = w.SetBoundary("zvperf-fixed-boundary")
	_ = w.WriteField("sha256", o.SHA)
	if o.Parent != "" {
		_ = w.WriteField("parentId", o.Parent)
	}
	if _, e := w.CreateFormFile("file", o.Name); e != nil {
		return e
	}
	suffix := "\r\n--" + w.Boundary() + "--\r\n"
	reader := io.MultiReader(bytes.NewReader(prefix.Bytes()), payload(o.Seed, 0, o.Size), strings.NewReader(suffix))
	req, e := http.NewRequestWithContext(ctx, "POST", c.base+"/api/v1/files/upload", reader)
	if e != nil {
		return e
	}
	req.ContentLength = int64(prefix.Len()) + o.Size + int64(len(suffix))
	req.Header.Set("Content-Type", w.FormDataContentType())
	x := requestRecord{Op: "upload-" + strconv.FormatInt(o.Size, 10), Phase: phase, Name: o.Name, Scheduled: scheduled, Bytes: o.Size}
	var first atomic.Int64
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotFirstResponseByte: func() { first.Store(mono()) }}))
	x.Start = mono()
	o.Attempted = true
	resp, e := c.http.Do(req)
	if e != nil {
		recordError(&x, e)
	} else {
		x.Status = resp.StatusCode
		b, re := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if re != nil {
			recordError(&x, re)
			e = re
		}
		var reply struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &reply)
		x.Code = reply.Error.Code
		o.Accepted = resp.StatusCode == 202 && e == nil
		if !o.Accepted && e == nil {
			e = fmt.Errorf("upload HTTP %d %s", x.Status, x.Code)
		}
	}
	x.First = first.Load()
	x.End = mono()
	c.records.add(x)
	return e
}

func (c *client) download(ctx context.Context, o object, phase string, offset, length int64, scheduled int64) error {
	isRange := length > 0
	if length == 0 {
		length = o.Size
	}
	if c.readBytes != nil && c.readBytes.Add(length) > budgetReadBytes {
		return c.budgetError("cumulative read budget exceeded")
	}
	path := "/api/v1/files/" + o.ID + "/content"
	req, e := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if e != nil {
		return e
	}
	op := "download-" + strconv.FormatInt(o.Size, 10)
	expected := o.SHA
	want := 200
	if isRange {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
		op = "range-" + strconv.FormatInt(o.Size, 10)
		expected = digest(o.Seed, offset, length)
		want = 206
	}
	x := requestRecord{Op: op, Phase: phase, Name: o.Name, Scheduled: scheduled}
	var first atomic.Int64
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotFirstResponseByte: func() { first.Store(mono()) }}))
	x.Start = mono()
	resp, e := c.http.Do(req)
	if e == nil {
		x.Status = resp.StatusCode
		h := sha256.New()
		x.Bytes, e = io.Copy(h, resp.Body)
		resp.Body.Close()
		if e == nil && (x.Status != want || x.Bytes != length || hex.EncodeToString(h.Sum(nil)) != expected) {
			e = fmt.Errorf("download integrity/status mismatch: status=%d bytes=%d want=%d", x.Status, x.Bytes, length)
		}
		if e == nil && want == 206 && resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, o.Size) {
			e = fmt.Errorf("invalid Content-Range")
		}
	}
	if e != nil {
		recordError(&x, e)
	}
	x.First = first.Load()
	x.End = mono()
	c.records.add(x)
	return e
}

type node struct {
	ID, Name, Type string
	SizeBytes      int64
	ParentID       *string
	Path           string
}

func (c *client) list(ctx context.Context, parent string) ([]node, error) {
	var all []node
	for page := 1; ; page++ {
		var v struct {
			Items []node
			Total int
		}
		p := "/api/v1/files?pageSize=200&page=" + strconv.Itoa(page)
		if parent != "" {
			p += "&parentId=" + url.QueryEscape(parent)
		}
		if e := c.json(ctx, "GET", p, nil, 200, &v); e != nil {
			return nil, e
		}
		all = append(all, v.Items...)
		if len(all) >= v.Total {
			return all, nil
		}
		if len(v.Items) == 0 {
			return nil, fmt.Errorf("pagination made no progress")
		}
	}
}

func (c *client) budgetError(s string) error {
	if c.fault != nil {
		c.fault.CompareAndSwap(nil, &s)
	}
	return fmt.Errorf("%s", s)
}

func (c *client) metadata(ctx context.Context, path, op, phase string, scheduled int64) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	x := requestRecord{Op: op, Phase: phase, Scheduled: scheduled, Start: mono()}
	req, _ := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	resp, e := c.http.Do(req)
	if e == nil {
		x.First = mono()
		x.Status = resp.StatusCode
		var b []byte
		b, e = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		x.Bytes = int64(len(b))
		resp.Body.Close()
		if x.Status != 200 {
			e = fmt.Errorf("metadata HTTP %d", x.Status)
		}
		if e == nil && !json.Valid(b) {
			e = fmt.Errorf("invalid metadata JSON")
		}
	}
	if e != nil {
		recordError(&x, e)
	}
	x.End = mono()
	c.records.add(x)
	return e
}
