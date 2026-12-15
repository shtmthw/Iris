package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/shtmthw/Iris/iris/internal/request"
)

// Hourly runs the retention rules and the hourly jobs added with AddHourly
// (HOSTING.md 2.5). Janitors calls it on its hourly ticker.
func (p *Pipeline) Hourly(ctx context.Context) {
	now := p.now()
	p.Retain(now)
	for _, f := range p.hourly {
		if ctx.Err() != nil {
			return
		}
		f(ctx, now)
	}
}

// RetainReport counts what one retention pass deleted.
type RetainReport struct {
	SourceVideos int // InputRoot/<request>/ folders removed
	Requests     int // whole requests removed
}

// Retain applies retention.requests and retention.source_videos at now. A
// request counts from the time its status last changed once it reached a
// terminal state; a request that is queued or running is never touched.
// With both rules at 0 (every local install) it does nothing.
func (p *Pipeline) Retain(now time.Time) RetainReport {
	var rep RetainReport
	cfg := p.d.Cfg
	reqAge, vidAge := time.Duration(cfg.Retention.Requests), time.Duration(cfg.Retention.SourceVideos)
	if reqAge <= 0 && vidAge <= 0 {
		return rep
	}
	entries, err := os.ReadDir(cfg.OutputRoot)
	if err != nil {
		return rep
	}
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !request.ValidID(id) || p.Running(id) {
			continue
		}
		st, err := request.LoadStatus(filepath.Join(cfg.OutputRoot, id))
		if err != nil || !st.State.Terminal() || st.UpdatedAt.IsZero() {
			continue
		}
		age := now.Sub(st.UpdatedAt)
		if reqAge > 0 && age >= reqAge {
			if err := p.Delete(id); err != nil {
				p.log.Error("retention: request delete failed", "request", id, "err", err)
				continue
			}
			p.log.Info("retention: request deleted", "request", id, "finished", st.UpdatedAt)
			rep.Requests++
			continue
		}
		if vidAge > 0 && age >= vidAge {
			removed, err := p.removeSourceVideos(id)
			if err != nil {
				p.log.Error("retention: source video delete failed", "request", id, "err", err)
				continue
			}
			if removed {
				p.log.Info("retention: source videos deleted", "request", id, "finished", st.UpdatedAt)
				rep.SourceVideos++
			}
		}
	}
	return rep
}

// removeSourceVideos deletes InputRoot/<id>/ through os.Root and drops the
// request's registered assets. It reports whether there was a folder.
func (p *Pipeline) removeSourceVideos(id string) (bool, error) {
	root, err := os.OpenRoot(p.d.Cfg.InputRoot)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if _, err := root.Stat(id); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := root.RemoveAll(id); err != nil {
		return false, err
	}
	p.d.Assets.DropRequest(id)
	return true, nil
}
