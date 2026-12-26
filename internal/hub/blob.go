package hub

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"senddock/internal/proto"
	"strconv"
	"time"
)

func validTus(r *http.Request) error {
	if r.Header.Get("Tus-Resumable") != proto.Tus {
		return bad(412, "请使用 tus 1.0.0")
	}
	return nil
}
func (h *Hub) uploadJob(id string, d proto.Device) (proto.Job, error) {
	j, err := h.job(id)
	if err != nil {
		return j, err
	}
	if j.From != d.ID {
		return j, bad(403, "仅发送端可以上传")
	}
	if j.Stage != proto.Uploading || j.Expires <= proto.Now() {
		return j, bad(410, "上传已结束")
	}
	return j, nil
}
func (h *Hub) head(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	if err := validTus(r); err != nil {
		return err
	}
	j, e := h.uploadJob(r.PathValue("id"), d)
	if e != nil {
		return e
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(j.Offset, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(j.Bytes, 10))
	w.WriteHeader(200)
	return nil
}

// Buffer only one bounded chunk. Never hold the job lock while waiting on a network reader.
func (h *Hub) patch(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	if err := validTus(r); err != nil {
		return err
	}
	if r.Header.Get("Content-Type") != "application/offset+octet-stream" {
		return bad(415, "无效的分块格式")
	}
	off, e := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if e != nil || off < 0 || r.ContentLength < 1 || r.ContentLength > proto.Chunk {
		return bad(400, "分块大小或偏移无效")
	}
	id := r.PathValue("id")
	if _, e := h.uploadJob(id, d); e != nil {
		return e
	}
	select {
	case h.buffers <- struct{}{}:
		defer func() { <-h.buffers }()
	case <-r.Context().Done():
		return bad(408, "上传已中止")
	}
	b := make([]byte, int(r.ContentLength))
	if _, e = io.ReadFull(r.Body, b); e != nil {
		return bad(400, "分块不完整")
	}
	if proto.Digest(string(b)) != r.Header.Get("X-SD-Digest") {
		return bad(400, "分块内容与请求签名不一致")
	}
	mu := h.jobLock(id)
	mu.Lock()
	defer mu.Unlock()
	j, e := h.uploadJob(id, d)
	if e != nil {
		return e
	}
	if j.Offset != off {
		w.Header().Set("Upload-Offset", strconv.FormatInt(j.Offset, 10))
		return bad(409, "偏移不一致，请续传")
	}
	if off+r.ContentLength > j.Bytes {
		return bad(413, "分块超出文件长度")
	}
	// The same disk may be in use by other services. Recheck the reserve
	// after each chunk arrives, including after a restart.
	h.reserve.Lock()
	defer h.reserve.Unlock()
	if e = h.spaceFor(r.ContentLength); e != nil {
		return e
	}
	f, e := os.OpenFile(h.blob(id), os.O_CREATE|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	if _, e = f.WriteAt(b, off); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if off == 0 {
		if e = proto.SyncDir(filepath.Dir(h.blob(id))); e != nil {
			return e
		}
	}
	j.Rate = speed(j.Rate, r.ContentLength, proto.Now()-j.Updated)
	j.Offset += r.ContentLength
	j.Expires = proto.Now() + h.cfg.Retention.Milliseconds()
	if e = h.save(&j, false); e != nil {
		return e
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(j.Offset, 10))
	w.WriteHeader(204)
	return nil
}
func (h *Hub) commit(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	id := r.PathValue("id")
	mu := h.jobLock(id)
	mu.Lock()
	defer mu.Unlock()
	j, e := h.job(id)
	if e != nil {
		return e
	}
	if j.From != d.ID {
		return bad(403, "仅发送端可以确认上传")
	}
	if j.StoredAt != 0 {
		writeJSON(w, 200, j)
		return nil
	}
	if j.Stage != proto.Uploading || j.Expires <= proto.Now() {
		return bad(410, "上传已结束")
	}
	if j.Offset != j.Bytes {
		return bad(409, "上传尚未完成")
	}
	hash, e := proto.HashFile(h.blob(id))
	if e != nil {
		return e
	}
	if hash != j.Hash {
		j.Offset = 0
		if e = h.save(&j, false); e != nil {
			return e
		}
		h.removeBlob(id)
		return bad(422, "暂存文件校验失败，需重新上传")
	}
	j.Stage = proto.Stored
	j.StoredAt = proto.Now()
	j.Expires = j.StoredAt + h.cfg.Retention.Milliseconds()
	if e = h.save(&j, false); e != nil {
		return e
	}
	writeJSON(w, 200, j)
	return nil
}
func (h *Hub) receive(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	id := r.PathValue("id")
	j, e := h.job(id)
	if e != nil {
		return e
	}
	t := j.Delivery(d.ID)
	if t == nil {
		return bad(403, "只能下载投递给本设备的文件")
	}
	if j.Stage != proto.Stored || j.Expires <= proto.Now() || t.State == proto.Saved || t.State == proto.Canceled {
		return bad(410, "暂存已结束")
	}
	file, e := os.Open(h.blob(id))
	if e != nil {
		return e
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("ETag", strconv.Quote(j.Hash))
	http.ServeContent(w, r, "blob.age", time.UnixMilli(j.StoredAt), file)
	return nil
}
