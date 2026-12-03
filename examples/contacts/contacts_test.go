package contacts_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/providers/dotsql"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func newTestInstance(t *testing.T) *xtemplate.Instance {
	t.Helper()

	db, err := sql.Open("sqlite3", "file::memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// Keep a single connection so every query shares the same in-memory DB.
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	cfg, err := xtemplate.New().Options(
		xtemplate.WithTemplateDir("templates"),
		dotsql.WithSQL(dotsql.DotSQLConfig{Name: "DB", DB: db}),
	)
	if err != nil {
		t.Fatalf("config options: %v", err)
	}
	if err := cfg.Check(); err != nil {
		t.Fatalf("static check: %v", err)
	}

	inst, err := cfg.Instance()
	if err != nil {
		t.Fatalf("build instance: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func TestContactsCRUD(t *testing.T) {
	inst := newTestInstance(t)

	// Empty state
	w := httptest.NewRecorder()
	inst.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No contacts yet.") {
		t.Fatalf("GET /: status=%d body=%q", w.Code, w.Body.String())
	}

	// Create a contact
	form := url.Values{"name": {"Ada Lovelace"}, "phone": {"555-0100"}}
	req := httptest.NewRequest(http.MethodPost, "/contacts", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	inst.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("POST /contacts: status=%d location=%q", w.Code, w.Header().Get("Location"))
	}

	// Verify contact appears on index
	w = httptest.NewRecorder()
	inst.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Ada Lovelace") {
		t.Fatalf("GET / after create: status=%d body=%q", w.Code, w.Body.String())
	}

	// Delete contact (id=1 in fresh DB)
	w = httptest.NewRecorder()
	inst.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/contacts/1/delete", nil))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("POST /contacts/1/delete: status=%d", w.Code)
	}

	// Verify contact is gone
	w = httptest.NewRecorder()
	inst.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Ada Lovelace") {
		t.Fatalf("GET / after delete: status=%d body=%q", w.Code, w.Body.String())
	}
}
