package ssechat_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/providers/dotbus"
)

func TestSSEChatFanOut(t *testing.T) {
	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateDir("templates"),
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	sc := bufio.NewScanner(resp.Body)
	waitLine := func(want string) {
		t.Helper()
		for sc.Scan() {
			if sc.Text() == want {
				return
			}
		}
		t.Fatalf("stream ended before %q (err=%v)", want, sc.Err())
	}

	// Wait for initial connected event so the bus subscription is live.
	waitLine("data: connected")

	// Publish a message and assert it arrives on the live SSE stream.
	form := url.Values{"msg": {"hello-sse"}}
	postResp, err := srv.Client().PostForm(srv.URL+"/messages", form)
	if err != nil {
		t.Fatalf("POST /messages: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /messages status = %d, want 200", postResp.StatusCode)
	}

	waitLine("data: hello-sse")
}
