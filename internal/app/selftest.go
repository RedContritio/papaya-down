package app

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/search"
	"github.com/redcontritio/papaya-down/internal/strategy"
)

const selftestTimeLayout = "2006-01-02 15:04:05"

// SelftestStatus 返回最近一次站点自检结果快照（含运行状态）。
func (a *App) SelftestStatus() map[string]any {
	a.selfMu.Lock()
	data := copyMap(a.selfData)
	running := a.selfRunning
	a.selfMu.Unlock()
	if data == nil {
		data = map[string]any{"sites": map[string]any{}, "failing": []string{}}
	}
	data["running"] = running
	return data
}

// TriggerSelftest 异步触发一次站点自检；若已在运行或服务正在退出则返回 started=false。
func (a *App) TriggerSelftest() map[string]any {
	a.bgMu.Lock()
	if a.bgClosing {
		a.bgMu.Unlock()
		return map[string]any{"started": false, "reason": "shutting down"}
	}
	ctx := a.bgCtx
	if ctx == nil {
		ctx = context.Background()
	}
	a.selfMu.Lock()
	if a.selfRunning {
		a.selfMu.Unlock()
		a.bgMu.Unlock()
		return map[string]any{"started": false, "reason": "already running"}
	}
	a.selfRunning = true
	a.selfMu.Unlock()
	a.bgWG.Add(1)
	a.bgMu.Unlock()

	go func() {
		defer a.bgWG.Done()
		a.runSelftest(ctx)
	}()
	return map[string]any{"started": true}
}

func (a *App) selftestLoop(ctx context.Context) {
	// 启动稍后检查一次是否需要补跑；之后每分钟检查一次是否到达 selftest_minutes 周期。
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			a.maybeRunScheduledSelftest(ctx)
			timer.Reset(time.Minute)
		}
	}
}

func (a *App) maybeRunScheduledSelftest(ctx context.Context) {
	cfg := a.configSnapshot()
	if cfg.SelftestMinutes <= 0 {
		return
	}
	if len(a.enabledSites()) == 0 {
		return
	}
	interval := time.Duration(cfg.SelftestMinutes) * time.Minute

	a.selfMu.Lock()
	if a.selfRunning {
		a.selfMu.Unlock()
		return
	}
	last := parseSelftestTime(a.selfData)
	if !last.IsZero() && time.Since(last) < interval {
		a.selfMu.Unlock()
		return
	}
	a.selfRunning = true
	a.selfMu.Unlock()

	a.runSelftest(ctx)
}

func (a *App) runSelftest(ctx context.Context) {
	defer func() {
		a.selfMu.Lock()
		a.selfRunning = false
		a.selfMu.Unlock()
	}()
	result := map[string]any{
		"checked_at": time.Now().Format(selftestTimeLayout),
		"sites":      map[string]any{},
		"failing":    []string{},
	}
	sites := map[string]any{}
	failing := []string{}
	builder := strategy.Builder{Fetch: a.opts.Client, Cat: a.catalog()}
	for _, site := range a.enabledSites() {
		if ctx.Err() != nil {
			return
		}
		spec := site.Selftest
		if spec.Query == "" || site.Search.Strategy == profile.SearchNone {
			continue
		}
		start := time.Now()
		rec := map[string]any{"site": site.ID, "name": site.Name, "query": spec.Query, "ok": false}
		p, err := builder.SearchProvider(site)
		if err != nil {
			rec["error"] = err.Error()
		} else {
			sCtx, cancel := context.WithTimeout(publicCtx(ctx), 30*time.Second)
			hits, err := p.Search(sCtx, search.Query{Text: spec.Query})
			cancel()
			rec["hits"] = len(hits)
			rec["seconds"] = time.Since(start).Seconds()
			if err != nil {
				rec["error"] = err.Error()
			} else {
				ok := len(hits) > 0
				if spec.Expect != "" {
					ok = false
					for _, h := range hits {
						if strings.Contains(h.Slug, spec.Expect) || strings.Contains(h.URL, spec.Expect) {
							ok = true
							break
						}
					}
				}
				rec["ok"] = ok
				if !ok {
					rec["error"] = "没有命中期望结果"
				}
			}
		}
		if ok, _ := rec["ok"].(bool); !ok {
			failing = append(failing, site.ID)
		}
		sites[site.ID] = rec
	}
	result["sites"] = sites
	result["failing"] = failing

	if ctx.Err() != nil {
		return
	}
	a.saveSelftest(result)
	a.selfMu.Lock()
	a.selfData = result
	a.selfMu.Unlock()
}

func (a *App) loadSelftest() {
	if a.selfPath == "" {
		return
	}
	b, err := os.ReadFile(a.selfPath)
	if err != nil {
		return
	}
	var data map[string]any
	if err := json.Unmarshal(b, &data); err != nil {
		return
	}
	delete(data, "running")
	a.selfMu.Lock()
	a.selfData = data
	a.selfMu.Unlock()
}

func (a *App) saveSelftest(data map[string]any) {
	if a.selfPath == "" {
		return
	}
	b, err := json.MarshalIndent(data, "", " ")
	if err != nil {
		return
	}
	if dir := filepath.Dir(a.selfPath); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := a.selfPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("写入 selftest.json 失败: %v", err)
		return
	}
	if err := os.Rename(tmp, a.selfPath); err != nil {
		log.Printf("替换 selftest.json 失败: %v", err)
	}
}

func parseSelftestTime(data map[string]any) time.Time {
	if data == nil {
		return time.Time{}
	}
	raw, _ := data["checked_at"].(string)
	if raw == "" {
		return time.Time{}
	}
	t, err := time.ParseInLocation(selftestTimeLayout, raw, time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}

func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}
