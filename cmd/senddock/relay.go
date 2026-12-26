package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"senddock/internal/client"
	"senddock/internal/proto"
)

func manageRelay(ctx context.Context, c *client.Client, command, addr, private, fp, id string, asJSON bool) error {
	switch command {
	case "relay":
		s := c.Overview(ctx)
		// Only the explicit relay-ticket command prints a transferable code.
		s.Ticket = ""
		if asJSON {
			return json.NewEncoder(os.Stdout).Encode(s)
		}
		fmt.Println("当前中转", s.Address.Server)
		if s.Address.Private != "" {
			fmt.Println("私网入口", s.Address.Private)
		}
		if s.Error != "" {
			return errors.New(s.Error)
		}
		if s.Live != nil {
			fmt.Printf("服务器指纹 %s · %d ms · v%s\n", s.Live.Fingerprint, s.Live.Latency, s.Live.Version)
		}
		if i := s.Info; i != nil {
			fmt.Printf("中转版本 %d · 已连接新地址的设备 %d/%d · 待收任务 %d · 已用 %d/%d B\n", i.Revision, i.Updated, i.Devices, i.Active, i.Used, i.Quota)
			if i.Frozen != nil {
				fmt.Println("已暂停写入，迁移批次", i.Frozen.ID)
			}
			if i.Forward != nil {
				fmt.Println("新地址", i.Forward.Move.To.Server)
			}
		}
		if s.Info != nil && len(s.Info.Awaiting) > 0 && s.Info.Forward == nil {
			fmt.Println("尚未确认", strings.Join(s.Info.Awaiting, "、"))
		}
		if s.Previous != nil {
			fmt.Println("上一地址", s.Previous.Server, "·", proto.NodePrint(s.Previous.Key))
		}
		return nil
	case "relay-apply":
		code, e := secret("粘贴管理员的签名迁移凭证")
		if e != nil {
			return e
		}
		if e = c.ApplyTicket(ctx, code); e != nil {
			return e
		}
		fmt.Println("已核验并切换到", c.Route().Server)
		return nil
	case "relay-ticket":
		if !c.Config.Member.Owner {
			return errors.New("仅管理员可导出迁移凭证")
		}
		s := c.Overview(ctx)
		if s.Ticket == "" {
			return errors.New("尚无可导出的迁移凭证")
		}
		fmt.Println(s.Ticket)
		return nil
	case "relay-cancel":
		if !proto.ValidID(id) {
			return errors.New("请提供 relay 显示的完整迁移批次 ID")
		}
		if e := c.CancelFrozen(ctx, id); e != nil {
			return e
		}
		fmt.Println("原中转已恢复写入")
		return nil
	}
	if !c.Config.Member.Owner {
		return errors.New("仅管理员可以管理中转地址")
	}
	var previous *proto.Relay
	if command == "relay-back" {
		previous = c.Overview(ctx).Previous
		if previous == nil {
			return errors.New("尚无可迁回的原中转")
		}
		addr, private = previous.Server, previous.Private
	}
	p, e := c.CheckRelay(ctx, addr, private)
	if e != nil {
		return e
	}
	if command == "relay-check" {
		if asJSON {
			return json.NewEncoder(os.Stdout).Encode(p)
		}
		fmt.Printf("服务器 %s · v%s · %d ms\n目标状态 %s · 服务器指纹 %s\n", p.Relay.Server, p.Version, p.Latency, p.Kind, p.Fingerprint)
		return nil
	}
	normalize := func(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), "")) }
	if normalize(p.Fingerprint) != normalize(fp) || previous != nil && p.Relay != *previous {
		return errors.New("请先用 relay-check 检测新地址，并在 --fingerprint 中填写核对过的完整指纹")
	}
	if command == "relay-clear" {
		if e := c.ClearCanceled(ctx, p.Relay, p.Pending); e != nil {
			return e
		}
		fmt.Println("已确认原中心撤销记录，目标暂存已清理")
		return nil
	}
	var code string
	if p.Kind == "empty" {
		code, e = secret("输入目标服务器的 20 位初始化码")
		if e != nil {
			return e
		}
	}
	fmt.Fprintln(os.Stderr, "即将切换到", p.Relay.Server)
	var prior string
	e = c.Migrate(ctx, p.Relay, code, func(p client.MoveProgress) {
		if p.Phase != prior {
			prior = p.Phase
			fmt.Fprintln(os.Stderr, map[string]string{"checking": "核对服务器", "freezing": "暂停写入", "claiming": "验证目标", "copying": "复制清单和密文", "verifying": "核验数据", "switching": "确认切换", "done": "已切换", "failed": "迁移未完成"}[p.Phase])
		}
	})
	if e == nil {
		fmt.Println("当前中转", c.Route().Server)
	}
	return e
}
