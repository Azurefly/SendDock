package hub

import (
	"database/sql"
	"encoding/json"
	"errors"

	"fmt"
	"io"
	"log"
	"net/http"
	"senddock/internal/proto"
	"strings"
	"time"
)

type apiError struct {
	code    int
	message string
}

func (e *apiError) Error() string  { return e.message }
func bad(code int, s string) error { return &apiError{code, s} }
func statusOf(err error) int {
	if err == nil {
		return 200
	}
	var e *apiError
	if errors.As(err, &e) {
		return e.code
	}
	return 500
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, err error) {
	msg := err.Error()
	status := statusOf(err)
	if status == 500 {
		log.Printf("服务端错误: %v", err)
		msg = "服务端读写异常，请检查空间和日志"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}
func parse(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(b) > 1<<20 || json.Unmarshal(b, v) != nil {
		return bad(400, "请求内容无效")
	}
	return nil
}

type endpoint func(http.ResponseWriter, *http.Request, proto.Device) error

func (h *Hub) authorized(fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		events := r.URL.Path == "/v1/events"
		if events {
			h.moveMu.RLock()
			defer func() {
				if events {
					h.moveMu.RUnlock()
				}
			}()
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(token) < 20 || len(token) > 128 {
			fail(w, bad(401, "请先配对设备"))
			return
		}
		d, err := h.auth(token)
		if errors.Is(err, sql.ErrNoRows) {
			var pending int
			if h.db.QueryRow("SELECT count(*) FROM pending WHERE token=? AND expires>?", proto.Digest(token), proto.Now()).Scan(&pending) == nil && pending > 0 {
				err = bad(423, "正在等待管理员批准")
			} else {
				err = bad(401, "凭证无效、申请已过期或设备已被移除")
			}
		}
		if err == nil {
			err = h.verifyRequest(r, d)
			if err == nil {
				if !strings.HasPrefix(r.URL.Path, "/v1/move/") {
					if h.redirectOrHold(w, r) {
						return
					}
				}
				if events {
					events = false
					h.moveMu.RUnlock()
				}
				err = fn(w, r, d)
			}
		}
		if err != nil {
			fail(w, err)
		}
	}
}
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	if h.cfg.InstallerDir != "" {
		mux.HandleFunc("GET /{$}", h.portal)
		mux.HandleFunc("POST /installer", h.packageDownload)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "version": proto.Version})
	})
	h.moveEndpoints(mux)
	h.enrollmentEndpoints(mux)
	mux.HandleFunc("GET /v1/directory", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		v, e := h.directory()
		if e == nil {
			writeJSON(w, 200, v)
		}
		return e
	}))
	mux.HandleFunc("GET /v1/state", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		s, e := h.state(d.ID)
		if e == nil {
			writeJSON(w, 200, s)
		}
		return e
	}))
	mux.HandleFunc("GET /v1/events", h.authorized(h.events))
	mux.HandleFunc("POST /v1/heartbeat", h.authorized(h.heartbeat))
	mux.HandleFunc("POST /v1/invites", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		if !d.Owner {
			return bad(403, "仅管理员可生成配对码")
		}
		var offer proto.Offer
		if e := parse(r, &offer); e != nil {
			return e
		}
		v, e := h.deviceInvite(offer)
		if e == nil {
			writeJSON(w, 201, v)
		}
		return e
	}))
	mux.HandleFunc("POST /v1/jobs", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		var m proto.Meta
		if e := parse(r, &m); e != nil {
			return e
		}
		if m.Name != proto.OpaqueName || !m.ValidSignature(proto.Identity{ID: d.ID, Verify: d.Verify}) {
			return bad(403, "发送签名无效")
		}
		j, e := h.create(d.ID, m)
		if e == nil {
			writeJSON(w, 201, j)
		}
		return e
	}))
	mux.HandleFunc("GET /v1/jobs/{id}", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		j, e := h.job(r.PathValue("id"))
		if e == nil {
			writeJSON(w, 200, j)
		}
		return e
	}))
	mux.HandleFunc("OPTIONS /v1/jobs/{id}/content", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		w.Header().Set("Tus-Version", proto.Tus)
		w.WriteHeader(204)
		return nil
	}))
	mux.HandleFunc("HEAD /v1/jobs/{id}/content", h.authorized(h.head))
	mux.HandleFunc("PATCH /v1/jobs/{id}/content", h.authorized(h.patch))
	mux.HandleFunc("GET /v1/jobs/{id}/content", h.authorized(h.receive))
	mux.HandleFunc("POST /v1/jobs/{id}/commit", h.authorized(h.commit))
	mux.HandleFunc("POST /v1/jobs/{id}/report", h.authorized(h.report))
	mux.HandleFunc("POST /v1/jobs/{id}/retry", h.authorized(h.retry))
	mux.HandleFunc("DELETE /v1/jobs/{id}", h.authorized(h.cancel))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		// Native clients only. No browser cookies, cross-site requests or query keys.
		if r.Header.Get("Origin") != "" && !(r.URL.Path == "/installer" && r.Method == "POST" && h.cfg.InstallerDir != "" && samePortalOrigin(r)) {
			fail(w, bad(403, "请使用本机客户端"))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/content") {
			w.Header().Set("Tus-Resumable", proto.Tus)
		}
		if r.URL.Path != "/v1/events" && !strings.HasPrefix(r.URL.Path, "/v1/move/") && r.URL.Path != "/healthz" {
			h.moveMu.RLock()
			defer h.moveMu.RUnlock()
			if r.Method == "POST" && (r.URL.Path == "/v1/offer" || r.URL.Path == "/v1/enroll" || r.URL.Path == "/v1/pair" || r.URL.Path == "/installer") && h.held() {
				fail(w, bad(409, "当前中心正在迁移或已转移，请使用管理员提供的最新地址"))
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}
func (h *Hub) events(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	f, ok := w.(http.Flusher)
	if !ok {
		return bad(500, "不支持流式响应")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	defer rc.SetWriteDeadline(time.Time{})
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	change := h.changed()
	send := func(msg string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := fmt.Fprint(w, msg+"\n\n")
		f.Flush()
		return err
	}
	if send("data: refresh") != nil {
		return nil
	}
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-ticker.C:
			if _, err := h.auth(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); err != nil {
				return nil
			}
			if send(": keepalive") != nil {
				return nil
			}
		case <-change:
			change = h.changed()
			if send("data: refresh") != nil {
				return nil
			}
		}
	}
}

type presence struct {
	Free  int64  `json:"free"`
	Route string `json:"route"`
}

func (h *Hub) recordRevision(id string, revision int64) error {
	if revision <= 0 || revision != h.revision() {
		return nil
	}
	_, e := h.db.Exec("INSERT INTO relay_seen(device,revision) VALUES(?,?) ON CONFLICT(device) DO UPDATE SET revision=excluded.revision WHERE revision<>excluded.revision", id, revision)
	return e
}

func (h *Hub) heartbeat(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	var req struct {
		Paused   bool  `json:"paused"`
		Revision int64 `json:"revision"`
		presence
	}
	if e := parse(r, &req); e != nil {
		return e
	}
	now := proto.Now()
	if req.Route != "private" && req.Route != "loopback" && req.Route != "public" {
		req.Route = ""
	}
	h.presence.Store(d.ID, req.presence)
	if e := h.recordRevision(d.ID, req.Revision); e != nil {
		return e
	}
	if now-d.LastSeen > 9000 || req.Paused != d.Paused {
		if _, e := h.db.Exec("UPDATE devices SET last=?,paused=? WHERE id=? AND revoked=0", now, req.Paused, d.ID); e != nil {
			return e
		}
		if now-d.LastSeen > 25000 || req.Paused != d.Paused {
			h.signal()
		}
	}
	jobs := []proto.Job{}
	if !req.Paused {
		all, e := h.list("WHERE stage='stored' AND expires>? ORDER BY created", now)
		if e != nil {
			return e
		}
		for _, j := range all {
			t := j.Delivery(d.ID)
			if t != nil && (t.State == proto.Waiting || t.State == proto.Receiving) {
				jobs = append(jobs, j)
			}
		}
	}
	writeJSON(w, 200, jobs)
	return nil
}

func (h *Hub) cancel(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	id := r.PathValue("id")
	mu := h.jobLock(id)
	mu.Lock()
	defer mu.Unlock()
	j, err := h.job(id)
	if err != nil {
		return err
	}
	if j.From != d.ID && !d.Owner {
		return bad(403, "只有发送端或管理员可以取消任务")
	}
	if !j.Active() {
		return bad(409, "任务已结束")
	}
	endJob(&j, proto.Canceled)
	if err = h.save(&j, false); err != nil {
		return err
	}
	writeJSON(w, 200, j)
	return nil
}
func (h *Hub) retry(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	id := r.PathValue("id")
	mu := h.jobLock(id)
	mu.Lock()
	defer mu.Unlock()
	j, err := h.job(id)
	if err != nil {
		return err
	}
	if j.Stage != proto.Stored || j.Expires <= proto.Now() {
		return bad(409, "任务不能重试")
	}
	found := false
	for i := range j.Deliveries {
		t := &j.Deliveries[i]
		if t.State == proto.Failed && (d.Owner || d.ID == j.From || d.ID == t.Device) {
			t.State = proto.Waiting
			t.Error = ""
			t.Updated = proto.Now()
			found = true
		}
	}
	if !found {
		return bad(409, "没有可重试的接收项")
	}
	if err = h.save(&j, false); err != nil {
		return err
	}
	writeJSON(w, 200, j)
	return nil
}

func (h *Hub) report(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	var p proto.Report
	if err := parse(r, &p); err != nil {
		return err
	}
	id := r.PathValue("id")
	mu := h.jobLock(id)
	mu.Lock()
	defer mu.Unlock()
	j, err := h.job(id)
	if err != nil {
		return err
	}
	t := j.Delivery(d.ID)
	if t == nil {
		return bad(403, "只有目标设备可以回执")
	}
	if t.State == proto.Saved && p.State == proto.Saved {
		writeJSON(w, 200, j)
		return nil
	}
	if j.Stage != proto.Stored || j.Expires <= proto.Now() || t.State == proto.Saved || t.State == proto.Canceled {
		return bad(410, "任务已结束")
	}
	if p.Offset < 0 || p.Offset > j.Bytes || len(p.Error) > 512 || len(p.Location) > 750 {
		return bad(400, "接收进度无效")
	}
	switch p.State {
	case proto.Saved:
		if p.Offset != j.Bytes || !j.CheckReceipt(proto.Identity{ID: d.ID, Verify: d.Verify}, p.Proof) {
			return bad(400, "文件未完整接收")
		}
		t.Proof = p.Proof
		t.Location = "encrypted"
		t.Error = ""
	case proto.Receiving:
		t.Error = ""
	case proto.Failed:
		t.Error = "接收设备未能保存密文，请在该设备查看原因"
	default:
		return bad(400, "回执状态无效")
	}
	t.Rate = speed(t.Rate, p.Offset-t.Offset, proto.Now()-t.Updated)
	if p.State != proto.Receiving {
		t.Rate = 0
	}
	t.State = p.State
	t.Offset = p.Offset
	t.Updated = proto.Now()
	finish(&j)
	if err = h.save(&j, false); err != nil {
		return err
	}
	writeJSON(w, 200, j)
	return nil
}
