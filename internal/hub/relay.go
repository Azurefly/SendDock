package hub

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"senddock/internal/proto"
)

// The live bucket and handoff record change in the same database transaction.
// A retiring hub only advertises the signed handoff; it will never accept new
// writes until the latest hub explicitly migrates back to it.
type relayState struct {
	Current  *proto.Transfer `json:"current,omitempty"`
	Forward  *proto.Transfer `json:"forward,omitempty"`
	Frozen   *proto.Move     `json:"frozen,omitempty"`
	Incoming *proto.Move     `json:"incoming,omitempty"`
	Ready    bool            `json:"ready,omitempty"`
	Deadline int64           `json:"deadline,omitempty"`
	Bucket   string          `json:"bucket,omitempty"`
	Public   string          `json:"public"`
}

func (h *Hub) held() bool {
	s := h.relay
	return s.Frozen != nil || s.Forward != nil || s.Incoming != nil
}
func (h *Hub) blobDir() string              { return filepath.Join(h.cfg.Dir, h.relay.Bucket) }
func (h *Hub) incomingDir(id string) string { return filepath.Join(h.cfg.Dir, "move-"+id) }
func (h *Hub) revision() int64 {
	if h.relay.Forward != nil {
		return h.relay.Forward.Move.Revision
	}
	if h.relay.Current != nil {
		return h.relay.Current.Move.Revision
	}
	return 0
}
func saveRelay(tx *sql.Tx, s relayState) error {
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	_, e = tx.Exec("INSERT INTO relay_settings VALUES(1,?) ON CONFLICT(singleton) DO UPDATE SET doc=excluded.doc", b)
	return e
}
func (h *Hub) updateRelay(s relayState, extra func(*sql.Tx) error) error {
	tx, e := h.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if extra != nil {
		if e = extra(tx); e != nil {
			return e
		}
	}
	if e = saveRelay(tx, s); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	h.relay = s
	h.signal()
	return nil
}

// LocalFingerprint works while the hub holds the database lock. Never
// bootstrap a missing data directory on an inspection command.
func LocalFingerprint(dir string) (string, error) {
	seed, err := os.ReadFile(filepath.Join(dir, "relay.identity"))
	defer clear(seed)
	if err != nil || len(seed) != ed25519.SeedSize {
		return "", errors.New("无法读取服务器身份，请核对已初始化的数据目录和访问权限")
	}
	key := ed25519.NewKeyFromSeed(seed)
	defer clear(key)
	return proto.NodePrint(proto.SigningKey(key)), nil
}

func (h *Hub) openRelay() error {
	path := filepath.Join(h.cfg.Dir, "relay.identity")
	var b []byte
	e := h.db.QueryRow("SELECT doc FROM relay_settings WHERE singleton=1").Scan(&b)
	fresh := errors.Is(e, sql.ErrNoRows)
	if e != nil && !fresh {
		return e
	}
	if !fresh && json.Unmarshal(b, &h.relay) != nil {
		return errors.New("服务器迁移状态损坏，已停止启动")
	}
	seed, e := os.ReadFile(path)
	if fresh && os.IsNotExist(e) {
		_, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			return err
		}
		seed = priv.Seed()
		if e = proto.Atomic(path, seed); e != nil {
			return e
		}
	} else if e != nil {
		return errors.New("缺少服务器身份证明文件，请从同一备份恢复 relay.identity")
	}
	defer clear(seed)
	if len(seed) != ed25519.SeedSize {
		return errors.New("服务器身份文件损坏")
	}
	h.node = ed25519.NewKeyFromSeed(seed)
	pub := proto.SigningKey(h.node)
	if fresh {
		return h.updateRelay(relayState{Bucket: "blobs", Public: pub}, nil)
	}
	s := h.relay
	if pub != s.Public || s.Bucket != "blobs" && (!strings.HasPrefix(s.Bucket, "move-") || !proto.ValidID(strings.TrimPrefix(s.Bucket, "move-"))) ||
		s.Current != nil && (!s.Current.Valid(s.Current.Move.Root) || s.Current.Move.To.Key != pub) ||
		s.Forward != nil && (!s.Forward.Valid(s.Forward.Move.Root) || s.Forward.Move.From.Key != pub) ||
		s.Incoming != nil && (!s.Incoming.Valid(s.Incoming.Root) || s.Incoming.To.Key != pub || s.Bucket == "move-"+s.Incoming.ID) ||
		s.Frozen != nil && (!s.Frozen.Basic() || s.Frozen.From.Key != pub) ||
		s.Ready && s.Incoming == nil {
		return errors.New("服务器身份与迁移状态不一致，请核对数据目录和备份")
	}
	st, err := os.Lstat(h.blobDir())
	if err != nil || !st.IsDir() {
		return errors.New("迁移后的密文目录不可用，请检查完整备份")
	}
	return nil
}

func (h *Hub) redirectOrHold(w http.ResponseWriter, r *http.Request) bool {
	if next := h.relay.Forward; next != nil {
		writeJSON(w, 421, map[string]any{"error": "传输中心已迁移，请使用 0.3.0 或更新的客户端", "handoff": next})
		return true
	}
	if h.relay.Frozen != nil && r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
		fail(w, bad(503, "管理员正在迁移中转服务器，后台将自动重试"))
		return true
	}
	if rev := h.revision(); rev > 0 {
		w.Header().Set("X-SD-Revision", strconv.FormatInt(rev, 10))
	}
	return false
}

func (h *Hub) Cleanup() error {
	h.moveMu.Lock()
	defer h.moveMu.Unlock()
	if err := h.expireMove(); err != nil {
		return err
	}
	// Keep the replay window bounded even while a multi-hour transfer
	// temporarily holds all ordinary cleanup and write operations.
	h.proofMu.Lock()
	now := proto.Now()
	for nonce, expiry := range h.nonces {
		if expiry < now {
			delete(h.nonces, nonce)
		}
	}
	h.proofMu.Unlock()
	if h.relay.Frozen != nil {
		return nil
	}
	return h.cleanupData()
}
func (h *Hub) expireMove() error {
	s := h.relay
	if s.Deadline == 0 || proto.Now() <= s.Deadline {
		return nil
	}
	if s.Frozen != nil {
		_, e := h.cancelFreeze(s.Frozen.ID)
		return e
	}
	if s.Incoming != nil && !s.Ready {
		return h.dropStage()
	}
	return nil
}

func (h *Hub) setupHash() string {
	var digest string
	_ = h.db.QueryRow("SELECT hash FROM invites WHERE owner=1 AND expires>? ORDER BY expires DESC LIMIT 1", proto.Now()).Scan(&digest)
	return digest
}
func (h *Hub) probe(w http.ResponseWriter, r *http.Request) {
	nonce := r.PathValue("nonce")
	if !proto.ValidID(nonce) {
		fail(w, bad(400, "检测请求无效"))
		return
	}
	h.moveMu.RLock()
	defer h.moveMu.RUnlock()
	p := proto.RelayProbe{Protocol: proto.RelayProtocol, Version: proto.Version, Nonce: nonce, Kind: "active"}
	var digest string
	var n int
	if e := h.db.QueryRow("SELECT count(*) FROM devices").Scan(&n); e != nil {
		fail(w, e)
		return
	}
	switch {
	case h.relay.Incoming != nil:
		p.Kind = "receiving"
		p.Pending = h.relay.Incoming.ID
	case h.relay.Forward != nil:
		p.Kind = "retired"
	case h.relay.Frozen != nil:
		p.Kind = "frozen"
	case n == 0:
		p.Kind = "empty"
		digest = h.setupHash()
	}
	p.Seal(h.node, digest)
	writeJSON(w, 200, p)
}
func (h *Hub) relayInfo(w http.ResponseWriter, r *http.Request, d proto.Device) error {
	h.moveMu.RLock()
	defer h.moveMu.RUnlock()
	directory, e := h.directory()
	if e != nil {
		return e
	}
	if member, ok := directory.Find(d.ID); !ok || member.Revoked || member.Verify != d.Verify {
		return bad(403, "当前设备已经失效")
	}
	s := h.relay
	info := proto.RelayInfo{Key: s.Public, Root: directory.Root().Verify, Current: s.Current, Forward: s.Forward,
		Revision: h.revision(), Directory: directory.Version, Version: proto.Version, Quota: h.cfg.Quota, Free: proto.Available(h.blobDir()), Reserve: h.cfg.Reserve}
	if d.Owner {
		info.Frozen = s.Frozen
		info.Expires = s.Deadline
	}
	if info.Used, e = h.used(); e != nil {
		return e
	}
	if e = h.db.QueryRow("SELECT count(*),coalesce(sum(stage in ('stored','uploading')),0) FROM jobs").Scan(&info.Jobs, &info.Active); e != nil {
		return e
	}
	rows, e := h.db.Query("SELECT d.id,ifnull(s.revision,0) FROM devices d LEFT JOIN relay_seen s ON d.id=s.device WHERE d.revoked=0 ORDER BY d.id")
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var revision int64
		if e := rows.Scan(&id, &revision); e != nil {
			return e
		}
		info.Devices++
		if revision == info.Revision {
			info.Updated++
		} else if d.Owner {
			info.Awaiting = append(info.Awaiting, id)
		}
	}
	if e := rows.Err(); e != nil {
		return e
	}
	writeJSON(w, 200, info)
	return nil
}

// Migration control endpoints never accept an unsigned change of destination.
// Body reads happen before taking the write barrier, including on the empty hub.
func (h *Hub) ownerControl(fn endpoint) http.HandlerFunc {
	return h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		if !d.Owner {
			return bad(403, "只有管理员可以迁移中转服务器")
		}
		h.moveMu.Lock()
		defer h.moveMu.Unlock()
		if e := h.expireMove(); e != nil {
			return e
		}
		return fn(w, r, d)
	})
}
func control[T any](h *Hub, fn func(T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var v T
		if e := parse(r, &v); e != nil {
			fail(w, e)
			return
		}
		h.moveMu.Lock()
		defer h.moveMu.Unlock()
		if e := h.expireMove(); e != nil {
			fail(w, e)
			return
		}
		out, e := fn(v)
		if e != nil {
			fail(w, e)
			return
		}
		writeJSON(w, 200, out)
	}
}
func (h *Hub) moveEndpoints(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/move/probe/{nonce}", h.probe)
	mux.HandleFunc("GET /v1/move/status", h.authorized(h.relayInfo))
	mux.HandleFunc("POST /v1/move/ack", h.authorized(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		var req struct {
			Revision int64 `json:"revision"`
		}
		if e := parse(r, &req); e != nil {
			return e
		}
		h.moveMu.RLock()
		defer h.moveMu.RUnlock()
		if h.held() || req.Revision != h.revision() {
			return bad(409, "当前中转版本已变化")
		}
		if e := h.recordRevision(d.ID, req.Revision); e != nil {
			return e
		}
		writeJSON(w, 200, true)
		return nil
	}))
	mux.HandleFunc("POST /v1/move/freeze", h.ownerControl(h.freeze))
	mux.HandleFunc("GET /v1/move/source/{move}/{job}", h.ownerControl(h.readChunk))
	mux.HandleFunc("POST /v1/move/renew/{move}", h.ownerControl(func(w http.ResponseWriter, r *http.Request, d proto.Device) error {
		if m := h.relay.Frozen; m == nil || m.ID != r.PathValue("move") {
			return bad(409, "迁移已经结束")
		}
		if e := h.renew(); e != nil {
			return e
		}
		writeJSON(w, 200, true)
		return nil
	}))
	mux.HandleFunc("POST /v1/move/cancel/{move}", h.ownerControl(h.abortMove))
	mux.HandleFunc("GET /v1/move/canceled/{move}", h.ownerControl(h.cancellationProof))
	mux.HandleFunc("POST /v1/move/publish", h.ownerControl(h.publishMove))
	mux.HandleFunc("POST /v1/move/claim", control(h, h.claimMove))
	mux.HandleFunc("POST /v1/move/drop", control(h, h.discardMove))
	mux.HandleFunc("POST /v1/move/target/{move}/{job}", h.targetAction(false))
	mux.HandleFunc("POST /v1/move/ready/{move}", h.targetAction(true))
	mux.HandleFunc("POST /v1/move/activate", control(h, h.activateMove))
}
