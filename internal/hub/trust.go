package hub

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"senddock/internal/proto"
	"strconv"
	"strings"
)

func (h *Hub) verifyRequest(r *http.Request, d proto.Device) error {
	at, e := strconv.ParseInt(r.Header.Get("X-SD-Time"), 10, 64)
	now := proto.Now()
	if e != nil || at < now-120000 || at > now+120000 {
		return bad(401, "设备时间不同步，请校准系统时钟")
	}
	signature := r.Header.Get("X-SD-Signature")
	p := proto.RequestProof{ID: d.ID, Method: r.Method, Path: r.URL.Path, Time: at, Nonce: r.Header.Get("X-SD-Nonce"), Body: r.Header.Get("X-SD-Digest"), Range: r.Header.Get("Range"), Offset: r.Header.Get("Upload-Offset")}
	if r.URL.RawQuery != "" || !proto.ValidID(p.Nonce) || !proto.ValidHash(p.Body) || !p.VerifyWith(d.Verify, signature) {
		return bad(401, "请求签名无效")
	}
	h.proofMu.Lock()
	_, replay := h.nonces[p.Nonce]
	if len(h.nonces) >= 50000 {
		h.proofMu.Unlock()
		return bad(429, "请求过多，请稍后重试")
	}
	if !replay {
		h.nonces[p.Nonce] = at + 120000
	}
	h.proofMu.Unlock()
	if replay {
		return bad(409, "重复请求已拒绝")
	}
	// PATCH is read and checked under the shared memory bound in patch().
	if r.Method == "PATCH" {
		return nil
	}
	if r.ContentLength > 1<<20 {
		return bad(413, "消息过长")
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if e != nil || len(b) > 1<<20 || proto.Digest(string(b)) != p.Body {
		return bad(400, "请求内容不匹配")
	}
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(b))
	return nil
}
func (h *Hub) directory() (d proto.Directory, err error) {
	var b []byte
	if err = h.db.QueryRow("SELECT doc FROM directory WHERE singleton=1").Scan(&b); err == nil {
		err = json.Unmarshal(b, &d)
	}
	return
}
func saveDirectory(tx *sql.Tx, d proto.Directory) error {
	b, e := json.Marshal(d)
	if e != nil {
		return e
	}
	_, e = tx.Exec("INSERT INTO directory(singleton,doc) VALUES (1,?) ON CONFLICT(singleton) DO UPDATE SET doc=excluded.doc", b)
	return e
}
func addDevice(tx *sql.Tx, k proto.Identity, tokenHash string) error {
	_, e := tx.Exec("INSERT INTO devices(id,name,platform,pub,verify,token,owner,last) VALUES (?,?,?,?,?,?,?,0)", k.ID, k.Alias(), "client", k.PublicKey, k.Verify, tokenHash, k.Owner)
	return e
}
func (h *Hub) pair(p proto.Pair) error {
	d := p.Directory
	k := d.Root()
	if !proto.ValidHash(p.TokenHash) || len(p.Code) > 64 || d.Version != 1 || len(d.Keys) != 1 || d.Validate(k.Verify) != nil {
		return bad(400, "管理员设备配置无效")
	}
	h.reserve.Lock()
	defer h.reserve.Unlock()
	tx, e := h.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var n int
	if e = tx.QueryRow("SELECT count(*) FROM devices").Scan(&n); e != nil {
		return e
	}
	if n != 0 {
		return bad(403, "已有管理员，请使用客户端配对")
	}
	code := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(p.Code)))
	var owner bool
	e = tx.QueryRow("DELETE FROM invites WHERE hash=? AND expires>? AND owner=1 RETURNING owner", proto.Digest(code), proto.Now()).Scan(&owner)
	if errors.Is(e, sql.ErrNoRows) {
		return bad(403, "初始化码无效或已过期")
	}
	if e != nil {
		return e
	}
	if e = addDevice(tx, k, p.TokenHash); e != nil {
		return e
	}
	if e = saveDirectory(tx, d); e != nil {
		return e
	}
	if _, e = tx.Exec("DELETE FROM invites"); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	_ = os.Remove(filepath.Join(h.cfg.Dir, "pair-code"))
	h.signal()
	return nil
}

func (h *Hub) deviceInvite(o proto.Offer) (proto.Invite, error) {
	var inv proto.Invite
	d, e := h.directory()
	if e != nil {
		return inv, e
	}
	if o.Authority != d.Root() || !proto.ValidHash(o.Ref) || !proto.ValidHash(o.Proof) {
		return inv, bad(400, "设备邀请无效")
	}
	inv.Expires = proto.Now() + 15*60*1000
	tx, e := h.db.Begin()
	if e != nil {
		return inv, e
	}
	defer tx.Rollback()
	if _, e = tx.Exec("INSERT INTO offers VALUES(?,?,?)", o.Ref, o.Proof, inv.Expires); e != nil {
		return inv, e
	}
	if h.cfg.InstallerDir != "" {
		inv.Download = proto.Token()[:8]
		if _, e = tx.Exec("INSERT INTO downloads(hash,expires,remaining) VALUES (?,?,4)", proto.Digest(inv.Download), inv.Expires); e != nil {
			return inv, e
		}
	}
	return inv, tx.Commit()
}
func (h *Hub) enrollmentEndpoints(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/pair", func(w http.ResponseWriter, r *http.Request) {
		var p proto.Pair
		if e := parse(r, &p); e != nil {
			fail(w, e)
			return
		}
		if e := h.pair(p); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 201, true)
	})
	mux.HandleFunc("POST /v1/offer", func(w http.ResponseWriter, r *http.Request) {
		var o proto.Offer
		if parse(r, &o) != nil || !proto.ValidHash(o.Ref) {
			fail(w, bad(400, "申请无效"))
			return
		}
		d, e := h.directory()
		if e != nil || h.db.QueryRow("SELECT proof FROM offers WHERE ref=? AND expires>?", o.Ref, proto.Now()).Scan(&o.Proof) != nil {
			fail(w, bad(403, "配对码无效、已用过或已过期"))
			return
		}
		o.Authority = d.Root()
		writeJSON(w, 200, o)
	})
	mux.HandleFunc("POST /v1/enroll", func(w http.ResponseWriter, r *http.Request) {
		var p proto.Enrollment
		if e := parse(r, &p); e != nil {
			fail(w, e)
			return
		}
		if e := h.enroll(p); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 202, true)
	})
	mux.HandleFunc("POST /v1/directory", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		if !d.Owner {
			return bad(403, "仅管理员可以管理设备")
		}
		var p proto.DirectoryUpdate
		if e := parse(r, &p); e != nil {
			return e
		}
		if e := h.updateDirectory(d, p); e != nil {
			return e
		}
		w.WriteHeader(204)
		return nil
	}))
}
func (h *Hub) enroll(p proto.Enrollment) error {
	if !proto.ValidHash(p.Ref) || !proto.ValidHash(p.Proof) || !proto.ValidHash(p.TokenHash) || !p.Member.Valid() || p.Member.Revoked || p.Member.Owner || len(p.Label) < 100 || len(p.Label) > 16384 {
		return bad(400, "设备申请格式无效")
	}
	tx, e := h.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	e = tx.QueryRow("DELETE FROM offers WHERE ref=? AND expires>? RETURNING expires", p.Ref, proto.Now()).Scan(&p.Expires)
	if errors.Is(e, sql.ErrNoRows) {
		return bad(403, "配对码已过期或用过")
	}
	if e != nil {
		return e
	}
	if _, e = tx.Exec("DELETE FROM pending WHERE expires<=?", proto.Now()); e != nil {
		return e
	}
	var count int
	if e = tx.QueryRow("SELECT count(*) FROM pending").Scan(&count); e != nil {
		return e
	}
	if count >= 20 {
		return bad(429, "待处理申请过多")
	}
	b, _ := json.Marshal(p)
	if _, e = tx.Exec("INSERT INTO pending(id,token,doc,expires) VALUES(?,?,?,?)", p.Member.ID, p.TokenHash, b, p.Expires); e != nil {
		return e
	}
	if e = tx.Commit(); e == nil {
		h.signal()
	}
	return e
}
func (h *Hub) requests() ([]proto.Enrollment, error) {
	rows, e := h.db.Query("SELECT doc FROM pending WHERE expires>? ORDER BY expires", proto.Now())
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []proto.Enrollment{}
	for rows.Next() {
		var b []byte
		var req proto.Enrollment
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &req); e != nil {
			return nil, e
		}
		list = append(list, req)
	}
	return list, rows.Err()
}
func (h *Hub) updateDirectory(admin proto.Device, p proto.DirectoryUpdate) error {
	if !proto.ValidID(p.Target) || p.Target == admin.ID {
		return bad(400, "设备编号无效")
	}
	h.reserve.Lock()
	e := h.applyDirectory(admin, p)
	h.reserve.Unlock()
	if e != nil {
		return e
	}
	h.signal()
	if p.Action == "revoke" {
		h.presence.Delete(p.Target)
		return h.cleanupData()
	}
	return nil
}
func (h *Hub) applyDirectory(admin proto.Device, p proto.DirectoryUpdate) error {
	if p.Action == "reject" {
		_, e := h.db.Exec("DELETE FROM pending WHERE id=?", p.Target)
		return e
	}
	old, e := h.directory()
	if e != nil {
		return e
	}
	next := p.Directory
	if next.Version != old.Version+1 || next.Validate(admin.Verify) != nil {
		return bad(409, "设备名单已变化，请刷新重试")
	}
	tx, e := h.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	check := append([]proto.Identity(nil), old.Keys...)
	switch p.Action {
	case "approve":
		var b []byte
		var req proto.Enrollment
		if e = tx.QueryRow("DELETE FROM pending WHERE id=? AND expires>? RETURNING doc", p.Target, proto.Now()).Scan(&b); e != nil {
			return bad(409, "申请已过期或已处理")
		}
		if json.Unmarshal(b, &req) != nil || req.Member.ID != p.Target {
			return bad(409, "申请内容异常")
		}
		check = append(check, req.Member)
		if e = addDevice(tx, req.Member, req.TokenHash); e != nil {
			return e
		}
	case "revoke":
		found := false
		for i, k := range check {
			if k.ID == p.Target && !k.Revoked && !k.Owner {
				check[i].Revoked = true
				found = true
			}
		}
		if !found {
			return bad(404, "设备不存在")
		}
		if _, e = tx.Exec("UPDATE devices SET revoked=1,last=0 WHERE id=?", p.Target); e != nil {
			return e
		}
	default:
		return bad(400, "未知设备操作")
	}
	if len(check) != len(next.Keys) {
		return bad(400, "设备清单数量不符")
	}
	for i, k := range check {
		if next.Keys[i] != k {
			return bad(403, "设备变更不一致")
		}
	}
	if e = saveDirectory(tx, next); e != nil {
		return e
	}
	return tx.Commit()
}
