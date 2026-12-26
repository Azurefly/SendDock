// Package proto is shared by the NAS service and the desktop/headless clients.
package proto

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Version   = "0.3.0"
	Chunk     = 4 << 20
	Tus       = "1.0.0"
	Uploading = "uploading"
	Stored    = "stored"
	Completed = "completed"
	Canceled  = "canceled"
	Expired   = "expired"
	Waiting   = "waiting"
	Receiving = "receiving"
	Saved     = "saved"
	Failed    = "failed"
)

type Device struct {
	MetaKey   string `json:"-"`
	Verify    string `json:"-"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Platform  string `json:"platform"`
	PublicKey string `json:"publicKey,omitempty"`
	Owner     bool   `json:"owner"`
	LastSeen  int64  `json:"lastSeen"`
	Paused    bool   `json:"paused"`
	Revoked   bool   `json:"revoked"`
	Free      int64  `json:"free"`
	Route     string `json:"route,omitempty"`
}
type Pair struct {
	TokenHash string    `json:"tokenHash"`
	Directory Directory `json:"directory"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Platform  string    `json:"platform"`
	PublicKey string    `json:"publicKey"`
}
type Paired struct {
	Device Device `json:"device"`
	Token  string `json:"token"`
}
type Invite struct {
	Download string `json:"download,omitempty"`
	Code     string `json:"code"`
	Expires  int64  `json:"expires"`
}
type Meta struct {
	Sealed    []byte   `json:"sealed,omitempty"`
	Signature string   `json:"signature,omitempty"`
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Size      int64    `json:"size"`
	Bytes     int64    `json:"bytes"`
	Hash      string   `json:"hash"`
	To        []string `json:"to"`
}
type Delivery struct {
	Proof    string `json:"proof,omitempty"`
	Rate     int64  `json:"rate,omitempty"`
	Device   string `json:"device"`
	State    string `json:"state"`
	Offset   int64  `json:"offset"`
	Updated  int64  `json:"updated"`
	Location string `json:"location,omitempty"`
	Error    string `json:"error,omitempty"`
}
type Job struct {
	Meta
	Rate       int64      `json:"rate,omitempty"`
	From       string     `json:"from"`
	SenderName string     `json:"senderName"`
	Stage      string     `json:"stage"`
	Offset     int64      `json:"offset"`
	Created    int64      `json:"created"`
	Updated    int64      `json:"updated"`
	StoredAt   int64      `json:"storedAt,omitempty"`
	Expires    int64      `json:"expires"`
	Deliveries []Delivery `json:"deliveries"`
}

func (j *Job) Delivery(id string) *Delivery {
	for i := range j.Deliveries {
		if j.Deliveries[i].Device == id {
			return &j.Deliveries[i]
		}
	}
	return nil
}
func (j Job) Active() bool { return j.Stage == Uploading || j.Stage == Stored }

type Report struct {
	Proof    string `json:"proof,omitempty"`
	State    string `json:"state"`
	Offset   int64  `json:"offset"`
	Location string `json:"location,omitempty"`
	Error    string `json:"error,omitempty"`
}
type Snapshot struct {
	Directory *Directory   `json:"directory,omitempty"`
	Requests  []Enrollment `json:"requests,omitempty"`
	Approvals []Approval   `json:"approvals,omitempty"`
	Free      int64        `json:"free"`
	Now       int64        `json:"now"`
	Self      string       `json:"self"`
	Devices   []Device     `json:"devices"`
	Jobs      []Job        `json:"jobs"`
	Used      int64        `json:"used"`
	Quota     int64        `json:"quota"`
	Reserve   int64        `json:"reserve"`
	Limit     int64        `json:"limit"`
	Retention int64        `json:"retention"`
}

func (s Snapshot) Device(id string) *Device {
	for i := range s.Devices {
		if s.Devices[i].ID == id {
			return &s.Devices[i]
		}
	}
	return nil
}
func Now() int64             { return time.Now().UnixMilli() }
func ID() string             { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func Token() string          { return rand.Text() }
func Digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func HashReader(r io.Reader) (string, error) {
	h := sha256.New()
	_, err := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), err
}
func HashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return HashReader(f)
}

var ValidID = regexp.MustCompile("^[0-9a-f]{32}$").MatchString
var ValidHash = regexp.MustCompile("^[0-9a-f]{64}$").MatchString
var windowsReserved = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9¹²³]|LPT[0-9¹²³]|CONIN\$|CONOUT\$)(\..*)?$`)

// A name is a single visible, portable path component. Never trust a peer's OS rules.
func ValidName(s string, maxBytes int) bool {
	if len(s) == 0 || len(s) > maxBytes || !utf8.ValidString(s) || !strings.EqualFold(s, strings.TrimSpace(s)) || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.ContainsAny(s, `/\:*?"<>|`) || windowsReserved.MatchString(s) || !filepath.IsLocal(s) {
		return false
	}
	for _, c := range s {
		if unicode.IsControl(c) || unicode.In(c, unicode.Cf) || c == utf8.RuneError {
			return false
		}
	}
	return true
}
func Validate(m Meta) error {
	if !ValidID(m.ID) || !ValidHash(m.Hash) || !ValidName(m.Name, 220) || len(m.To) == 0 || len(m.To) > 32 || m.Size < 0 || m.Bytes < 128 || m.Bytes < m.Size || m.Bytes > 1<<50 {
		return errors.New("文件名、大小或接收设备无效")
	}
	seen := map[string]bool{}
	for _, id := range m.To {
		if !ValidID(id) || seen[id] {
			return errors.New("接收设备无效或重复")
		}
		seen[id] = true
	}
	return nil
}
func SyncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Atomic saves configuration, queue records and receipts before acknowledging them.
func Atomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	return SyncDir(dir)
}
func Check(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("本地读写失败 (%s): %w", pe.Op, pe.Err)
	}
	return err
}
