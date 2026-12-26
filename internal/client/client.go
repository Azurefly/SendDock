// Package client implements the same client protocol for desktop, CLI and service mode.
package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"filippo.io/age"

	"senddock/internal/proto"
)

type Config struct {
	Server     string             `json:"server"`
	Private    string             `json:"private,omitempty"`
	Inbox      string             `json:"inbox"`
	Name       string             `json:"name"`
	ID         string             `json:"id"`
	Member     proto.Identity     `json:"member"`
	MetaSecret string             `json:"metadata"`
	Signing    ed25519.PrivateKey `json:"signing"`
	Root       string             `json:"root"`
	Method     string             `json:"method"`
	Token      string             `json:"token"`
}
type Client struct {
	route             atomic.Pointer[proto.Transfer]
	routeMu           sync.Mutex
	routeFile         os.FileInfo
	checkedEndpoints  sync.Map // base URL -> nodeCheck
	moveMu            sync.Mutex
	candidateMu       sync.Mutex
	Dir               string
	Config            Config
	metadata          *age.HybridIdentity
	trustMu           sync.Mutex
	keys              proto.Directory
	labels            map[string]proto.Label
	cacheMu           sync.Mutex
	names             map[string]string
	exportMu          sync.Mutex
	http              *http.Client
	preferPublicUntil atomic.Int64
	uploadMu          sync.Mutex
	receiveMu         sync.Mutex
	statusMu          sync.Mutex
	lastErr           string
	lastOnline        int64
	changing          chan struct{}
	wake              chan struct{}
}

// Optional public endpoint embedded in a private build. Contains no credentials.
var DefaultServer string

func validateServer(raw string) (string, error) { return proto.ServiceURL(raw) }
func httpClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS13},
			DialContext:       (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2: true, TLSHandshakeTimeout: 7 * time.Second, IdleConnTimeout: 60 * time.Second,
			MaxIdleConnsPerHost: 6, MaxResponseHeaderBytes: 32 << 10, ResponseHeaderTimeout: 30 * time.Minute,
		},
	}
}

func rootDirs(dir string) error {
	if dir == "" {
		return errors.New("请指定配置目录")
	}
	for _, name := range []string{"outbox", "parts", "receipts", "local-errors", "invitations"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			return err
		}
	}
	return nil
}
func DefaultInbox() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Downloads", "SendDock")
}
func (c *Client) Close() { c.http.CloseIdleConnections() }

type HTTPError struct {
	Code    int
	Message string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Code) }
func Status(err error) int {
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Code
	}
	return 0
}

func (c *Client) Route() proto.Relay {
	if route := c.route.Load(); route != nil {
		return route.Move.To
	}
	return proto.Relay{Server: c.Config.Server, Private: c.Config.Private}
}
func (c *Client) Revision() int64 {
	if route := c.route.Load(); route != nil {
		return route.Move.Revision
	}
	return 0
}
func (c *Client) endpoint() string {
	route := c.Route()
	if route.Private != "" && c.preferPublicUntil.Load() <= proto.Now() {
		return route.Private
	}
	return route.Server
}
func (c *Client) Endpoint() string { return c.endpoint() }

type credentials byte

const (
	anonymous credentials = iota
	signatureOnly
	paired
)

func (c *Client) request(ctx context.Context, base, method, path string, payload []byte, headers map[string]string, auth credentials) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	if auth == paired && c.Config.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Config.Token)
	}
	req.Header.Set("User-Agent", "SendDock/"+proto.Version)
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if auth != anonymous && c.Config.Token != "" {
		proof := proto.RequestProof{ID: c.Config.ID, Time: proto.Now(), Method: method, Path: path, Nonce: proto.ID(), Body: proto.Digest(string(payload)), Range: req.Header.Get("Range"), Offset: req.Header.Get("Upload-Offset")}
		req.Header.Set("X-SD-Nonce", proof.Nonce)
		req.Header.Set("X-SD-Time", strconv.FormatInt(proof.Time, 10))
		req.Header.Set("X-SD-Digest", proof.Body)
		req.Header.Set("X-SD-Signature", proof.Sign(c.Config.Signing))
	}
	return c.http.Do(req)
}

func responseError(res *http.Response) error {
	defer res.Body.Close()
	var msg struct{ Error string }
	_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&msg)
	if msg.Error == "" {
		msg.Error = "服务响应异常，请检查地址和反向代理"
	}
	return &HTTPError{res.StatusCode, msg.Error}
}

func (c *Client) do(ctx context.Context, method, path string, payload []byte, headers map[string]string) (*http.Response, error) {
	if c.Config.Token != "" && (path == "/v1/state" || path == "/v1/heartbeat") {
		if err := c.syncRoute(); err != nil {
			return nil, err
		}
	}
	for attempt := 0; attempt < 5; attempt++ {
		route := c.Route()
		base := route.Server
		if route.Private != "" && c.preferPublicUntil.Load() <= proto.Now() {
			base = route.Private
		}
		send := func(base string) (*http.Response, error) {
			if err := c.checkEndpoint(ctx, base, route.Key); err != nil {
				return nil, err
			}
			res, err := c.request(ctx, base, method, path, payload, headers, paired)
			if err != nil {
				c.checkedEndpoints.Delete(base)
			}
			return res, err
		}
		res, err := send(base)
		if err != nil && ctx.Err() == nil && base != route.Server {
			c.preferPublicUntil.Store(proto.Now() + 60000)
			base = route.Server
			res, err = send(base)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("无法连接传输中心: %w", err)
		}
		if res.StatusCode == 421 && c.Config.Token != "" {
			var next struct{ Handoff proto.Transfer }
			if method == http.MethodHead {
				// HEAD carries no response body. Resolve a handoff that
				// happened between creating a job and checking its offset.
				res.Body.Close()
				info, e := c.relayStatus(ctx, base)
				if e != nil {
					return nil, e
				}
				if info.Forward != nil {
					next.Handoff = *info.Forward
				}
			} else {
				err = json.NewDecoder(io.LimitReader(res.Body, 16384)).Decode(&next)
				res.Body.Close()
			}
			if err != nil || !next.Handoff.Valid(c.Config.Root) {
				return nil, errors.New("管理员未授权此迁移，已保留本机地址")
			}
			if route != c.Route() {
				continue
			}
			if err = c.follow(ctx, next.Handoff); err != nil {
				return nil, err
			}
			continue
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, responseError(res)
		}
		// Readdressing an existing hub does not require a redirect. Discover
		// the new signed route on the next read/heartbeat without replaying writes.
		if c.Config.Token != "" && (path == "/v1/heartbeat" || path == "/v1/state" || path == "/v1/directory") {
			if rev, _ := strconv.ParseInt(res.Header.Get("X-SD-Revision"), 10, 64); rev > c.Revision() {
				info, err := c.relayStatus(ctx, base)
				if err == nil && info.Current != nil && info.Current.Move.Revision > c.Revision() {
					_ = c.follow(ctx, *info.Current)
				}
			}
		}
		return res, nil
	}
	return nil, errors.New("迁移路径过长，请导入最新的签名迁移凭证")
}
func (c *Client) JSON(ctx context.Context, method, path string, in, out any) error {
	var b []byte
	var e error
	if in != nil {
		b, e = json.Marshal(in)
		if e != nil {
			return e
		}
	}
	ttl := 25 * time.Second
	if strings.HasSuffix(path, "/commit") {
		ttl = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, ttl)
	defer cancel()
	res, e := c.do(ctx, method, path, b, map[string]string{"Content-Type": "application/json"})
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if out == nil {
		_, err := io.Copy(io.Discard, io.LimitReader(res.Body, 65536))
		return err
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 128<<20)).Decode(out); err != nil {
		return fmt.Errorf("服务响应不是预期的数据: %w", err)
	}
	return nil
}
func (c *Client) Heartbeat(ctx context.Context) (jobs []proto.Job, err error) {
	route := "public"
	if c.endpoint() == c.Route().Private {
		route = "private"
	} else if strings.HasPrefix(c.endpoint(), "http://") {
		route = "loopback"
	}
	free := proto.Available(c.Config.Inbox)
	if free >= 0 {
		free = free / (1 << 30) * (1 << 30)
	}
	err = c.JSON(ctx, "POST", "/v1/heartbeat", map[string]any{"paused": c.Paused(), "free": free, "route": route, "revision": c.Revision()}, &jobs)
	if err == nil && len(jobs) > 0 {
		if err = c.refreshDirectory(ctx); err != nil {
			return nil, err
		}
		for i := range jobs {
			if err = c.checkJob(&jobs[i], true); err != nil {
				return nil, err
			}
		}
	}
	return
}
func (c *Client) Action(ctx context.Context, id, action string) error {
	if !proto.ValidID(id) {
		return errors.New("无效标识")
	}
	switch action {
	case "revoke":
		return c.Admin(ctx, id, "revoke", "")
	case "cancel":
		return c.JSON(ctx, "DELETE", "/v1/jobs/"+id, nil, nil)
	case "retry":
		return c.JSON(ctx, "POST", "/v1/jobs/"+id+"/retry", nil, nil)
	}
	return errors.New("未知操作")
}
func (c *Client) Paused() bool {
	_, e := os.Stat(filepath.Join(c.Dir, "paused"))
	return !os.IsNotExist(e)
}
func (c *Client) Pause(yes bool) error {
	name := filepath.Join(c.Dir, "paused")
	defer c.Wake()
	if yes {
		return proto.Atomic(name, []byte("1"))
	}
	e := os.Remove(name)
	if os.IsNotExist(e) {
		return nil
	}
	return e
}

func (c *Client) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
	c.signal()
}

// Notify refreshes a desktop when a local process hands over selected files.
func (c *Client) Notify() { c.signal() }
func (c *Client) signal() {
	c.statusMu.Lock()
	close(c.changing)
	c.changing = make(chan struct{})
	c.statusMu.Unlock()
}
func (c *Client) Changed() <-chan struct{} {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	return c.changing
}
func (c *Client) Health() (int64, string) {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	return c.lastOnline, c.lastErr
}
func (c *Client) status(err error) {
	c.statusMu.Lock()
	if err == nil {
		c.lastOnline = proto.Now()
		c.lastErr = ""
	} else {
		c.lastErr = proto.Check(err).Error()
	}
	c.statusMu.Unlock()
}
