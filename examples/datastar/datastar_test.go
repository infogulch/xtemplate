package datastar_test

import (
	"bufio"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/providers/dotbus"
	"github.com/infogulch/xtemplate/providers/dotsql"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func TestDatastarSSEFanOut(t *testing.T) {
	db, err := sql.Open("sqlite3", "file::memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateDir("templates"),
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
		dotbus.WithBus(dotbus.DotBusConfig{Name: "Bus", Buffer: 16}),
	)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("instance: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	srv := httptest.NewServer(inst)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	type streamResult struct {
		resp *http.Response
		err  error
	}
	ch := make(chan streamResult, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/stream", nil)
		if err != nil {
			ch <- streamResult{err: err}
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := srv.Client().Do(req)
		ch <- streamResult{resp: resp, err: err}
	}()

	// /stream flushes headers on its first published event. Post /inc until the
	// subscriber receives an event (avoiding any startup race with Subscribe).
	var resp *http.Response
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for resp == nil {
		select {
		case res := <-ch:
			if res.err != nil {
				t.Fatalf("GET /stream: %v", res.err)
			}
			resp = res.resp
		case <-ticker.C:
			r, err := srv.Client().Post(srv.URL+"/inc", "", nil)
			if err != nil {
				t.Fatalf("POST /inc: %v", err)
			}
			_ = r.Body.Close()
		case <-ctx.Done():
			t.Fatal("timed out waiting for SSE /stream event")
		}
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /stream status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	sc := bufio.NewScanner(resp.Body)
	var gotEvent, gotPatch bool
	for sc.Scan() {
		line := sc.Text()
		if line == "event: datastar-patch-elements" {
			gotEvent = true
		}
		if strings.HasPrefix(line, "data: elements <div id=\"counter\">Count: <strong id=\"count\">") {
			gotPatch = true
		}
		if gotEvent && gotPatch {
			break
		}
	}
	if !gotEvent || !gotPatch {
		t.Fatalf("expected datastar-patch-elements SSE frame (gotEvent=%v gotPatch=%v err=%v)", gotEvent, gotPatch, sc.Err())
	}
}
