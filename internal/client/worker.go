package client

import (
	"bufio"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"senddock/internal/proto"
	"strings"
	"sync"
	"time"
)

// SSE carries only invalidations. The periodic poll heals missed notifications
// and keeps headless clients usable behind proxies that buffer event streams.
func (c *Client) events(ctx context.Context) {
	for ctx.Err() == nil {
		stream, cancel := context.WithTimeout(ctx, 4*time.Minute)
		res, err := c.do(stream, "GET", "/v1/events", nil, nil)
		if err == nil {
			scan := bufio.NewScanner(res.Body)
			for scan.Scan() {
				if strings.HasPrefix(scan.Text(), "data:") {
					c.signal()
				}
			}
			res.Body.Close()
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// Worker runs one sender and one receiver independently. A large transfer
// never blocks presence heartbeats, the other direction, or the local UI.
func (c *Client) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); c.events(ctx) }()
	go func() { defer wg.Done(); c.uploadLoop(ctx) }()
	work := make(chan []proto.Job)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case jobs := <-work:
				for _, j := range jobs {
					if ctx.Err() != nil || c.Paused() {
						break
					}
					if e := c.Receive(ctx, j); e != nil && !errors.Is(e, errPaused) && ctx.Err() == nil {
						log.Printf("接收 %s: %v", j.ID, proto.Check(e))
					}
				}
			}
		}
	}()
	defer wg.Wait()
	var lastClean int64
	for ctx.Err() == nil {
		jobs, e := c.Heartbeat(ctx)
		c.status(e)
		if e == nil {
			if len(jobs) > 0 {
				select {
				case work <- jobs:
				default:
				}
			}
			if proto.Now()-lastClean > 300000 {
				c.cleanParts(ctx)
				lastClean = proto.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2500 * time.Millisecond):
		}
	}
}
func (c *Client) cleanParts(ctx context.Context) {
	if items, err := os.ReadDir(filepath.Join(c.Dir, "invitations")); err == nil {
		for _, item := range items {
			if !proto.ValidHash(item.Name()) || !item.Type().IsRegular() {
				continue
			}
			if st, err := item.Info(); err == nil && time.Since(st.ModTime()) > 20*time.Minute {
				_ = os.Remove(filepath.Join(c.Dir, "invitations", item.Name()))
			}
		}
	}
	if !c.receiveMu.TryLock() {
		return
	}
	defer c.receiveMu.Unlock()
	dir := filepath.Join(c.Dir, "parts")
	files, e := os.ReadDir(dir)
	if e != nil {
		return
	}
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".part")
		if !ok || !proto.ValidID(id) {
			continue
		}
		var j proto.Job
		err := c.JSON(ctx, "GET", "/v1/jobs/"+id, nil, &j)
		d := j.Delivery(c.Config.ID)
		if Status(err) == 404 || err == nil && (!j.Active() || d == nil || d.State == proto.Saved || d.State == proto.Canceled) {
			_ = os.Remove(c.part(id))
		}
	}
}
func (c *Client) uploadLoop(ctx context.Context) {
	backoff := map[string]time.Time{}
	for ctx.Err() == nil {
		items, e := c.Pending()
		if e != nil {
			log.Printf("发件箱: %v", e)
		}
		for _, p := range items {
			if ctx.Err() != nil {
				return
			}
			if time.Now().Before(backoff[p.ID]) {
				continue
			}
			_, e := c.Upload(ctx, p)
			if e != nil && ctx.Err() == nil {
				log.Printf("发送 %s: %v", p.ID, proto.Check(e))
				delay := 10 * time.Second
				if Status(e) == 507 || Status(e) == 413 || Status(e) == 400 || Status(e) == 401 {
					delay = time.Minute
				}
				backoff[p.ID] = time.Now().Add(delay)
			} else {
				delete(backoff, p.ID)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			clear(backoff)
		case <-time.After(1500 * time.Millisecond):
		}
	}
}
