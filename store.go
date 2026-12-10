package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type store struct{ db *pgxpool.Pool }

const schema = `
CREATE TABLE IF NOT EXISTS uptime_targets (
    id         bigserial PRIMARY KEY,
    url        text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS uptime_checks (
    id         bigserial PRIMARY KEY,
    target_id  bigint NOT NULL REFERENCES uptime_targets(id) ON DELETE CASCADE,
    checked_at timestamptz NOT NULL DEFAULT now(),
    ok         boolean NOT NULL,
    status     int,
    ms         int,
    error      text
);
CREATE INDEX IF NOT EXISTS uptime_checks_target_time ON uptime_checks (target_id, checked_at DESC);
-- Таблицы монитора читает только сервер. Если к базе включён Data API,
-- роли браузера (anon, authenticated) их не видят.
REVOKE ALL ON uptime_targets, uptime_checks FROM PUBLIC;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'anon') THEN
        EXECUTE 'REVOKE ALL ON uptime_targets, uptime_checks FROM anon';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'authenticated') THEN
        EXECUTE 'REVOKE ALL ON uptime_targets, uptime_checks FROM authenticated';
    END IF;
END $$;
`

func (s *store) migrate(ctx context.Context) error {
	_, err := s.db.Exec(ctx, schema)
	return err
}

// seedTargets добавляет адреса из TARGETS. Убрать адрес — удалить строку из
// uptime_targets (или убрать из TARGETS и перезапустить: лишние удаляются).
func (s *store) seedTargets(ctx context.Context, urls []string) error {
	if len(urls) == 0 {
		return nil
	}
	for _, u := range urls {
		if _, err := s.db.Exec(ctx, `INSERT INTO uptime_targets (url) VALUES ($1) ON CONFLICT (url) DO NOTHING`, u); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(ctx, `DELETE FROM uptime_targets WHERE NOT (url = ANY($1))`, urls)
	return err
}

type target struct {
	ID  int64
	URL string
}

func (s *store) targets(ctx context.Context) ([]target, error) {
	rows, err := s.db.Query(ctx, `SELECT id, url FROM uptime_targets ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.ID, &t.URL); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type result struct {
	TargetID int64
	OK       bool
	Status   int
	Ms       int
	Error    string
}

func (s *store) save(ctx context.Context, r result) error {
	var status, ms any
	if r.Status > 0 {
		status = r.Status
	}
	if r.Ms > 0 {
		ms = r.Ms
	}
	var errText any
	if r.Error != "" {
		errText = r.Error
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO uptime_checks (target_id, ok, status, ms, error) VALUES ($1, $2, $3, $4, $5)`,
		r.TargetID, r.OK, status, ms, errText)
	return err
}

// lastOK — было ли предыдущее состояние «работает» (для уведомлений о смене).
func (s *store) lastOK(ctx context.Context, targetID int64) (ok bool, found bool, err error) {
	err = s.db.QueryRow(ctx,
		`SELECT ok FROM uptime_checks WHERE target_id = $1 ORDER BY checked_at DESC LIMIT 1`, targetID).Scan(&ok)
	if err != nil {
		if err.Error() == "no rows in result set" {
			return false, false, nil
		}
		return false, false, err
	}
	return ok, true, nil
}

func (s *store) prune(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM uptime_checks WHERE checked_at < now() - interval '7 days'`)
	return err
}

// Минута шкалы: проверка была и прошла, была и упала или её не было вовсе.
type slot struct {
	At    time.Time `json:"at"`
	State string    `json:"state"` // up | down | gap | none
}

type targetStatus struct {
	URL       string    `json:"url"`
	Up        bool      `json:"up"`
	LastAt    time.Time `json:"last_check"`
	LastMs    int       `json:"last_ms"`
	LastError string    `json:"last_error,omitempty"`
	Uptime24h float64   `json:"uptime_24h"`
	Checks24h int       `json:"checks_24h"`
	Timeline  []slot    `json:"timeline"`
}

type statusPage struct {
	Title    string         `json:"-"`
	Targets  []targetStatus `json:"targets"`
	Gaps60   int            `json:"gaps_last_60_min"`
	Process  process        `json:"process"`
	Interval int            `json:"-"`
}

const timelineMinutes = 60

func (s *store) status(ctx context.Context, interval time.Duration) (statusPage, error) {
	page := statusPage{Interval: int(interval.Seconds())}
	ts, err := s.targets(ctx)
	if err != nil {
		return page, err
	}
	now := time.Now().Truncate(time.Minute)
	for _, t := range ts {
		st := targetStatus{URL: t.URL}
		var lastErr *string
		var lastMs *int
		err := s.db.QueryRow(ctx, `
			SELECT ok, checked_at, ms, error FROM uptime_checks
			 WHERE target_id = $1 ORDER BY checked_at DESC LIMIT 1`, t.ID).Scan(&st.Up, &st.LastAt, &lastMs, &lastErr)
		if err != nil && err.Error() != "no rows in result set" {
			return page, err
		}
		if lastMs != nil {
			st.LastMs = *lastMs
		}
		if lastErr != nil {
			st.LastError = *lastErr
		}
		var okCount int
		if err := s.db.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE ok) FROM uptime_checks
			 WHERE target_id = $1 AND checked_at > now() - interval '24 hours'`, t.ID).Scan(&st.Checks24h, &okCount); err != nil {
			return page, err
		}
		if st.Checks24h > 0 {
			st.Uptime24h = float64(okCount) * 100 / float64(st.Checks24h)
		}
		// Шкала за последний час: минута без проверки — пропуск. Пропуски и
		// есть то, что видно без режима «Всегда включено».
		rows, err := s.db.Query(ctx, `
			SELECT date_trunc('minute', checked_at) AS m, bool_and(ok)
			  FROM uptime_checks
			 WHERE target_id = $1 AND checked_at >= $2
			 GROUP BY 1`, t.ID, now.Add(-timelineMinutes*time.Minute))
		if err != nil {
			return page, err
		}
		var first *time.Time
		if err := s.db.QueryRow(ctx, `SELECT min(checked_at) FROM uptime_checks WHERE target_id = $1`, t.ID).Scan(&first); err != nil {
			return page, err
		}
		byMinute := map[int64]bool{}
		for rows.Next() {
			var m time.Time
			var ok bool
			if err := rows.Scan(&m, &ok); err != nil {
				rows.Close()
				return page, err
			}
			byMinute[m.Unix()] = ok
		}
		rows.Close()
		step := interval.Truncate(time.Minute)
		if step < time.Minute {
			step = time.Minute
		}
		for i := timelineMinutes - 1; i >= 0; i-- {
			m := now.Add(-time.Duration(i) * time.Minute)
			sl := slot{At: m, State: "gap"}
			if first == nil || m.Add(time.Minute).Before(*first) {
				sl.State = "none" // проверок ещё не было вовсе: не пропуск
			} else if ok, seen := byMinute[m.Unix()]; seen {
				sl.State = map[bool]string{true: "up", false: "down"}[ok]
			} else if step > time.Minute && m.Unix()%int64(step.Seconds()) != 0 {
				continue // при редких проверках не считать пропуском минуты между ними
			}
			st.Timeline = append(st.Timeline, sl)
		}
		page.Targets = append(page.Targets, st)
	}
	if len(page.Targets) > 0 {
		for _, sl := range page.Targets[0].Timeline {
			if sl.State == "gap" && sl.At.Before(now) {
				page.Gaps60++
			}
		}
	}
	return page, nil
}
