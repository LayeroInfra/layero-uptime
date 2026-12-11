// Layero Uptime — монитор сайтов: раз в минуту проверяет адреса, пишет
// результаты в Postgres, показывает страницу статуса и шлёт уведомления в
// Telegram, когда сайт падает и поднимается.
//
// Проверки идут в фоне, без посетителей. Поэтому приложению нужен режим
// «Всегда включено»: без него платформа усыпляет простаивающее приложение,
// и проверки встают вместе с ним — на странице статуса это видно как пропуски.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed templates/*.html
var templatesFS embed.FS

type config struct {
	port        string
	databaseURL string
	targets     []string
	interval    time.Duration
	timeout     time.Duration
	tgToken     string
	tgChat      string
	title       string
}

func loadConfig() (config, error) {
	c := config{
		port:        env("PORT", "8080"),
		databaseURL: env("LAYERO_DATABASE_URL", os.Getenv("DATABASE_URL")),
		interval:    durationEnv("CHECK_INTERVAL", time.Minute),
		timeout:     durationEnv("CHECK_TIMEOUT", 10*time.Second),
		tgToken:     os.Getenv("TELEGRAM_BOT_TOKEN"),
		tgChat:      os.Getenv("TELEGRAM_CHAT_ID"),
		title:       env("STATUS_TITLE", "Статус сайтов"),
	}
	for _, t := range strings.Split(os.Getenv("TARGETS"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			c.targets = append(c.targets, t)
		}
	}
	if c.interval < 10*time.Second {
		c.interval = 10 * time.Second
	}
	return c, nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func durationEnv(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if s, err := strconv.Atoi(v); err == nil {
		return time.Duration(s) * time.Second
	}
	return def
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	cfg, err := loadConfig()
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Базы ещё нет — например, первый деплой до подключения базы к проекту.
	// Не падаем: страница говорит, что сделать, а /health отвечает, чтобы
	// деплой прошёл проверку запуска.
	if cfg.databaseURL == "" {
		serveSetup(ctx, cfg)
		return
	}

	pool, err := pgxpool.New(ctx, cfg.databaseURL)
	if err != nil {
		slog.Error("db", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	store := &store{db: pool}
	if err := store.migrate(ctx); err != nil {
		slog.Error("migrate", "err", err)
		os.Exit(1)
	}
	if err := store.seedTargets(ctx, cfg.targets); err != nil {
		slog.Error("seed", "err", err)
		os.Exit(1)
	}

	started := time.Now()
	mon := &monitor{store: store, cfg: cfg, client: &http.Client{Timeout: cfg.timeout}}
	go mon.run(ctx)

	tmpl := template.Must(template.New("").Funcs(template.FuncMap{
		"ago":    ago,
		"pct":    func(f float64) string { return strings.Replace(fmt.Sprintf("%.2f", f), ".", ",", 1) },
		"msk":    func(t time.Time) string { return t.In(msk).Format("02.01 15:04:05") },
		"hhmm":   func(t time.Time) string { return t.In(msk).Format("15:04") },
		"uptime": uptimeText,
	}).ParseFS(templatesFS, "templates/*.html"))

	mux := http.NewServeMux()
	// Для внешних мониторов: процесс жив и база отвечает. Проверка запуска
	// платформы идёт в `GET /` — его отдаёт страница статуса.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		c, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := pool.Ping(c); err != nil {
			http.Error(w, "db: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		page, err := store.status(r.Context(), cfg.interval)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		page.Process = processInfo(started, mon)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(page)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		page, err := store.status(r.Context(), cfg.interval)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		page.Title = cfg.title
		page.Process = processInfo(started, mon)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := tmpl.ExecuteTemplate(w, "index.html", page); err != nil {
			slog.Error("render", "err", err)
		}
	})

	srv := &http.Server{Addr: "0.0.0.0:" + cfg.port, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	slog.Info("listening", "port", cfg.port, "targets", len(cfg.targets), "interval", cfg.interval.String())
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("http", "err", err)
		os.Exit(1)
	}
}

var msk = func() *time.Location {
	if l, err := time.LoadLocation("Europe/Moscow"); err == nil {
		return l
	}
	return time.FixedZone("MSK", 3*3600)
}()

func ago(t time.Time) string {
	if t.IsZero() {
		return "ещё не было"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d с назад", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d мин назад", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d ч назад", int(d.Hours()))
	default:
		return fmt.Sprintf("%d дн. назад", int(d.Hours()/24))
	}
}

func serveSetup(ctx context.Context, cfg config) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok: no database yet") })
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "Layero Uptime запущен, но база не подключена.")
		fmt.Fprintln(w, "Подключите базу к проекту — платформа передаст строку подключения в LAYERO_DATABASE_URL — и задеплойте ещё раз.")
	})
	srv := &http.Server{Addr: "0.0.0.0:" + cfg.port, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	slog.Warn("no LAYERO_DATABASE_URL: serving setup page only", "port", cfg.port)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("http", "err", err)
		os.Exit(1)
	}
}

func uptimeText(sec int) string {
	d := time.Duration(sec) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d с", sec)
	case d < time.Hour:
		return fmt.Sprintf("%d мин", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d ч %d мин", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%d дн. %d ч", int(d.Hours()/24), int(d.Hours())%24)
	}
}

type process struct {
	StartedAt  time.Time `json:"started_at"`
	UptimeSec  int       `json:"uptime_s"`
	LastRound  time.Time `json:"last_round"`
	Rounds     int64     `json:"rounds"`
	IntervalS  int       `json:"interval_s"`
	TelegramOn bool      `json:"telegram"`
}

func processInfo(started time.Time, m *monitor) process {
	last, rounds := m.stats()
	return process{
		StartedAt: started, UptimeSec: int(time.Since(started).Seconds()),
		LastRound: last, Rounds: rounds, IntervalS: int(m.cfg.interval.Seconds()),
		TelegramOn: m.cfg.tgToken != "" && m.cfg.tgChat != "",
	}
}
