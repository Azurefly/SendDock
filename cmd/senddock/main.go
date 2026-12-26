// Command senddock is the NAS service, personal desktop, and headless CLI.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"golang.org/x/term"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"senddock/internal/vault"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"
	"senddock/internal/client"
	"senddock/internal/hub"
	"senddock/internal/proto"
	"senddock/internal/ui"
)

const help = `SendDock · 个人设备传输中心
  senddock                       启动本机桌面和后台收发
  senddock hub --data DIR        运行暂存服务（默认仅监听 127.0.0.1:8787）
  senddock hub-info --data DIR   查看当前中转服务器的身份指纹
  senddock hub-invite --data DIR --owner  仅限尚无设备的服务器重发初始化码
  senddock desk [--no-open] [文件...]      打开桌面，可带选中的文件和目录
  senddock pair --server URL --name NAME [--private URL] [--inbox DIR]
                                 从标准输入读取一次性配对码
  senddock invite [--json]       管理员生成 15 分钟有效的配对码和下载码
  senddock requests              查看待批准的申请和设备指纹
  senddock reapply               在首次申请过期或被拒后重新提交
  senddock approve ID 指纹        管理员核对设备指纹后批准
  senddock reject ID             拒绝申请
  senddock archive               查看本机密文收件
  senddock export [--out DIR] ID  验证身份后解密导出到独立目录
  senddock agent                 仅在后台收发，适合 Linux 服务
  senddock send --to PC[,Mac] 文件或目录...   加密投递，目录封装为 ZIP
  senddock devices [--json]      设备列表
  senddock status [--json]       所有设备上的任务进度与回执
  senddock pause | resume        暂停 / 恢复本机的自动接收
  senddock retry ID | cancel ID  重试失败接收或取消投递
  senddock revoke ID             管理员撤销设备
  senddock flush                 将本机待发队列上传至传输中心
  senddock relay [--json]        本机中转、容量与迁移版本
  senddock relay-check --server URL [--private URL]  只检测地址与身份
  senddock relay-move --server URL --fingerprint 指纹 [--private URL]
                                 管理员迁移或更新同一服务的地址
  senddock relay-back --fingerprint 指纹    管理员带最新任务迁回上个中心
  senddock relay-cancel --id 批次ID   管理员解除未提交的写入暂停
  senddock relay-clear --server URL --fingerprint 指纹   补发撤销回执
  senddock relay-ticket          管理员输出已签名的迁移凭证
  senddock relay-apply           从标准输入导入签名迁移凭证
  senddock version               打印版本
配置目录可用 SENDDOCK_HOME 或各命令的 --home 指定。--help 查看子命令参数。
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	e := run(ctx, os.Args[1:])
	cancel()
	if e != nil && !errors.Is(e, flag.ErrHelp) && !errors.Is(e, context.Canceled) {
		fmt.Fprintln(os.Stderr, "SendDock:", e)
		os.Exit(1)
	}
}
func envOr(key, other string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return other
}
func run(ctx context.Context, args []string) error {
	command := "desk"
	if len(args) > 0 {
		if _, e := os.Lstat(args[0]); e != nil || !filepath.IsAbs(args[0]) {
			command = args[0]
			args = args[1:]
		}
	}
	switch command {
	case "-h", "--help", "help":
		fmt.Print(help)
		return nil
	case "version", "--version":
		fmt.Println("SendDock", proto.Version)
		return nil
	case "hub", "hub-invite", "hub-info":
		return serveHub(ctx, command, args)
	}
	base, e := os.UserConfigDir()
	if runtime.GOOS == "windows" && filepath.IsAbs(os.Getenv("LOCALAPPDATA")) {
		base = os.Getenv("LOCALAPPDATA")
		e = nil
	}
	if e != nil {
		return e
	}
	dir := envOr("SENDDOCK_HOME", filepath.Join(base, "SendDock"))
	if command == "demo" {
		if localDemo != "yes" {
			return errors.New("保密版已关闭免验证的体验入口")
		}
		dir = envOr("SENDDOCK_DEMO_HOME", filepath.Join(base, "SendDock-Demo"))
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	home := flags.String("home", dir, "客户端配置目录")
	var addr, private, name, to, inbox, outDir, fingerprint, moveID string
	var bootstrap, usePassword bool
	var jsonOut, noOpen, enqueue, parentPipe bool
	switch command {
	case "desktop", "desk", "demo":
		flags.BoolVar(&noOpen, "no-open", false, "打印本地地址，不自动打开浏览器")
		flags.BoolVar(&parentPipe, "parent-pipe", false, "随原生桌面进程退出")
		if command != "demo" {
			flags.StringVar(&inbox, "inbox", client.DefaultInbox(), "首次配对时使用的收件目录")
		}
	case "pair":
		flags.BoolVar(&bootstrap, "bootstrap-owner", false, "仅限初始化全新传输中心")
		flags.BoolVar(&usePassword, "use-passphrase", false, "改用独立的本机口令保护")
		flags.StringVar(&addr, "server", client.DefaultServer, "传输中心地址，如 https://send.example.com")
		flags.StringVar(&private, "private", "", "优先尝试的 Tailscale 私有 HTTPS 地址")
		flags.StringVar(&name, "name", "", "此设备的唯一名称")
		flags.StringVar(&inbox, "inbox", client.DefaultInbox(), "收件目录")
	case "relay-check", "relay-move", "relay-back", "relay-clear":
		if command != "relay-back" {
			flags.StringVar(&addr, "server", "", "目标中转地址")
			flags.StringVar(&private, "private", "", "目标的可选私网地址")
		}
		if command == "relay-check" {
			flags.BoolVar(&jsonOut, "json", false, "输出 JSON")
		} else {
			flags.StringVar(&fingerprint, "fingerprint", "", "与目标核对的服务器指纹")
		}
	case "relay-cancel":
		flags.StringVar(&moveID, "id", "", "暂停中的迁移批次 ID")
	case "relay-apply", "relay-ticket":
	case "devices", "status", "invite", "requests", "archive", "relay":
		flags.BoolVar(&jsonOut, "json", false, "输出 JSON")
	case "send":
		flags.StringVar(&to, "to", "", "接收设备名或 ID，逗号分隔")
		flags.BoolVar(&enqueue, "enqueue", false, "仅加入本机队列，交给正在运行的 agent 或稍后 flush")
	case "export":
		flags.StringVar(&outDir, "out", "", "明文导出目录，默认在收件箱同级创建独立目录")
	case "agent", "reapply", "approve", "reject", "retry", "cancel", "revoke", "pause", "resume", "flush":
	default:
		return fmt.Errorf("未知命令 %q，请执行 senddock help", command)
	}
	if e = flags.Parse(args); e != nil {
		return e
	}
	dir, e = filepath.Abs(*home)
	if e != nil {
		return e
	}
	if inbox == client.DefaultInbox() {
		inbox = filepath.Join(dir, "inbox")
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	if st, e := os.Lstat(dir); e != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return errors.New("请使用权限为 0700 的专用配置目录")
	}
	switch command {
	case "demo", "desk", "desktop":
		if parentPipe {
			// The native parent owns the only write end. EOF also covers a
			// crash or force-quit, which cannot run applicationWillTerminate.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go func() {
				_, _ = io.Copy(io.Discard, os.Stdin)
				cancel()
			}()
		}
		return desktop(ctx, dir, inbox, noOpen, command == "demo", flags.Args())
	case "pair":
		if addr == "" || name == "" {
			return errors.New("请提供 --server 和 --name")
		}
		code, err := secret("请输入一次性配对码")
		if err != nil {
			return err
		}
		mode := vault.Mac
		pass := ""
		if !vault.Supported() || usePassword {
			mode = vault.Password
			pass, err = secret("设置本机独立口令（至少 14 个字符）")
			if err != nil {
				return err
			}
			confirm, e := secret("请再次输入本机口令")
			if e != nil {
				return e
			}
			if pass != confirm {
				return errors.New("两次输入的口令不一致")
			}
		}
		c, err := client.PairDevice(ctx, client.PairOptions{Dir: dir, Server: addr, Private: private, Name: name, Code: code, Inbox: inbox, Method: mode, Pass: pass, Bootstrap: bootstrap})
		if err != nil {
			return err
		}
		defer c.Close()
		if bootstrap {
			fmt.Println("已初始化管理员设备", c.Config.Name)
		} else {
			fmt.Println("请在管理员设备核对指纹并批准", c.Config.Member.Fingerprint())
		}
		fmt.Println("加密收件箱", c.Config.Inbox)
		return nil
	}
	pass, e := unlockInput(dir, command == "agent")
	if e != nil {
		return e
	}
	var c *client.Client
	var access *vault.FileAccess
	if command == "export" {
		c, access, e = client.UnlockSession(dir, pass, nil)
		defer access.Close()
	} else {
		c, e = client.LoadWith(dir, pass)
	}
	pass = ""
	if os.IsNotExist(e) {
		return errors.New("未配对，请先使用 senddock pair 或打开 SendDock 桌面")
	}
	if e != nil {
		return e
	}
	defer c.Close()
	if command == "relay" || strings.HasPrefix(command, "relay-") {
		return manageRelay(ctx, c, command, addr, private, fingerprint, moveID, jsonOut)
	}
	switch command {
	case "invite":
		inv, e := c.Invite(ctx)
		if e != nil {
			return e
		}
		if jsonOut {
			return json.NewEncoder(os.Stdout).Encode(inv)
		}
		if inv.Download != "" && term.IsTerminal(int(os.Stdout.Fd())) {
			fmt.Fprintln(os.Stderr, "安装包下载码", inv.Download)
		}
		fmt.Println(inv.Code)
		return nil
	case "reapply":
		code, e := secret("请输入管理员最新生成的配对码")
		if e != nil {
			return e
		}
		if e = c.Reapply(ctx, code); e != nil {
			return e
		}
		fmt.Println("申请已提交。设备指纹", c.Config.Member.Fingerprint())
		return nil
	case "requests":
		s, e := c.State(ctx)
		if e != nil {
			return e
		}
		if jsonOut {
			return json.NewEncoder(os.Stdout).Encode(s.Approvals)
		}
		for _, a := range s.Approvals {
			fmt.Println(a.ID, a.Name, a.Platform, a.Code)
		}
		if len(s.Approvals) == 0 {
			fmt.Println("没有待批准申请")
		}
		return nil
	case "approve", "reject":
		if flags.NArg() < 1 {
			return errors.New("请指定申请 ID")
		}
		fp := strings.Join(flags.Args()[1:], " ")
		if command == "approve" && fp == "" {
			return errors.New("请核对两端显示的指纹并提供完整指纹")
		}
		if e = c.Admin(ctx, flags.Arg(0), command, fp); e != nil {
			return e
		}
		fmt.Println("已处理申请")
		return nil
	case "archive":
		items, e := c.Archive()
		if e != nil {
			return e
		}
		if jsonOut {
			return json.NewEncoder(os.Stdout).Encode(items)
		}
		for _, v := range items {
			fmt.Println(v.ID, v.Name, v.Sender, v.Size, "字节")
		}
		if len(items) == 0 {
			fmt.Println("加密收件箱为空")
		}
		return nil
	case "export":
		if flags.NArg() != 1 {
			return errors.New("请提供完整收件 ID")
		}
		path, err := c.ExportUnlocked(ctx, flags.Arg(0), outDir, access)
		if path != "" {
			fmt.Println("已导出明文", path)
		}
		return err
	case "pause", "resume":
		if e = c.Pause(command == "pause"); e != nil {
			return e
		}
		_, e = c.Heartbeat(ctx)
		if e != nil {
			return e
		}
		if command == "pause" {
			fmt.Println("已暂停接收")
		} else {
			fmt.Println("已恢复接收")
		}
		return nil
	case "retry", "cancel", "revoke":
		if flags.NArg() != 1 {
			return errors.New("请给出完整 ID")
		}
		if e = c.Action(ctx, flags.Arg(0), command); e == nil {
			fmt.Println("操作已完成")
		}
		return e
	case "agent":
		lock, active, e := workerLock(dir)
		if e != nil {
			return e
		}
		if active {
			return errors.New("本机收发服务已在运行")
		}
		defer lock.Unlock()
		log.Println("SendDock 已启动，自动接收加密文件")
		c.Run(ctx)
		return nil
	case "devices", "status":
		return list(ctx, c, command, jsonOut)
	case "send", "flush":
		var pending []client.Pending
		if command == "send" {
			if flags.NArg() == 0 || to == "" {
				return errors.New("示例：senddock send --to 办公电脑 ./build.zip")
			}
			s, e := c.State(ctx)
			if e != nil {
				return e
			}
			for _, path := range flags.Args() {
				p, e := c.QueueFile(ctx, s, strings.Split(to, ","), path)
				if e != nil {
					return e
				}
				pending = append(pending, p)
				fmt.Printf("已加入本机加密队列  %s  %s\n", p.ID, p.Name)
			}
			if enqueue {
				return nil
			}
		} else {
			pending, e = c.Pending()
			if e != nil {
				return e
			}
		}
		lock, active, e := workerLock(dir)
		if e != nil {
			return e
		}
		if !active {
			defer lock.Unlock()
		}
		for _, p := range pending {
			if active {
				e = waitForStore(ctx, c, p)
			} else {
				_, e = c.Upload(ctx, p)
			}
			if e != nil {
				return e
			}
			fmt.Println("传输中心已确认暂存，可关闭发送设备 ·", p.Name)
		}
		return nil
	}
	return nil
}
func waitForStore(ctx context.Context, c *client.Client, p client.Pending) error {
	for {
		var j proto.Job
		e := c.JSON(ctx, "GET", "/v1/jobs/"+p.ID, nil, &j)
		if e != nil && client.Status(e) != 404 {
			return e
		}
		if j.Stage == proto.Canceled || j.Stage == proto.Expired {
			return errors.New("此任务已取消或过期")
		}
		if j.StoredAt > 0 && j.Hash == p.Hash {
			return nil
		}
		q, e := c.Pending()
		if e != nil {
			return e
		}
		for _, item := range q {
			if item.ID == p.ID && item.Error != "" {
				return errors.New(item.Error)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
func list(ctx context.Context, c *client.Client, kind string, asJSON bool) error {
	s, e := c.State(ctx)
	if e != nil {
		return e
	}
	if asJSON {
		if kind == "devices" {
			return json.NewEncoder(os.Stdout).Encode(s.Devices)
		}
		return json.NewEncoder(os.Stdout).Encode(s)
	}
	names := map[string]string{}
	for _, dev := range s.Devices {
		names[dev.ID] = dev.Name
		if kind == "devices" {
			status := "离线"
			if s.Now-dev.LastSeen < 25000 {
				status = "在线"
			}
			if dev.Paused {
				status = "暂停接收"
			}
			if dev.Revoked {
				status = "已撤销"
			}
			if dev.ID == s.Self {
				status += " · 本机"
			}
			fmt.Printf("%s  %s  %s  %s\n", dev.ID, dev.Name, dev.Platform, status)
		}
	}
	if kind == "devices" {
		return nil
	}
	labels := map[string]string{"uploading": "上传中", "stored": "已暂存", "completed": "已完成", "canceled": "已取消", "expired": "已过期", "receiving": "接收中", "waiting": "待接收", "failed": "失败", "saved": "密文已签收"}
	for _, j := range s.Jobs {
		fmt.Printf("%s  %s  %s  %s   上传 %.1f%%\n", j.ID, j.Name, names[j.From], labels[j.Stage], float64(j.Offset)*100/float64(j.Bytes))
		for _, d := range j.Deliveries {
			fmt.Printf("  → %s  %s %.1f%% %s %s\n", names[d.Device], labels[d.State], float64(d.Offset)*100/float64(j.Bytes), d.Location, d.Error)
		}
	}
	if len(s.Jobs) == 0 {
		fmt.Println("还没有传输任务")
	}
	return nil
}
func workerLock(dir string) (*flock.Flock, bool, error) {
	lock := flock.New(filepath.Join(dir, "worker.lock"))
	ok, err := lock.TryLock()
	return lock, !ok, err
}

func serveHub(ctx context.Context, cmd string, args []string) error {
	f := flag.NewFlagSet(cmd, flag.ContinueOnError)
	dir := f.String("data", "./senddock-data", "服务端私有数据目录")
	if cmd == "hub-info" {
		if e := f.Parse(args); e != nil {
			return e
		}
		fp, e := hub.LocalFingerprint(*dir)
		if e == nil {
			fmt.Println(fp)
		}
		return e
	}
	if cmd == "hub-invite" {
		owner := f.Bool("owner", false, "签发管理员配对码")
		if e := f.Parse(args); e != nil {
			return e
		}
		if _, e := os.Stat(filepath.Join(*dir, "senddock.sqlite")); e != nil {
			return errors.New("请指定已初始化的服务端目录")
		}
		inv, e := hub.LocalInvite(*dir, *owner)
		if e == nil {
			fmt.Println(inv.Code)
		}
		return e
	}
	installerDir := f.String("client-dir", "", "只读客户端安装包目录，留空关闭下载入口")
	address := f.String("listen", "127.0.0.1:8787", "监听地址")
	behind := f.Bool("behind-proxy", false, "明确允许在受保护的反向代理后使用非回环 HTTP")
	cert := f.String("tls-cert", "", "TLS 证书链文件")
	key := f.String("tls-key", "", "TLS 私钥文件")
	reserve := f.Int64("reserve-mib", 64, "为其他程序保留的磁盘空间 MiB")
	quota := f.Int64("quota-gib", 200, "全部未签收密文的总上限 GiB")
	limit := f.Int64("file-gib", 50, "单个文件上限 GiB")
	retention := f.Duration("retention", 7*24*time.Hour, "未收件的暂存时间")
	history := f.Duration("history", 90*24*time.Hour, "结束后任务元数据保留时间")
	if e := f.Parse(args); e != nil {
		return e
	}
	host, _, e := net.SplitHostPort(*address)
	if e != nil {
		return e
	}
	if (*cert == "") != (*key == "") {
		return errors.New("必须同时指定 --tls-cert 和 --tls-key")
	}
	if !net.ParseIP(host).IsLoopback() && *cert == "" && !*behind {
		return errors.New("非本机访问请启用 TLS，或在隔离的反代后使用 --behind-proxy")
	}
	if *reserve < 1 || *reserve > 1<<30 {
		return errors.New("磁盘预留空间应为 1 至 1073741824 MiB")
	}
	if *quota < 1 || *limit < 1 || *quota > 1<<20 || *limit > 1<<20 {
		return errors.New("文件和配额上限应为 1 至 1048576 GiB")
	}
	if *installerDir != "" {
		if st, err := os.Stat(*installerDir); err != nil || !st.IsDir() || !filepath.IsAbs(*installerDir) {
			return errors.New("请指定安装包目录绝对路径")
		}
	}
	h, e := hub.Open(hub.Options{Dir: *dir, InstallerDir: *installerDir, Quota: *quota << 30, Reserve: *reserve << 20, Limit: *limit << 30, Retention: *retention, History: *history})
	if e != nil {
		return e
	}
	defer h.Close()
	listener, e := net.Listen("tcp", *address)
	if e != nil {
		return e
	}
	defer listener.Close()
	path, e := h.Bootstrap()
	if e != nil {
		return e
	}
	if path != "" {
		log.Printf("管理员首次配对码已写入 %s（15 分钟有效），仅在受信设备使用。", path)
	}
	log.Printf("SendDock %s · %s", proto.Version, listener.Addr())
	return startHTTP(ctx, h, listener, *cert, *key)
}
func startHTTP(ctx context.Context, h *hub.Hub, listener net.Listener, cert, key string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}, Handler: h.Handler(), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32768}
	done := make(chan error, 1)
	go func() {
		if cert != "" {
			done <- srv.ServeTLS(listener, cert, key)
		} else {
			done <- srv.Serve(listener)
		}
	}()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			end, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			if e := srv.Shutdown(end); e != nil {
				return srv.Close()
			}
			return nil
		case <-tick.C:
			if e := h.Cleanup(); e != nil {
				log.Println("清理暂存:", e)
			}
		}
	}
}

func desktop(ctx context.Context, dir, inbox string, noOpen, demo bool, paths []string) error {
	lock, active, e := workerLock(dir)
	if e != nil {
		return e
	}
	for i, p := range paths {
		paths[i], e = filepath.Abs(p)
		if e != nil {
			return e
		}
	}
	if active {
		return openExisting(dir, noOpen, paths)
	}
	defer lock.Unlock()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var clients []*client.Client
	if demo {
		var finish func()
		clients, finish, e = startDemo(ctx, dir)
		if e != nil {
			return e
		}
		defer finish()
	}
	d := ui.New(ctx, stop, dir, inbox, demo, clients...)
	defer func() { stop(); d.Wait() }()
	if len(paths) > 0 {
		if e = d.AddPicks(paths); e != nil {
			return e
		}
	}
	return d.Serve(noOpen)
}
func openExisting(dir string, noOpen bool, paths []string) error {
	data, e := os.ReadFile(filepath.Join(dir, "desk.json"))
	if e != nil {
		return errors.New("收发进程已在运行，如需桌面请先退出命令行 agent")
	}
	var info ui.Bridge
	if json.Unmarshal(data, &info) != nil || len(info.Key) < 20 {
		return errors.New("本机桌面入口无效")
	}
	host, p, e := net.SplitHostPort(info.Host)
	if e != nil || host != "127.0.0.1" {
		return errors.New("无效主机")
	}
	if _, e = strconv.ParseUint(p, 10, 16); e != nil {
		return e
	}
	b, _ := json.Marshal(paths)
	req, e := http.NewRequest("POST", "http://"+info.Host+"/api/native", bytes.NewReader(b))
	if e != nil {
		return e
	}
	req.Header.Set("X-Native", info.Native)
	hc := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := hc.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return errors.New(string(body))
	}
	if noOpen {
		fmt.Println(info.URL())
		return nil
	}
	return ui.Open(info.URL())
}

// Demo exercises the real hub, encryption, disk queues and receipt flow.
// Only the loopback address and the three local device profiles are special.
func startDemo(parent context.Context, dir string) ([]*client.Client, func(), error) {
	ctx, cancel := context.WithCancel(parent)
	h, e := hub.Open(hub.Options{Dir: filepath.Join(dir, "nas")})
	if e != nil {
		cancel()
		return nil, nil, e
	}
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		cancel()
		h.Close()
		return nil, nil, e
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if e := startHTTP(ctx, h, l, "", ""); e != nil {
			log.Print(e)
			cancel()
		}
	}()
	finish := func() { cancel(); <-done; h.Close() }
	var out []*client.Client
	addr := "http://" + l.Addr().String()
	secretPath := filepath.Join(dir, "demo-only.key")
	b, e := os.ReadFile(secretPath)
	if os.IsNotExist(e) {
		b = []byte(proto.Token())
		e = proto.Atomic(secretPath, b)
	}
	if e != nil {
		finish()
		return nil, nil, e
	}
	for i, name := range []string{"随身 Mac", "办公 PC", "Linux 构建机"} {
		sub := filepath.Join(dir, fmt.Sprintf("device-%d", i))
		c, err := client.LoadWith(sub, string(b))
		if os.IsNotExist(err) {
			var inv proto.Invite
			if i == 0 {
				inv, err = h.Invite(true)
			} else {
				inv, err = out[0].Invite(ctx)
			}
			if err == nil {
				c, err = client.PairDevice(ctx, client.PairOptions{Dir: sub, Server: addr, Name: name, Code: inv.Code, Inbox: filepath.Join(dir, "收件箱", name), Bootstrap: i == 0, Pass: string(b), Method: vault.Password})
			}
			if err == nil && i != 0 {
				err = out[0].Admin(ctx, c.Config.ID, "approve", c.Config.Member.Fingerprint())
			}
			if err == nil && i == 1 {
				err = c.Pause(true)
			}
		}
		if err != nil {
			finish()
			return nil, nil, err
		}
		c.Config.Server = addr
		out = append(out, c)
	}
	return out, finish, nil
}

// Enabled only for isolated development builds. Release builds never use
// the local demo's non-interactive test password.
var localDemo string
var stdinReader = bufio.NewReader(os.Stdin)

func secret(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt, "  ")
		b, e := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		defer clear(b)
		return string(b), e
	}
	value, e := stdinReader.ReadString('\n')
	if e == io.EOF && value != "" {
		e = nil
	}
	if e != nil || len(value) > 16384 {
		return "", errors.New("无法读取验证信息，请使用交互终端或标准输入")
	}
	return strings.TrimSuffix(strings.TrimSuffix(value, "\n"), "\r"), nil
}
func unlockInput(dir string, agent bool) (string, error) {
	mode, e := vault.Mode(dir)
	if os.IsNotExist(e) {
		return "", errors.New("未配对。请先在本机使用 pair，或打开 SendDock 桌面")
	}
	if e != nil {
		return "", e
	}
	if mode == vault.Mac {
		return "", nil
	}
	if agent {
		if folder := os.Getenv("CREDENTIALS_DIRECTORY"); filepath.IsAbs(folder) {
			path := filepath.Join(folder, "senddock-pass")
			st, e := os.Lstat(path)
			if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 1026 {
				return "", errors.New("systemd 凭据不可用或权限过宽")
			}
			b, e := os.ReadFile(path)
			defer clear(b)
			return strings.TrimRight(string(b), "\r\n"), e
		}
	}
	return secret("请输入本机 SendDock 口令")
}
