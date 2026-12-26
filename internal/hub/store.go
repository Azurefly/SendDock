// Package hub implements the single-user, multi-device delivery service.
// SQLite holds metadata only. Blob files always contain age ciphertext.
package hub

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	_ "modernc.org/sqlite"
	"senddock/internal/proto"
)

type Options struct {
	Dir          string
	InstallerDir string
	Quota        int64
	Reserve      int64
	Limit        int64
	Retention    time.Duration
	History      time.Duration
}

type Hub struct {
	moveMu        sync.RWMutex
	relay         relayState
	node          []byte
	incomingSizes map[string]int64
	cfg           Options
	db            *sql.DB
	lock          *flock.Flock
	changes       chan struct{}
	eventsMu      sync.Mutex
	presence      sync.Map // live device storage and route, not retained in SQLite
	proofMu       sync.Mutex
	nonces        map[string]int64
	reserve       sync.Mutex
	jobs          [64]sync.Mutex
	buffers       chan struct{}
}

const schema = `
PRAGMA busy_timeout=10000;
PRAGMA journal_mode=WAL;
PRAGMA synchronous=FULL;
PRAGMA foreign_keys=ON;
CREATE TABLE IF NOT EXISTS relay_settings (singleton INTEGER PRIMARY KEY CHECK(singleton=1),doc BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS relay_aborts (id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS relay_seen (device TEXT PRIMARY KEY,revision INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS devices(
 id TEXT PRIMARY KEY, name TEXT NOT NULL, platform TEXT NOT NULL,
 pub TEXT NOT NULL, verify TEXT NOT NULL, token TEXT UNIQUE NOT NULL,
 owner INTEGER NOT NULL, last INTEGER NOT NULL, paused INTEGER NOT NULL DEFAULT 0,
 revoked INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS active_names ON devices(name COLLATE NOCASE) WHERE revoked=0;
CREATE TABLE IF NOT EXISTS invites(hash TEXT PRIMARY KEY, expires INTEGER NOT NULL, owner INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS directory(singleton INTEGER PRIMARY KEY CHECK(singleton=1),doc BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS offers(ref TEXT PRIMARY KEY,proof TEXT NOT NULL,expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS pending(id TEXT PRIMARY KEY, token TEXT UNIQUE NOT NULL, doc BLOB NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS downloads(hash TEXT PRIMARY KEY, expires INTEGER NOT NULL, remaining INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS jobs(
 id TEXT PRIMARY KEY, sender TEXT NOT NULL REFERENCES devices(id), stage TEXT NOT NULL,
 bytes INTEGER NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL, expires INTEGER NOT NULL,
 doc TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS jobs_stage ON jobs(stage, expires);
CREATE INDEX IF NOT EXISTS jobs_created ON jobs(created DESC);`

func connect(dir string) (*sql.DB, error) {
	if dir == "" {
		return nil, errors.New("请指定数据目录")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "senddock.sqlite"))
	if err != nil {
		return nil, err
	}
	// One connection keeps PRAGMAs and read/modify/write transactions consistent.
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func Open(opt Options) (*Hub, error) {
	if opt.Quota == 0 {
		opt.Quota = 200 << 30
	}
	if opt.Limit == 0 {
		opt.Limit = 50 << 30
	}
	if opt.Retention == 0 {
		opt.Retention = 7 * 24 * time.Hour
	}
	if opt.History == 0 {
		opt.History = 90 * 24 * time.Hour
	}
	if opt.Reserve == 0 {
		opt.Reserve = 16 << 20
	}
	if opt.Dir == "" || opt.Reserve < 0 || opt.Quota < 1 || opt.Limit < 1 || opt.Retention < time.Second || opt.History < time.Second {
		return nil, errors.New("请检查存储目录、配额、保留期限和文件大小限制")
	}
	if err := os.MkdirAll(filepath.Join(opt.Dir, "blobs"), 0700); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(opt.Dir, "hub.lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("该数据目录已有服务在运行")
	}
	db, err := connect(opt.Dir)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	if _, err = db.Exec("SELECT verify FROM devices LIMIT 0"); err != nil {
		db.Close()
		lock.Unlock()
		return nil, errors.New("不兼容的旧数据目录，请使用空目录或恢复加密版本备份")
	}
	h := &Hub{cfg: opt, nonces: make(map[string]int64), db: db, lock: lock, changes: make(chan struct{}), buffers: make(chan struct{}, 8)}
	if err = h.openRelay(); err != nil {
		h.Close()
		return nil, err
	}
	if err = h.Cleanup(); err != nil {
		h.Close()
		return nil, err
	}
	return h, nil
}
func (h *Hub) Close() error {
	err := h.db.Close()
	return errors.Join(err, h.lock.Unlock())
}
func (h *Hub) signal() {
	h.eventsMu.Lock()
	close(h.changes)
	h.changes = make(chan struct{})
	h.eventsMu.Unlock()
}
func (h *Hub) changed() <-chan struct{} {
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	return h.changes
}
func (h *Hub) blob(id string) string { return filepath.Join(h.blobDir(), id+".age") }
func (h *Hub) jobLock(id string) *sync.Mutex {
	sum := 0
	for _, b := range []byte(id) {
		sum = (sum*31 + int(b)) % len(h.jobs)
	}
	return &h.jobs[sum]
}

func issue(db *sql.DB, owner bool) (proto.Invite, error) {
	// 100 random bits, single use. Only the hash persists on the server.
	code := proto.Token()[:20]
	inv := proto.Invite{Code: code, Expires: proto.Now() + (15 * time.Minute).Milliseconds()}
	_, err := db.Exec("INSERT INTO invites VALUES (?,?,?)", proto.Digest(inv.Code), inv.Expires, owner)
	return inv, err
}

// LocalInvite is for recovery by someone with direct access to the server's data directory.
func LocalInvite(dir string, owner bool) (proto.Invite, error) {
	db, err := connect(dir)
	if err != nil {
		return proto.Invite{}, err
	}
	defer db.Close()
	var n int
	if e := db.QueryRow("SELECT count(*) FROM devices").Scan(&n); e != nil {
		return proto.Invite{}, e
	}
	var state []byte
	var relay relayState
	if e := db.QueryRow("SELECT doc FROM relay_settings WHERE singleton=1").Scan(&state); e != nil && !errors.Is(e, sql.ErrNoRows) {
		return proto.Invite{}, e
	}
	if len(state) > 0 && (json.Unmarshal(state, &relay) != nil || relay.Incoming != nil) {
		return proto.Invite{}, errors.New("迁移未完成或状态异常，禁止生成初始化码")
	}
	if !owner || n > 0 {
		return proto.Invite{}, errors.New("仅未初始化的传输中心可签发首台管理员码。新增设备需要已配对管理员批准")
	}
	if _, e := db.Exec("DELETE FROM invites"); e != nil {
		return proto.Invite{}, e
	}
	return issue(db, true)
}
func (h *Hub) Invite(owner bool) (proto.Invite, error) { return issue(h.db, owner) }

// Bootstrap creates a local single-use owner code. It is never served over HTTP.
func (h *Hub) Bootstrap() (string, error) {
	if h.relay.Incoming != nil {
		return "", nil
	}
	var n int
	if err := h.db.QueryRow("SELECT count(*) FROM devices WHERE owner=1 AND revoked=0").Scan(&n); err != nil {
		return "", err
	}
	if n != 0 {
		return "", nil
	}
	path := filepath.Join(h.cfg.Dir, "pair-code")
	if _, err := h.db.Exec("DELETE FROM invites WHERE owner=1"); err != nil {
		return "", err
	}
	inv, err := issue(h.db, true)
	if err != nil {
		return "", err
	}
	return path, proto.Atomic(path, []byte(inv.Code+"\n"))
}

const devColumns = "id,name,platform,pub,verify,owner,last,paused,revoked"

type scanner interface{ Scan(...any) error }

func readDevice(row scanner) (d proto.Device, err error) {
	err = row.Scan(&d.ID, &d.Name, &d.Platform, &d.PublicKey, &d.Verify, &d.Owner, &d.LastSeen, &d.Paused, &d.Revoked)
	if d.Revoked {
		d.PublicKey = ""
	}
	return
}
func (h *Hub) auth(token string) (proto.Device, error) {
	if len(token) < 20 || len(token) > 128 {
		return proto.Device{}, sql.ErrNoRows
	}
	return readDevice(h.db.QueryRow("SELECT "+devColumns+" FROM devices WHERE token=? AND revoked=0", proto.Digest(token)))
}

func (h *Hub) job(id string) (j proto.Job, err error) {
	var b []byte
	if err = h.db.QueryRow("SELECT doc FROM jobs WHERE id=?", id).Scan(&b); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = bad(404, "任务不存在或已清理")
		}
		return
	}
	err = json.Unmarshal(b, &j)
	return
}
func (h *Hub) list(query string, args ...any) ([]proto.Job, error) {
	rows, err := h.db.Query("SELECT doc FROM jobs "+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []proto.Job{}
	for rows.Next() {
		var b []byte
		var j proto.Job
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &j); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
func (h *Hub) used() (n int64, err error) {
	err = h.db.QueryRow("SELECT coalesce(sum(bytes),0) FROM jobs WHERE stage IN ('uploading','stored')").Scan(&n)
	return
}
func (h *Hub) state(self string) (s proto.Snapshot, err error) {
	s = proto.Snapshot{Self: self, Quota: h.cfg.Quota, Limit: h.cfg.Limit, Retention: h.cfg.Retention.Milliseconds(), Now: proto.Now()}
	rows, err := h.db.Query("SELECT " + devColumns + " FROM devices ORDER BY rowid")
	if err != nil {
		return s, err
	}
	for rows.Next() {
		d, e := readDevice(rows)
		if e != nil {
			rows.Close()
			return s, e
		}
		d.Free = -1
		if v, ok := h.presence.Load(d.ID); ok && !d.Revoked {
			p := v.(presence)
			d.Free = p.Free
			d.Route = p.Route
		}
		s.Devices = append(s.Devices, d)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()
	if s.Used, err = h.used(); err != nil {
		return s, err
	}
	s.Reserve = h.cfg.Reserve
	s.Free = proto.Available(h.blobDir())
	d, e := h.directory()
	if e != nil {
		return s, e
	}
	s.Directory = &d
	if d.Root().ID == self {
		if s.Requests, e = h.requests(); e != nil {
			return s, e
		}
	}
	s.Jobs, err = h.list("ORDER BY created DESC,rowid DESC")
	return
}

// Caller holds the per-job lock. Commit first, then free the ciphertext.
// A crash between the two leaves a harmless orphan picked up by Cleanup.
func (h *Hub) save(j *proto.Job, create bool) error {
	j.Updated = proto.Now()
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if create {
		_, err = h.db.Exec("INSERT INTO jobs VALUES(?,?,?,?,?,?,?,?)", j.ID, j.From, j.Stage, j.Bytes, j.Created, j.Updated, j.Expires, string(b))
	} else {
		_, err = h.db.Exec("UPDATE jobs SET stage=?,updated=?,expires=?,doc=? WHERE id=?", j.Stage, j.Updated, j.Expires, string(b), j.ID)
	}
	if err != nil {
		return err
	}
	if !j.Active() {
		h.removeBlob(j.ID)
	}
	h.signal()
	return nil
}
func (h *Hub) removeBlob(id string) {
	if err := os.Remove(h.blob(id)); err != nil && !os.IsNotExist(err) {
		log.Printf("临时文件 %s 清理失败: %v", id, err)
	}
}
func (h *Hub) create(from string, m proto.Meta) (proto.Job, error) {
	if err := proto.Validate(m); err != nil {
		return proto.Job{}, bad(400, err.Error())
	}
	if m.Size > h.cfg.Limit || m.Bytes > h.cfg.Limit+(h.cfg.Limit/100)+1024*1024 {
		return proto.Job{}, bad(413, "超出单文件上限")
	}
	mu := h.jobLock(m.ID)
	mu.Lock()
	defer mu.Unlock()
	h.reserve.Lock()
	defer h.reserve.Unlock()
	j, e := h.job(m.ID)
	if e == nil {
		b, _ := json.Marshal(j.Meta)
		c, _ := json.Marshal(m)
		if j.From == from && subtle.ConstantTimeCompare(b, c) == 1 {
			return j, nil
		}
		return proto.Job{}, bad(409, "任务 ID 冲突")
	}
	if statusOf(e) != 404 {
		return proto.Job{}, e
	}
	n, e := h.used()
	if e != nil {
		return proto.Job{}, e
	}
	// Count promised but not written bytes as well as actual free space.
	var outstanding, count int64
	if err := h.db.QueryRow("SELECT coalesce(sum(bytes - json_extract(doc,'$.offset')),0),count(*) FROM jobs WHERE stage='uploading'").Scan(&outstanding, &count); err != nil {
		return j, err
	}
	if count >= 128 {
		return j, bad(429, "同时排队的文件过多，请稍后重试")
	}
	var activeBytes int64
	if err := h.db.QueryRow("SELECT coalesce(sum(length(doc)),0) FROM jobs WHERE stage IN ('uploading','stored')").Scan(&activeBytes); err != nil {
		return j, err
	}
	if activeBytes >= 4<<20 {
		return j, bad(507, "等待部分收件设备签收后再试")
	}
	if err := h.spaceFor(outstanding + m.Bytes); err != nil {
		return j, err
	}
	if m.Bytes > h.cfg.Quota-n {
		return proto.Job{}, bad(507, "暂存空间不足，等待其他任务签收或取消后重试")
	}
	now := proto.Now()
	var senderName string
	if e := h.db.QueryRow("SELECT name FROM devices WHERE id=? AND revoked=0", from).Scan(&senderName); e != nil {
		return j, bad(403, "设备无效")
	}
	j = proto.Job{Meta: m, From: from, SenderName: senderName, Stage: proto.Uploading, Created: now, Expires: now + h.cfg.Retention.Milliseconds()}
	for _, id := range m.To {
		var available bool
		if err := h.db.QueryRow("SELECT EXISTS(SELECT 1 FROM devices WHERE id=? AND revoked=0)", id).Scan(&available); err != nil {
			return j, err
		}
		if id == from || !available {
			return j, bad(400, "请指定其他已配对的设备")
		}
		j.Deliveries = append(j.Deliveries, proto.Delivery{Device: id, State: proto.Waiting, Updated: now})
	}
	e = h.save(&j, true)
	return j, e
}

func (h *Hub) spaceFor(bytes int64) error {
	free := proto.Available(h.blobDir())
	if free >= 0 && free-h.cfg.Reserve < bytes {
		return bad(507, "暂存磁盘已达预留空间，请等待其他文件签收或释放空间后再试")
	}
	return nil
}

func finish(j *proto.Job) {
	for _, d := range j.Deliveries {
		if d.State != proto.Saved && d.State != proto.Canceled {
			return
		}
	}
	j.Stage = proto.Completed
	for _, d := range j.Deliveries {
		if d.State != proto.Saved {
			j.Stage = proto.Canceled
		}
	}
}
func endJob(j *proto.Job, reason string) {
	j.Stage = reason
	for i := range j.Deliveries {
		d := &j.Deliveries[i]
		if d.State != proto.Saved && d.State != proto.Canceled {
			d.State = reason
			d.Updated = proto.Now()
		}
	}
}
func (h *Hub) cleanupData() error {
	now := proto.Now()
	for _, table := range []string{"offers", "pending"} {
		if _, err := h.db.Exec("DELETE FROM "+table+" WHERE expires<=?", now); err != nil {
			return err
		}
	}
	if _, err := h.db.Exec("DELETE FROM downloads WHERE expires<=? OR remaining<=0", now); err != nil {
		return err
	}
	if _, err := h.db.Exec("DELETE FROM invites WHERE expires<=?", now); err != nil {
		return err
	}
	if _, err := h.db.Exec("DELETE FROM jobs WHERE stage NOT IN ('stored','uploading') AND updated<?", now-h.cfg.History.Milliseconds()); err != nil {
		return err
	}
	revoked := map[string]bool{}
	rows, err := h.db.Query("SELECT id FROM devices WHERE revoked=1")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if e := rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		revoked[id] = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	jobs, err := h.list("WHERE stage IN ('stored','uploading')")
	if err != nil {
		return err
	}
	for _, x := range jobs {
		guard := h.jobLock(x.ID)
		guard.Lock()
		j, err := h.job(x.ID)
		if err == nil && j.Active() {
			changed := false
			if j.Expires <= now {
				endJob(&j, proto.Expired)
				changed = true
			} else if revoked[j.From] {
				endJob(&j, proto.Canceled)
				changed = true
			} else {
				for i := range j.Deliveries {
					d := &j.Deliveries[i]
					if revoked[d.Device] && d.State != proto.Saved && d.State != proto.Canceled {
						d.State = proto.Canceled
						d.Updated = now
						changed = true
					}
				}
				if changed {
					finish(&j)
				}
			}
			if changed {
				err = h.save(&j, false)
			}
		}
		guard.Unlock()
		if err != nil && statusOf(err) != 404 {
			return err
		}
	}
	files, err := os.ReadDir(h.blobDir())
	if err != nil {
		return err
	}
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".age")
		if !ok || !proto.ValidID(id) || file.IsDir() {
			continue
		}
		mu := h.jobLock(id)
		mu.Lock()
		j, e := h.job(id)
		if statusOf(e) == 404 || e == nil && !j.Active() {
			h.removeBlob(id)
		}
		mu.Unlock()
		if e != nil && statusOf(e) != 404 {
			return fmt.Errorf("检查暂存文件: %w", e)
		}
	}
	return nil
}
