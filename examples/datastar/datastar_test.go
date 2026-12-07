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
	"github.com/infogulch/xtemplate/plugins/dotbus"
	"github.com/infogulch/xtemplate/plugins/dotsql"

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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /stream: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /stream status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	// Post /inc until the subscriber receives an event (avoiding any startup race with Subscribe).
	stopPosts := make(chan struct{})
	defer close(stopPosts)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPosts:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if r, err := srv.Client().Post(srv.URL+"/inc", "", nil); err == nil {
					_ = r.Body.Close()
				}
			}
		}
	}()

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
