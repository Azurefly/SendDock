package hub

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"senddock/internal/proto"
)

func (h *Hub) claimMove(c proto.Claim) (any, error) {
	s := h.relay
	m := c.Move
	if m.Alias() || !m.Valid(m.Root) || m.To.Key != s.Public || m.Issued > proto.Now()+120000 || m.Issued < proto.Now()-proto.MoveLease {
		return nil, bad(403, "迁移授权或目标身份无效")
	}
	if s.Incoming != nil {
		if *s.Incoming == m {
			return true, nil
		}
		return nil, bad(409, "目标已有未完成的迁移，请先取消原任务")
	}
	var count int
	if e := h.db.QueryRow("SELECT count(*) FROM devices").Scan(&count); e != nil {
		return nil, e
	}
	var setup string
	if count == 0 {
		setup = h.setupHash()
		if !c.ValidCode(setup) {
			return nil, bad(403, "目标初始化码不正确或已过期")
		}
	} else {
		// Reverse migration can only replace our own retired predecessor.
		if s.Forward == nil || !s.Forward.Valid(m.Root) || s.Forward.Move.Owner != m.Owner ||
			s.Forward.Move.To.Key != m.From.Key || s.Forward.Move.Revision >= m.Revision ||
			s.Forward.Move.Directory > m.Directory {
			return nil, bad(409, "目标已在使用，不能覆盖另一传输中心")
		}
	}
	if m.Bytes > h.cfg.Quota {
		return nil, bad(507, "目标暂存配额不足")
	}
	if e := h.spaceFor(m.Length + m.Bytes + 16<<20); e != nil {
		return nil, e
	}
	if e := os.Mkdir(h.incomingDir(m.ID), 0700); e != nil {
		return nil, e
	}
	if e := proto.SyncDir(h.cfg.Dir); e != nil {
		return nil, e
	}
	s.Incoming = &m
	s.Ready = false
	s.Deadline = proto.Now() + proto.MoveLease
	if e := h.updateRelay(s, func(tx *sql.Tx) error {
		if count != 0 {
			return nil
		}
		var n int
		if e := tx.QueryRow("SELECT count(*) FROM devices").Scan(&n); e != nil {
			return e
		}
		if n != 0 {
			return bad(409, "目标已有配对设备")
		}
		res, e := tx.Exec("DELETE FROM invites WHERE hash=? AND owner=1 AND expires>?", setup, proto.Now())
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return bad(403, "目标初始化码无效或已使用")
		}
		return nil
	}); e != nil {
		_ = os.Remove(h.incomingDir(m.ID))
		return nil, e
	}
	h.incomingSizes = nil
	if count == 0 {
		_ = os.Remove(filepath.Join(h.cfg.Dir, "pair-code"))
	}
	return true, nil
}

// Staging cleanup never traverses arbitrary paths or deletes the live bucket.
func (h *Hub) cleanBucket(bucket string) error {
	if bucket == h.relay.Bucket || bucket != "blobs" && (!strings.HasPrefix(bucket, "move-") || !proto.ValidID(strings.TrimPrefix(bucket, "move-"))) {
		return errors.New("无法清理正在使用的目录")
	}
	dir := filepath.Join(h.cfg.Dir, bucket)
	st, e := os.Lstat(dir)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil || !st.IsDir() {
		return errors.New("迁移暂存目录异常")
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	for _, f := range files {
		id, blob := strings.CutSuffix(f.Name(), ".age")
		if !f.Type().IsRegular() || (!(blob && proto.ValidID(id)) && !(bucket != "blobs" && f.Name() == "manifest.json")) {
			continue
		}
		if e = os.Remove(filepath.Join(dir, f.Name())); e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	if bucket != "blobs" {
		_ = os.Remove(dir)
	}
	return nil
}
func (h *Hub) dropStage() error {
	s := h.relay
	if s.Incoming == nil {
		return nil
	}
	id := s.Incoming.ID
	s.Ready = false
	s.Incoming = nil
	s.Deadline = 0
	if e := h.updateRelay(s, nil); e != nil {
		return e
	}
	h.incomingSizes = nil
	if e := h.cleanBucket("move-" + id); e != nil {
		return e
	}
	if s.Forward == nil {
		_, e := h.Bootstrap()
		return e
	}
	return nil
}
func (h *Hub) discardMove(ack proto.MoveCancel) (any, error) {
	if m := h.relay.Incoming; m != nil && ack.Valid(*m) {
		return true, h.dropStage()
	}
	return nil, bad(409, "暂存批次与撤销回执不一致")
}
func (h *Hub) targetAction(ready bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("move")
		h.moveMu.RLock()
		m := h.relay.Incoming
		h.moveMu.RUnlock()
		if m == nil || !proto.ValidID(id) || m.ID != id {
			fail(w, bad(409, "该批次不再接收数据"))
			return
		}
		// The target never needs an existing bearer token to ingest a block.
		if e := h.verifyRequest(r, proto.Device{ID: m.Owner, Verify: m.Root}); e != nil {
			fail(w, e)
			return
		}
		h.moveMu.Lock()
		defer h.moveMu.Unlock()
		if e := h.expireMove(); e != nil {
			fail(w, e)
			return
		}
		if active := h.relay.Incoming; active == nil || *active != *m {
			fail(w, bad(409, "迁移已经中止"))
			return
		}
		if ready {
			if e := h.prepare(*m); e != nil {
				fail(w, e)
				return
			}
			writeJSON(w, 200, m.Ready(h.node))
			return
		}
		if h.relay.Ready {
			fail(w, bad(409, "密文已校验，禁止继续写入"))
			return
		}
		off, e := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
		if e != nil || off < 0 || off%proto.MoveChunk != 0 {
			fail(w, bad(400, "分块偏移无效"))
			return
		}
		b, e := io.ReadAll(r.Body)
		if e != nil {
			fail(w, e)
			return
		}
		if e = h.putBlock(*m, r.PathValue("job"), off, b); e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, true)
	}
}
func (h *Hub) putBlock(m proto.Move, name string, off int64, b []byte) error {
	dir := h.incomingDir(m.ID)
	path := filepath.Join(dir, "manifest.json")
	limit := m.Length
	if name != "manifest" {
		if !proto.ValidID(name) {
			return bad(400, "任务编号无效")
		}
		if h.incomingSizes == nil {
			if _, e := h.loadManifest(m); e != nil {
				return e
			}
		}
		limit = h.incomingSizes[name]
		path = filepath.Join(dir, name+".age")
	}
	if off >= limit || int64(len(b)) != min(proto.MoveChunk, limit-off) {
		return bad(400, "迁移分块与清单不一致")
	}
	if e := h.spaceFor(int64(len(b))); e != nil {
		return e
	}
	if e := h.renew(); e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() || st.Size() != off {
		return bad(409, "迁移分块必须连续且不能覆盖")
	}
	if _, e = f.WriteAt(b, off); e != nil {
		return e
	}
	return f.Sync()
}
func (h *Hub) loadManifest(m proto.Move) (proto.Manifest, error) {
	var data proto.Manifest
	path := filepath.Join(h.incomingDir(m.ID), "manifest.json")
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() != m.Length {
		return data, bad(409, "迁移清单不完整")
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return data, e
	}
	if proto.Digest(string(b)) != m.Manifest || json.Unmarshal(b, &data) != nil {
		return data, bad(409, "迁移清单校验失败")
	}
	if e = data.Validate(m); e != nil {
		return data, bad(409, e.Error())
	}
	sizes := map[string]int64{}
	var committed int64
	for _, j := range data.Jobs {
		if j.Active() {
			if j.Size > h.cfg.Limit || j.Bytes > h.cfg.Quota-committed {
				return data, bad(507, "目标服务器配额或单个文件限制不足")
			}
			committed += j.Bytes
			if j.Offset > 0 {
				sizes[j.ID] = j.Offset
			}
		}
	}
	if e = h.spaceFor(committed - m.Bytes + int64(len(b))); e != nil {
		return data, e
	}
	h.incomingSizes = sizes
	return data, nil
}
func (h *Hub) verifyStaging(m proto.Move) (proto.Manifest, error) {
	data, e := h.loadManifest(m)
	if e != nil {
		return data, e
	}
	dir := h.incomingDir(m.ID)
	for _, j := range data.Jobs {
		if !j.Active() || j.Offset == 0 {
			continue
		}
		path := filepath.Join(dir, j.ID+".age")
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() || st.Size() != j.Offset {
			return data, bad(409, "目标暂存文件缺失或长度不符")
		}
		expected := j.Hash
		if j.Stage == proto.Uploading {
			expected = data.Prefix[j.ID]
		}
		actual, e := proto.HashFile(path)
		if e != nil || expected != actual {
			return data, bad(409, "目标密文摘要不符，未启用新中心")
		}
	}
	return data, proto.SyncDir(dir)
}
func (h *Hub) prepare(m proto.Move) error {
	if h.relay.Ready {
		return nil
	}
	if _, e := h.verifyStaging(m); e != nil {
		return e
	}
	s := h.relay
	s.Ready = true
	// A ready target must await an explicit signed commit or signed abort.
	// A timeout here could strand a source that already fenced its writer.
	s.Deadline = 0
	return h.updateRelay(s, nil)
}
func (h *Hub) activateMove(v proto.Transfer) (any, error) {
	s := h.relay
	if s.Current != nil && *s.Current == v && s.Forward == nil {
		return true, nil
	}
	if !s.Ready || s.Incoming == nil || *s.Incoming != v.Move || !v.Valid(s.Incoming.Root) {
		return nil, bad(403, "目标缺少原中心确认的切换指令")
	}
	data, e := h.verifyStaging(v.Move)
	if e != nil {
		return nil, e
	}
	prior := s.Bucket
	s.Bucket = "move-" + v.Move.ID
	s.Current = &v
	s.Forward = nil
	s.Incoming = nil
	s.Ready = false
	s.Deadline = 0
	e = h.updateRelay(s, func(tx *sql.Tx) error {
		for _, table := range []string{"jobs", "devices", "invites", "pending", "offers", "downloads", "directory", "relay_seen"} {
			if _, e := tx.Exec("DELETE FROM " + table); e != nil {
				return e
			}
		}
		for _, k := range data.Directory.Keys {
			if e := addDevice(tx, k, data.Tokens[k.ID]); e != nil {
				return e
			}
			if k.Revoked {
				if _, e := tx.Exec("UPDATE devices SET revoked=1 WHERE id=?", k.ID); e != nil {
					return e
				}
			}
		}
		if e := saveDirectory(tx, data.Directory); e != nil {
			return e
		}
		for _, j := range data.Jobs {
			j.Rate = 0
			j.SenderName = "device-" + j.From
			for i := range j.Deliveries {
				j.Deliveries[i].Rate = 0
				j.Deliveries[i].Location = ""
			}
			b, e := json.Marshal(j)
			if e != nil {
				return e
			}
			if _, e = tx.Exec("INSERT INTO jobs VALUES(?,?,?,?,?,?,?,?)", j.ID, j.From, j.Stage, j.Bytes, j.Created, j.Updated, j.Expires, string(b)); e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	h.incomingSizes = nil
	h.presence.Clear()
	_ = os.Remove(filepath.Join(h.blobDir(), "manifest.json"))
	_ = h.cleanBucket(prior)
	return true, nil
}
