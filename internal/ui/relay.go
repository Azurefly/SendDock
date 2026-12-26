package ui

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"senddock/internal/client"
	"senddock/internal/proto"
)

type migrationTask struct {
	mu       sync.Mutex
	progress client.MoveProgress
	cancel   context.CancelFunc
}

func (m *migrationTask) status() client.MoveProgress {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.progress
}
func (m *migrationTask) stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil || !m.progress.Running {
		return errors.New("没有本机发起的迁移")
	}
	if m.progress.Phase == "switching" {
		return errors.New("正在确认切换结果，完成后可选择迁回原中心")
	}
	m.cancel()
	return nil
}
func (d *Desk) launchMigration(session *desktopSession, c *client.Client, to proto.Relay, setup string) error {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	if session != d.session || session.ctx.Err() != nil {
		return errors.New("本机已锁定")
	}
	m := &d.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.progress.Running {
		return errors.New("本机已有迁移任务")
	}
	ctx, cancel := context.WithCancel(session.ctx)
	m.cancel = cancel
	m.progress = client.MoveProgress{Running: true, Destination: to.Server, Phase: "checking"}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer cancel()
		err := c.Migrate(ctx, to, setup, func(p client.MoveProgress) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if p.Running {
				m.progress = p
			}
		})
		m.mu.Lock()
		m.progress.Running = false
		m.cancel = nil
		if err != nil {
			m.progress.Phase = "failed"
			m.progress.Error = proto.Check(err).Error()
		} else {
			m.progress.Phase = "done"
			m.progress.Bytes = m.progress.Total
		}
		m.mu.Unlock()
		c.Wake()
		c.Notify()
	}()
	return nil
}
func (d *Desk) relayAPI(ctx context.Context, w http.ResponseWriter, r *http.Request, c *client.Client, session *desktopSession) {
	if d.Demo {
		fail(w, 403, errors.New("体验版不能管理中转服务器"))
		return
	}
	method := r.Method + " " + r.URL.Path
	if method == "GET /api/relay/progress" {
		write(w, 200, d.migration.status())
		return
	}
	if method == "GET /api/relay" {
		data := c.Overview(ctx)
		if session.ctx.Err() != nil {
			fail(w, 423, errors.New("本机已锁定"))
			return
		}
		write(w, 200, map[string]any{"server": data, "progress": d.migration.status()})
		return
	}
	var req struct {
		Server, Private, Name, Code, Pass, Ticket, ID string
		Relay                                         proto.Relay
		Confirm                                       bool
	}
	if e := decode(r, &req); e != nil {
		fail(w, 400, e)
		return
	}
	if method == "POST /api/relay/preview" {
		t, e := proto.ParseTicket(req.Ticket, c.Config.Root)
		if e == nil && t.Move.Revision <= c.Revision() {
			e = errors.New("本机已有相同或更新的中转地址")
		}
		result(w, t.Move, e)
		return
	}
	if method != "POST /api/relay/apply" && !c.Config.Member.Owner {
		fail(w, 403, errors.New("只有管理员能操作中转服务器"))
		return
	}
	switch method {
	case "POST /api/relay/check":
		check, e := c.CheckRelay(ctx, req.Server, req.Private)
		result(w, check, e)
	case "POST /api/relay/add":
		p, e := c.CheckRelay(ctx, req.Relay.Server, req.Relay.Private)
		if e == nil && p.Relay != req.Relay {
			e = errors.New("服务器身份与检测时不同，已拒绝保存")
		}
		if e == nil {
			e = c.SaveCandidate(req.Name, p, false)
		}
		result(w, true, e)
	case "POST /api/relay/remove":
		result(w, true, c.SaveCandidate("", client.Probe{Relay: req.Relay}, true))
	case "POST /api/relay/stop":
		result(w, true, d.migration.stop())
	case "POST /api/relay/start", "POST /api/relay/apply", "POST /api/relay/cancel", "POST /api/relay/clear":
		if !req.Confirm {
			fail(w, 400, errors.New("请先核对服务器信息并确认"))
			return
		}
		if !d.gate.TryLock() {
			fail(w, 429, errors.New("请先完成当前身份验证"))
			return
		}
		defer d.gate.Unlock()
		if d.migration.status().Running {
			fail(w, 409, errors.New("本机正在迁移，请先等待或停止原任务"))
			return
		}
		reason := "取消当前迁移并恢复原中转服务器的写入"
		switch method {
		case "POST /api/relay/start", "POST /api/relay/clear":
			if !req.Relay.Valid() {
				fail(w, 400, errors.New("请检测并确认新服务器"))
				return
			}
			reason = "授权将所有设备的中转地址切换到 " + req.Relay.Server
			if method == "POST /api/relay/clear" {
				reason = "确认向 " + req.Relay.Server + " 补发已取消迁移的撤销回执"
			}
		case "POST /api/relay/apply":
			t, e := proto.ParseTicket(req.Ticket, c.Config.Root)
			if e != nil {
				fail(w, 400, e)
				return
			}
			reason = "让本机跟随管理员切换至 " + t.Move.To.Server
		}
		e := c.Reauthenticate(req.Pass, reason)
		req.Pass = ""
		if e != nil {
			fail(w, 403, e)
			return
		}
		if session.ctx.Err() != nil || ctx.Err() != nil {
			fail(w, 423, errors.New("验证已取消"))
			return
		}
		switch method {
		case "POST /api/relay/start":
			e = d.launchMigration(session, c, req.Relay, req.Code)
		case "POST /api/relay/apply":
			e = c.ApplyTicket(ctx, req.Ticket)
		case "POST /api/relay/cancel":
			e = c.CancelFrozen(ctx, req.ID)
		case "POST /api/relay/clear":
			e = c.ClearCanceled(ctx, req.Relay, req.ID)
		}
		result(w, true, e)
	default:
		http.NotFound(w, r)
	}
}
