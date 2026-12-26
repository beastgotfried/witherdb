package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/cleanup"
	"github.com/beastgotfried/witherdb/internal/codeindex"
	"github.com/beastgotfried/witherdb/internal/hooks"
	"github.com/beastgotfried/witherdb/internal/httpapi"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func attach(parent context.Context, api *httpapi.API, raw, dir string) func() {
	db, err := postgres.Pool(raw)
	if err != nil {
		return func() {}
	}
	service := app.New(db)
	ctx, stop := context.WithCancel(parent)
	pending := make(chan app.Project, 256)
	api.Enable(service, func(p app.Project) {
		select {
		case pending <- p:
		default:
		}
	})
	replayed := make(chan struct{})
	go func() {
		defer close(replayed)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			job, cancel := context.WithTimeout(ctx, time.Second)
			n, err := service.DrainPi(job, dir)
			cancel()
			api.ReplayStats(n, err)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		due := make(map[string]app.Project)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		maintenance := time.NewTicker(time.Hour)
		defer maintenance.Stop()
		watch := time.NewTicker(time.Minute)
		defer watch.Stop()
		partition := func() {
			job, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			_, _ = db.ExecContext(job, `SELECT wither_partitions((now() AT TIME ZONE 'UTC')::date)`)
		}
		partition()
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-pending:
				if len(due) < 256 {
					due[p.Root] = p
				}
			case <-tick.C:
				for root, p := range due {
					delete(due, root)
					job, cancel := context.WithTimeout(ctx, 90*time.Second)
					_, err := codeindex.Sync(job, db, p.ID, p.Root)
					cancel()
					if errors.Is(err, codeindex.ErrChanged) {
						due[root] = p
					}
					break
				}
			case <-watch.C:
				job, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = service.ExpireRuns(job)
				for root, id := range api.ActiveWorktrees() {
					if len(due) >= 256 || job.Err() != nil {
						break
					}
					local, err := app.Locate(job, root, "")
					if err == nil && local.ID == id && local.Root == root {
						due[root] = local
					}
				}
				cancel()
			case <-maintenance.C:
				partition()
				days, err := strconv.Atoi(os.Getenv("WITHERDB_RETENTION_DAYS"))
				if err == nil && days >= 1 && days <= 3650 && db.Stats().InUse < 5 {
					_, _ = cleanup.Run(ctx, db, time.Now().UTC().AddDate(0, 0, -days), 250, true)
				}
			}
		}
	}()
	return func() { stop(); <-done; <-replayed; _ = db.Close() }
}

func Send(ctx context.Context, dir string, input app.AgentEvent) (hooks.Response, error) {
	body, err := json.Marshal(input)
	if err != nil || len(body) > 1<<20 {
		return app.Unavailable(), errors.New("invalid event")
	}
	data, err := request(ctx, dir, http.MethodPost, "/v1/agent", body)
	if err != nil {
		return app.Unavailable(), err
	}
	d, err := hooks.ParseResponse(data)
	if err != nil {
		return app.Unavailable(), err
	}
	return d, nil
}

func Stats(ctx context.Context, dir string) (httpapi.Stats, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var stats httpapi.Stats
	data, err := request(ctx, dir, http.MethodGet, "/_witherd/stats", nil)
	if err != nil {
		return stats, err
	}
	err = json.Unmarshal(data, &stats)
	return stats, err
}

func request(ctx context.Context, dir, method, path string, body []byte) ([]byte, error) {
	if err := prepareDir(dir); err != nil {
		return nil, err
	}
	record, err := readInstance(dir)
	if err != nil {
		return nil, err
	}
	lock, free, err := ownerLock(dir)
	if err != nil {
		return nil, err
	}
	if free {
		lock.Close()
		return nil, ErrNotRunning
	}
	if err := control(ctx, record, http.MethodGet, "/_witherd/status"); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+record.Address+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+record.Secret)
	req.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16385))
	if err != nil || res.StatusCode != http.StatusOK || res.Header.Get("Witherd-Instance") != record.marker() {
		return nil, ErrNotRunning
	}

	if len(data) > 16384 {
		return nil, errors.New("oversized response")
	}
	return data, nil
}
