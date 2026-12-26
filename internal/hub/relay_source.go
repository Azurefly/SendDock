package hub

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"senddock/internal/proto"
)

func (h *Hub) snapshot() (proto.Manifest, error) {
	s := proto.Manifest{Tokens: map[string]string{}, Prefix: map[string]string{}}
	var e error
	if s.Directory, e = h.directory(); e != nil {
		return s, e
	}
	rows, e := h.db.Query("SELECT id,token FROM devices")
	if e != nil {
		return s, e
	}
	for rows.Next() {
		var id, hash string
		if e = rows.Scan(&id, &hash); e != nil {
			rows.Close()
			return s, e
		}
		s.Tokens[id] = hash
	}
	if e = rows.Err(); e != nil {
		rows.Close()
		return s, e
	}
	rows.Close()
	var meta int64
	if e = h.db.QueryRow("SELECT coalesce(sum(length(doc)),0) FROM jobs").Scan(&meta); e != nil {
		return s, e
	}
	if meta > proto.MaxManifest {
		return s, bad(413, "历史记录过多，建议先归档或等待保留期结束")
	}
	if s.Jobs, e = h.list("ORDER BY rowid"); e != nil {
		return s, e
	}
	for _, j := range s.Jobs {
		if !j.Active() || j.Offset == 0 {
			continue
		}
		if !proto.ValidID(j.ID) || j.Offset < 0 || j.Offset > j.Bytes {
			return s, bad(409, "任务编号或已传字节数无效")
		}
		path := h.blob(j.ID)
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() || st.Size() < j.Offset {
			return s, bad(409, "有暂存文件缺失或长度不符，已保留原中心")
		}
		if j.Stage == proto.Uploading {
			f, e := os.Open(path)
			if e != nil {
				return s, e
			}
			digest := sha256.New()
			_, e = io.CopyN(digest, f, j.Offset)
			f.Close()
			if e != nil {
				return s, e
			}
			s.Prefix[j.ID] = hex.EncodeToString(digest.Sum(nil))
		}
	}
	return s, nil
}
func (h *Hub) allowMove(m proto.Move, d proto.Device) error {
	dir, e := h.directory()
	if e != nil {
		return e
	}
	if h.held() || !d.Owner || d.Verify != m.Root || m.Owner != d.ID || m.From.Key != h.relay.Public || m.Revision != h.revision()+1 ||
		!m.Basic() || m.Directory != dir.Version || dir.Root().Verify != m.Root || m.Issued < proto.Now()-120000 || m.Issued > proto.Now()+120000 {
		return bad(409, "迁移来源、设备名单或版本已变化，请刷新后重新测试")
	}
	if canceled, e := h.wasCanceled(m.ID); e != nil {
		return e
	} else if canceled {
		return bad(409, "迁移已取消，请重新发起")
	}
	return nil
}
func (h *Hub) freeze(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	var m proto.Move
	if e := parse(r, &m); e != nil {
		return e
	}
	if m.Alias() || m.Signature != "" {
		return bad(400, "该地址不需要复制数据")
	}
	if e := h.allowMove(m, d); e != nil {
		return e
	}
	var requests int
	if e := h.db.QueryRow("SELECT count(*) FROM pending WHERE expires>?", proto.Now()).Scan(&requests); e != nil {
		return e
	}
	if requests > 0 {
		return bad(409, "请先批准或拒绝待处理的设备申请，再开始迁移")
	}
	snap, e := h.snapshot()
	if e != nil {
		return e
	}
	b, e := json.Marshal(snap)
	if e != nil {
		return e
	}
	if len(b) > proto.MaxManifest {
		return bad(413, "迁移清单超过上限，原服务未修改")
	}
	m.Manifest = proto.Digest(string(b))
	m.Length = int64(len(b))
	m.Bytes = snap.Size()
	if e = snap.Validate(m); e != nil {
		return bad(409, e.Error())
	}
	if r.Context().Err() != nil {
		return bad(409, "迁移已中止")
	}
	s := h.relay
	s.Frozen = &m
	s.Deadline = proto.Now() + proto.MoveLease
	if e = h.updateRelay(s, nil); e != nil {
		return e
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
	return nil
}

func (h *Hub) renew() error {
	if h.relay.Deadline == 0 || h.relay.Deadline > proto.Now()+proto.MoveLease-60000 {
		return nil
	}
	s := h.relay
	s.Deadline = proto.Now() + proto.MoveLease
	return h.updateRelay(s, nil)
}

func (h *Hub) readChunk(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	m := h.relay.Frozen
	id := r.PathValue("job")
	off, e := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if m == nil || m.ID != r.PathValue("move") || !proto.ValidID(id) || e != nil || off < 0 || off%proto.MoveChunk != 0 {
		return bad(409, "迁移进度已失效")
	}
	j, e := h.job(id)
	if e != nil {
		return e
	}
	if !j.Active() || off >= j.Offset {
		return bad(409, "超出已接收密文的范围")
	}
	if e = h.renew(); e != nil {
		return e
	}
	f, e := os.Open(h.blob(id))
	if e != nil {
		return e
	}
	defer f.Close()
	block := make([]byte, min(j.Offset-off, proto.MoveChunk))
	if _, e = f.ReadAt(block, off); e != nil {
		return e
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(45 * time.Second))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(block)))
	w.WriteHeader(200)
	_, _ = w.Write(block)
	return nil
}

// A target that was offline at cancellation can receive this decision
// later. Only a previously aborted batch can obtain a proof, never a live
// or committed one. The journal records just the random batch ID.
func (h *Hub) wasCanceled(id string) (bool, error) {
	if !proto.ValidID(id) {
		return false, bad(400, "迁移批次无效")
	}
	var exists bool
	e := h.db.QueryRow("SELECT EXISTS(SELECT 1 FROM relay_aborts WHERE id=?)", id).Scan(&exists)
	return exists, e
}
func (h *Hub) cancellationProof(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	id := r.PathValue("move")
	ok, e := h.wasCanceled(id)
	if e != nil {
		return e
	}
	if !ok {
		return bad(409, "此批次没有撤销记录，禁止清理。请先确认原中心的迁移状态")
	}
	writeJSON(w, 200, proto.CancelMove(h.node, id))
	return nil
}
func (h *Hub) cancelFreeze(id string) (proto.MoveCancel, error) {
	s := h.relay
	if canceled, e := h.wasCanceled(id); e != nil {
		return proto.MoveCancel{}, e
	} else if canceled {
		return proto.CancelMove(h.node, id), nil
	}
	if s.Frozen == nil || s.Frozen.ID != id {
		return proto.MoveCancel{}, bad(409, "此迁移未暂停写入，或已经完成切换")
	}
	ack := proto.CancelMove(h.node, id)
	s.Deadline = 0
	s.Frozen = nil
	return ack, h.updateRelay(s, func(tx *sql.Tx) error {
		_, e := tx.Exec("INSERT INTO relay_aborts(id) VALUES(?)", id)
		return e
	})
}
func (h *Hub) abortMove(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	ack, e := h.cancelFreeze(r.PathValue("move"))
	if e == nil {
		writeJSON(w, 200, ack)
	}
	return e
}
func (h *Hub) publishMove(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	var prepared proto.Transfer
	if e := parse(r, &prepared); e != nil {
		return e
	}
	m := prepared.Move
	if !m.Valid(d.Verify) || m.Owner != d.ID || m.From.Key != h.relay.Public {
		return bad(403, "迁移授权无效")
	}
	s := h.relay
	if s.Forward != nil && s.Forward.Move == m {
		writeJSON(w, 200, s.Forward)
		return nil
	}
	committed := m.Commit(h.node)
	if m.Alias() {
		if e := h.allowMove(m, d); e != nil {
			return e
		}
		s.Current = &committed
	} else {
		unsigned := m
		unsigned.Signature = ""
		if s.Frozen == nil || *s.Frozen != unsigned || !prepared.Prepared() {
			return bad(409, "目标服务器尚未确认整批数据，无法切换")
		}
		s.Forward = &committed
		s.Deadline = 0
		s.Frozen = nil
	}
	// Only release a commit proof *after* the previous writer is fenced on disk.
	if e := h.updateRelay(s, nil); e != nil {
		return e
	}
	writeJSON(w, 200, committed)
	return nil
}
