package hub

import (
	_ "embed"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"senddock/internal/proto"
)

// Only these fixed package names, in a separate read-only deployment directory,
// can be served. Neither payload paths nor device credentials can be requested.
type installer struct{ ID, Name, File string }

var supported = []installer{
	{"windows-amd64", "Windows · 常用 64 位", "SendDock-Windows-x64.zip"},
	{"macos-arm64", "Mac · Apple 芯片", "SendDock-macOS-arm64.zip"},
	{"macos-amd64", "Mac · Intel", "SendDock-macOS-x64.zip"},
	{"linux-amd64", "Linux · x86-64", "SendDock-Linux-x64.tar.gz"},
	{"linux-arm64", "Linux · ARM64", "SendDock-Linux-arm64.tar.gz"},
	{"windows-arm64", "Windows · ARM64", "SendDock-Windows-arm64.zip"},
}

//go:embed portal.html
var portalPage string
var portalTemplate = template.Must(template.New("install").Parse(portalPage))

func samePortalOrigin(r *http.Request) bool {
	u, e := url.Parse(r.Header.Get("Origin"))
	if e != nil || u.User != nil || !strings.EqualFold(u.Host, r.Host) || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"))
}
func (h *Hub) hasInstaller(p installer) bool {
	st, e := os.Lstat(filepath.Join(h.cfg.InstallerDir, p.File))
	return e == nil && st.Mode().IsRegular() && st.Size() > 0
}
func (h *Hub) portal(w http.ResponseWriter, r *http.Request) { h.renderPortal(w, 200, "") }
func (h *Hub) renderPortal(w http.ResponseWriter, status int, msg string) {
	list := []installer{}
	for _, p := range supported {
		if h.hasInstaller(p) {
			list = append(list, p)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(status)
	_ = portalTemplate.Execute(w, struct {
		Packages         []installer
		Version, Message string
	}{list, proto.Version, msg})
}
func (h *Hub) packageDownload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		h.renderPortal(w, 400, "请使用下载页重新提交。")
		return
	}
	ticket := strings.ToUpper(strings.TrimSpace(r.PostForm.Get("ticket")))
	for _, p := range supported {
		if p.ID != r.PostForm.Get("package") || !h.hasInstaller(p) {
			continue
		}
		f, err := os.Open(filepath.Join(h.cfg.InstallerDir, p.File))
		if err != nil {
			break
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			break
		}
		if len(ticket) != 8 {
			h.renderPortal(w, 403, "请输入管理员设备显示的 8 位下载码。")
			return
		}
		res, err := h.db.Exec("UPDATE downloads SET remaining=remaining-1 WHERE hash=? AND expires>? AND remaining>0", proto.Digest(ticket), proto.Now())
		if err != nil {
			fail(w, err)
			return
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			h.renderPortal(w, 403, "下载码无效、已用完或已过期。请在管理员设备重新生成。")
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+p.File+`"`)
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.Copy(w, f)
		return
	}
	h.renderPortal(w, 404, "当前安装包不可用，请重新选择。")
}
