package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"senddock/internal/proto"
)

type RelayOverview struct {
	Address    proto.Relay      `json:"address"`
	Endpoint   string           `json:"endpoint"`
	Revision   int64            `json:"revision"`
	Owner      bool             `json:"owner"`
	Info       *proto.RelayInfo `json:"info,omitempty"`
	Live       *Probe           `json:"live,omitempty"`
	Candidates []Candidate      `json:"candidates"`
	Previous   *proto.Relay     `json:"previous,omitempty"`
	Ticket     string           `json:"ticket,omitempty"`
	Error      string           `json:"error,omitempty"`
}
type MoveProgress struct {
	Phase       string `json:"phase"`
	Bytes       int64  `json:"bytes"`
	Total       int64  `json:"total"`
	Jobs        int    `json:"jobs"`
	Error       string `json:"error,omitempty"`
	Running     bool   `json:"running"`
	Destination string `json:"destination,omitempty"`
}

func (c *Client) Overview(ctx context.Context) RelayOverview {
	if e := c.syncRoute(); e != nil {
		return RelayOverview{Address: c.Route(), Owner: c.Config.Member.Owner, Candidates: []Candidate{}, Error: e.Error()}
	}
	out := RelayOverview{Address: c.Route(), Revision: c.Revision(), Endpoint: c.endpoint(), Owner: c.Config.Member.Owner, Candidates: []Candidate{}}
	if out.Owner {
		list, e := c.Candidates()
		if e != nil {
			out.Error = e.Error()
		} else {
			out.Candidates = list
		}
		if t := c.route.Load(); t != nil {
			out.Previous = &t.Move.From
			out.Ticket = t.Ticket()
		}
	}
	probe, e := c.probe(ctx, out.Endpoint)
	if e != nil && out.Endpoint != out.Address.Server {
		out.Endpoint = out.Address.Server
		probe, e = c.probe(ctx, out.Endpoint)
	}
	if e != nil {
		out.Error = e.Error()
		return out
	}
	out.Live = &probe
	if out.Address.Key != "" && probe.Relay.Key != out.Address.Key {
		out.Error = "当前服务器身份已改变，无法管理中转"
		return out
	}
	out.Address.Key = probe.Relay.Key
	info, e := c.relayStatus(ctx, out.Endpoint)
	if e != nil {
		out.Error = e.Error()
		return out
	}
	if info.Key != probe.Relay.Key {
		out.Error = "中转身份不一致"
		return out
	}
	// Resolve names from the locally decrypted directory only.
	for i, id := range info.Awaiting {
		if _, label, ok := c.person(id); ok && label.Name != "" {
			info.Awaiting[i] = label.Name
		}
	}
	out.Info = &info
	if info.Forward != nil && out.Owner {
		out.Ticket = info.Forward.Ticket()
	}
	if info.Current != nil && out.Owner && info.Forward == nil {
		out.Previous = &info.Current.Move.From
		out.Ticket = info.Current.Ticket()
	}
	return out
}
func (c *Client) cancelSource(ctx context.Context, source string, m proto.Move) error {
	var ack proto.MoveCancel
	if e := c.relayJSON(ctx, source, "POST", "/v1/move/cancel/"+m.ID, struct{}{}, &ack, paired); e != nil {
		return e
	}
	if !ack.Valid(m) {
		return errors.New("无法核对原服务器的撤销回执")
	}
	// The acknowledgement contains no credentials. It cannot abort another
	// batch or one for which the old hub issued a commit.
	_ = c.relayJSON(ctx, m.To.Server, "POST", "/v1/move/drop", ack, nil, anonymous)
	return nil
}

// ClearCanceled replays an already durable abort decision. Unlike
// CancelFrozen, it is incapable of canceling a live handoff.
func (c *Client) ClearCanceled(ctx context.Context, to proto.Relay, id string) error {
	if !c.Config.Member.Owner || !proto.ValidID(id) || !to.Valid() {
		return errors.New("请用管理员设备确认目标与待清理的迁移批次")
	}
	p, e := c.CheckRelay(ctx, to.Server, to.Private)
	if e != nil {
		return e
	}
	if p.Relay != to || p.Kind != "receiving" || p.Pending != id {
		return errors.New("目标身份或批次已变化，请重新检测")
	}
	src := c.Overview(ctx)
	if src.Info == nil {
		return errors.New("无法核实撤销记录，请检查原中心连接")
	}
	var ack proto.MoveCancel
	if e = c.relayJSON(ctx, src.Endpoint, "GET", "/v1/move/canceled/"+id, nil, &ack, paired); e != nil {
		return e
	}
	if !ack.Valid(proto.Move{ID: id, From: src.Address}) {
		return errors.New("无法核对原服务器的撤销回执")
	}
	return c.relayJSON(ctx, to.Server, "POST", "/v1/move/drop", ack, nil, anonymous)
}
func (c *Client) CancelFrozen(ctx context.Context, id string) error {
	if !c.Config.Member.Owner {
		return errors.New("仅管理员可取消迁移")
	}
	state := c.Overview(ctx)
	if state.Info == nil || state.Info.Frozen == nil || state.Info.Frozen.ID != id {
		return errors.New("该迁移已结束或请求不匹配，请刷新")
	}
	return c.cancelSource(ctx, state.Endpoint, *state.Info.Frozen)
}
func (c *Client) copyBlock(ctx context.Context, source, dest, id, name string, off int64, block []byte, n int64) error {
	headers := map[string]string{"Upload-Offset": strconv.FormatInt(off, 10), "Content-Type": "application/octet-stream"}
	suffix := id + "/" + name
	if name != "manifest" {
		res, e := c.blockRequest(ctx, source, "GET", "/v1/move/source/"+suffix, nil, headers, paired)
		if e != nil {
			return e
		}
		block, e = io.ReadAll(io.LimitReader(res.Body, n+1))
		res.Body.Close()
		if e != nil || int64(len(block)) != n {
			return errors.New("原服务器返回的密文分块不完整")
		}
	}
	res, e := c.blockRequest(ctx, dest, "POST", "/v1/move/target/"+suffix, block, headers, signatureOnly)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	var ok bool
	if json.NewDecoder(io.LimitReader(res.Body, 128)).Decode(&ok) != nil || !ok {
		return errors.New("目标未确认迁移分块")
	}
	return nil
}
func (c *Client) blockRequest(ctx context.Context, base, method, path string, b []byte, headers map[string]string, mode credentials) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		res, e := c.request(ctx, base, method, path, b, headers, mode)
		if e != nil {
			return nil, e
		}
		if res.StatusCode == 200 {
			return res, nil
		}
		if res.StatusCode != 429 || attempt == 3 {
			return nil, responseError(res)
		}
		res.Body.Close()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (c *Client) startSnapshot(ctx context.Context, base string, m *proto.Move) ([]byte, proto.Manifest, error) {
	var snap proto.Manifest
	b, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	res, e := c.request(ctx, base, "POST", "/v1/move/freeze", b, nil, paired)
	if e != nil {
		return nil, snap, e
	}
	if res.StatusCode != 200 {
		return nil, snap, responseError(res)
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, proto.MaxManifest+1))
	if e != nil || len(data) > proto.MaxManifest || json.Unmarshal(data, &snap) != nil {
		return nil, snap, errors.New("原服务器的迁移清单不完整")
	}
	m.Length = int64(len(data))
	m.Manifest = proto.Digest(string(data))
	m.Bytes = snap.Size()
	if e = snap.Validate(*m); e != nil {
		return nil, snap, e
	}
	if e = c.acceptDirectory(snap.Directory, true); e != nil {
		return nil, snap, e
	}
	if snap.Tokens[c.Config.ID] != proto.Digest(c.Config.Token) {
		return nil, snap, errors.New("管理员凭据与原中心不匹配")
	}
	return data, snap, nil
}

func (c *Client) publish(ctx context.Context, source string, ready proto.Transfer) error {
	var signed proto.Transfer
	e := c.relayJSON(ctx, source, "POST", "/v1/move/publish", ready, &signed, paired)
	if e != nil {
		// Losing the HTTP acknowledgement does not imply that the previous
		// writer can be re-enabled. Retrieve its durable decision instead.
		check, stop := context.WithTimeout(context.Background(), 12*time.Second)
		defer stop()
		info, err := c.relayStatus(check, source)
		if err != nil {
			return fmt.Errorf("暂时无法确认切换结果，请恢复网络后刷新，客户端会自动复查：%w", e)
		}
		switch {
		case info.Forward != nil && info.Forward.Move == ready.Move:
			signed = *info.Forward
		case info.Current != nil && info.Current.Move == ready.Move:
			signed = *info.Current
		default:
			return e
		}
	}
	if signed.Move != ready.Move || !signed.Valid(c.Config.Root) {
		return errors.New("原服务器的切换确认无效")
	}
	if e := c.follow(ctx, signed); e != nil {
		if t := c.route.Load(); t != nil && *t == signed {
			return nil
		}
		return fmt.Errorf("原中心已停止写入，待新中心恢复后自动完成切换：%w", e)
	}
	return nil
}

// Slow storage can take longer than the source lease to re-read and
// verify all ciphertext. Only keep the freeze alive while waiting for
// the bounded verification request, never after the client disappears.
func (c *Client) awaitReady(ctx context.Context, source string, m proto.Move) (proto.Transfer, error) {
	verify, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-verify.Done():
				return
			case <-ticker.C:
				e := c.relayJSON(verify, source, "POST", "/v1/move/renew/"+m.ID, struct{}{}, nil, paired)
				if Status(e) == 409 {
					cancel()
					return
				}
			}
		}
	}()
	var ready proto.Transfer
	e := c.relayJSON(verify, m.To.Server, "POST", "/v1/move/ready/"+m.ID, struct{}{}, &ready, signatureOnly)
	cancel()
	<-done
	return ready, e
}

// Migrate is entered after local administrator reauthentication. It never
// gives the receiving hub the source bearer or an unencrypted device key.
func (c *Client) Migrate(ctx context.Context, to proto.Relay, setup string, notify func(MoveProgress)) (err error) {
	if !c.Config.Member.Owner {
		return errors.New("仅管理员可以迁移中转服务器")
	}
	if !c.moveMu.TryLock() {
		return errors.New("本机已有迁移任务")
	}
	defer c.moveMu.Unlock()
	if !to.Valid() {
		return errors.New("请先检测目标服务器并核对身份")
	}
	progress := MoveProgress{Running: true, Destination: to.Server}
	report := func(phase string) {
		progress.Phase = phase
		if notify != nil {
			notify(progress)
		}
	}
	defer func() {
		progress.Running = false
		if err != nil {
			progress.Error = proto.Check(err).Error()
			report("failed")
		} else {
			report("done")
		}
	}()
	report("checking")
	src := c.Overview(ctx)
	if src.Info == nil {
		return errors.New("原服务器不可用：" + src.Error)
	}
	info := src.Info
	if info.Forward != nil {
		if e := c.follow(ctx, *info.Forward); e != nil {
			return e
		}
		return errors.New("本机刚跟随上次迁移，已更新服务器地址，请重新检测")
	}
	if src.Revision != info.Revision {
		if info.Current != nil {
			if e := c.follow(ctx, *info.Current); e != nil {
				return e
			}
		}
		return errors.New("中转设置刚刚变化，请刷新后再试")
	}
	if info.Frozen != nil {
		return errors.New("原中心仍有迁移，请先恢复原中心写入")
	}
	if to == src.Address {
		return errors.New("当前已经在使用这个地址")
	}
	check, e := c.CheckRelay(ctx, to.Server, to.Private)
	if e != nil {
		return e
	}
	if check.Relay != to {
		return errors.New("目标与上次检测的身份不同，未修改原服务器")
	}
	m := proto.Move{ID: proto.ID(), From: src.Address, To: to, Root: c.Config.Root, Owner: c.Config.ID, Revision: info.Revision + 1, Directory: info.Directory, Issued: proto.Now()}
	if !m.Basic() {
		return errors.New("新旧地址无效或不能降级到明文连接")
	}
	if m.Alias() {
		if check.Kind != "active" {
			return errors.New("当前服务器正在迁移，无法修改地址")
		}
		m.Sign(c.Config.Signing)
		report("switching")
		return c.publish(ctx, src.Endpoint, proto.Transfer{Move: m})
	}
	code := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(setup)))
	var claimHash string
	switch check.Kind {
	case "empty":
		if !check.SetupAvailable {
			return errors.New("目标初始化码已过期，请在新机重新签发")
		}
		if !check.proof.Accepts(code) {
			return errors.New("目标初始化码与服务器不匹配，原中心未暂停")
		}
		claimHash = proto.Digest(code)
	case "retired":
		if info.Current == nil || info.Current.Move.From.Key != to.Key {
			return errors.New("只允许迁回最近一次使用的原中心")
		}
	case "receiving":
		return errors.New("目标存在未结束的迁移。若原中心已取消该批次，请先补发撤销回执")
	default:
		return errors.New("目标已有设备或正在服务，不能覆盖。请选择空白服务器")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	report("freezing")
	defer func() {
		if err == nil {
			return
		}
		cancelCtx, stop := context.WithTimeout(context.Background(), 12*time.Second)
		defer stop()
		// Once a decision was committed this cannot undo it.
		cancelErr := c.cancelSource(cancelCtx, src.Endpoint, m)
		if cancelErr != nil && Status(cancelErr) != 409 {
			err = fmt.Errorf("%w。原中心状态待复查，尚未切换的暂停会在空闲 15 分钟后解除", err)
		} else if cancelErr == nil && errors.Is(err, context.Canceled) {
			err = errors.New("迁移已取消，原中心已恢复写入")
		}
	}()
	raw, manifest, e := c.startSnapshot(ctx, src.Endpoint, &m)
	if e != nil {
		return e
	}
	defer clear(raw)
	m.Sign(c.Config.Signing)
	progress.Total = m.Length + m.Bytes
	progress.Jobs = len(manifest.Jobs)
	report("claiming")
	if e = c.relayJSON(ctx, to.Server, "POST", "/v1/move/claim", m.Claim(claimHash), nil, anonymous); e != nil {
		return e
	}
	report("copying")
	copyItem := func(name string, size int64) error {
		for off := int64(0); off < size; off += proto.MoveChunk {
			n := min(int64(proto.MoveChunk), size-off)
			var b []byte
			if name == "manifest" {
				b = raw[off : off+n]
			}
			part, stop := context.WithTimeout(ctx, 3*time.Minute)
			e := c.copyBlock(part, src.Endpoint, to.Server, m.ID, name, off, b, n)
			stop()
			if e != nil {
				return e
			}
			progress.Bytes += n
			report("copying")
		}
		return nil
	}
	if e = copyItem("manifest", m.Length); e != nil {
		return e
	}
	for _, j := range manifest.Jobs {
		if j.Active() {
			if e = copyItem(j.ID, j.Offset); e != nil {
				return e
			}
		}
	}
	report("verifying")
	ready, e := c.awaitReady(ctx, src.Endpoint, m)
	if e != nil {
		return e
	}
	if ready.Move != m || !ready.Prepared() {
		return errors.New("未收到目标服务器的完整校验回执")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	report("switching")
	return c.publish(ctx, src.Endpoint, ready)
}
