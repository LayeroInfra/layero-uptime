package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type monitor struct {
	store  *store
	cfg    config
	client *http.Client

	mu        sync.Mutex
	lastRound time.Time
	rounds    int64
}

func (m *monitor) stats() (time.Time, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastRound, m.rounds
}

// run проверяет все адреса раз в interval. Без посетителей этот цикл
// работает, только пока платформа не усыпила приложение.
func (m *monitor) run(ctx context.Context) {
	m.round(ctx)
	ticker := time.NewTicker(m.cfg.interval)
	defer ticker.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.round(ctx)
		case <-prune.C:
			if err := m.store.prune(ctx); err != nil {
				slog.Warn("prune", "err", err)
			}
		}
	}
}

func (m *monitor) round(ctx context.Context) {
	targets, err := m.store.targets(ctx)
	if err != nil {
		slog.Error("targets", "err", err)
		return
	}
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(t target) {
			defer wg.Done()
			m.checkOne(ctx, t)
		}(t)
	}
	wg.Wait()
	m.mu.Lock()
	m.lastRound = time.Now()
	m.rounds++
	m.mu.Unlock()
	slog.Info("round", "targets", len(targets))
}

func (m *monitor) checkOne(ctx context.Context, t target) {
	res := m.probe(ctx, t)
	prevOK, seen, err := m.store.lastOK(ctx, t.ID)
	if err != nil {
		slog.Warn("last state", "url", t.URL, "err", err)
	}
	if err := m.store.save(ctx, res); err != nil {
		slog.Error("save", "url", t.URL, "err", err)
		return
	}
	if seen && prevOK != res.OK {
		m.notify(ctx, t, res)
	}
}

func (m *monitor) probe(ctx context.Context, t target) result {
	res := result{TargetID: t.ID}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.URL, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", "layero-uptime/1.0 (+https://github.com/LayeroInfra/layero-uptime)")
	start := time.Now()
	resp, err := m.client.Do(req)
	res.Ms = int(time.Since(start).Milliseconds())
	if err != nil {
		res.Error = shortError(err)
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	res.Status = resp.StatusCode
	res.OK = resp.StatusCode < 500
	if !res.OK {
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return res
}

func shortError(err error) string {
	s := err.Error()
	if ue, ok := err.(*url.Error); ok {
		s = ue.Err.Error()
		if ue.Timeout() {
			s = "нет ответа за отведённое время"
		}
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// notify — сообщение в Telegram при смене состояния. Без токена — только лог.
func (m *monitor) notify(ctx context.Context, t target, r result) {
	text := "✅ " + t.URL + " снова работает"
	if !r.OK {
		text = "🔴 " + t.URL + " не отвечает: " + r.Error
	}
	slog.Info("state changed", "url", t.URL, "ok", r.OK)
	if m.cfg.tgToken == "" || m.cfg.tgChat == "" {
		return
	}
	form := url.Values{"chat_id": {m.cfg.tgChat}, "text": {text}, "disable_web_page_preview": {"true"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.telegram.org/bot"+m.cfg.tgToken+"/sendMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.client.Do(req)
	if err != nil {
		slog.Warn("telegram", "err", shortError(err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		slog.Warn("telegram", "status", resp.StatusCode)
	}
}
