package xtemplate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestValidateProviderFieldName(t *testing.T) {
	cases := []struct {
		name    string
		wantErr bool
	}{
		{"Bus", false},
		{"DB", false},
		{"X1", false},
		{"", true},
		{"db", true},       // not exported
		{"1Bus", true},     // not an identifier
		{"Bus-Name", true}, // invalid character
		{"bus", true},
	}
	for _, tc := range cases {
		err := validateProviderFieldName(tc.name)
		if tc.wantErr && err == nil {
			t.Errorf("validateProviderFieldName(%q) = nil, want error", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("validateProviderFieldName(%q) = %v, want nil", tc.name, err)
		}
	}
}

func TestMakeDot_RejectsInvalidFieldNames(t *testing.T) {
	for _, name := range []string{"", "db", "1x"} {
		_, err := makeDot([]DotProvider{&testProvider{Name: name, Val: "x"}})
		if err == nil {
			t.Errorf("makeDot with FieldName %q: want error, got nil", name)
		}
	}
}

func TestInstance_RejectsInvalidProviderFieldName(t *testing.T) {
	cfg, err := New().Options(
		WithTemplateFS(newMemFS(t, map[string]string{"index.html": "ok"})),
		WithProvider(func() Provider { return &testProvider{Name: "db", Val: "x"} }),
	)
	if err != nil {
		t.Fatalf("Options: %v", err)
	}
	_, err = cfg.Instance()
	if err == nil {
		t.Fatal("Instance with lowercase field name: want error, got nil")
	}
	if !strings.Contains(err.Error(), "exported") && !strings.Contains(err.Error(), "db") {
		t.Errorf("error = %v, want mention of exported/db", err)
	}
}

func TestMakeDotHappyPath(t *testing.T) {
	// Reuse testProvider from providers_test.go (same package).
	provider := &testProvider{Name: "Test", Val: "hi"}
	d, err := makeDot([]DotProvider{provider})
	if err != nil {
		t.Fatalf("unexpected error from makeDot: %v", err)
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)

	val, err := d.value(w, r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if val == nil {
		t.Fatal("expected a non-nil *reflect.Value")
	}
	if val.Kind() != reflect.Struct {
		t.Fatalf("kind = %v, want struct", val.Kind())
	}
	if val.NumField() != 1 {
		t.Fatalf("NumField = %d, want 1", val.NumField())
	}

	field := val.Type().Field(0)
	if field.Name != "Test" {
		t.Errorf("field name = %q, want %q", field.Name, "Test")
	}
	if field.Type != reflect.TypeOf("") {
		t.Errorf("field type = %v, want string", field.Type)
	}
	if got := val.Field(0).String(); got != "hi" {
		t.Errorf("field value = %q, want %q", got, "hi")
	}
}

// testNilPrototypeProvider is a Provider whose Prototype returns nil.
type testNilPrototypeProvider struct {
	field string
}

func (p testNilPrototypeProvider) FieldName() string { return p.field }
func (p testNilPrototypeProvider) Prototype() any    { return nil }
func (p testNilPrototypeProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return nil, fmt.Errorf("boom")
}

// finalizeRecorder captures whether Finalize ran and the error it received.
type finalizeRecorder struct {
	called bool
	gotErr error
}

// recordingFinalizeProvider is a Finalizer that records its Finalize
// invocation, used to verify partially-constructed dot values are unwound.
type recordingFinalizeProvider struct {
	field string
	rec   *finalizeRecorder
}

func (p recordingFinalizeProvider) FieldName() string { return p.field }
func (p recordingFinalizeProvider) Prototype() any    { return struct{}{} }
func (p recordingFinalizeProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return struct{}{}, nil
}
func (p recordingFinalizeProvider) Finalize(_ any, err error) error {
	p.rec.called = true
	p.rec.gotErr = err
	return err
}

var _ Finalizer = recordingFinalizeProvider{}

// failingValueProvider returns a typed prototype but always fails at request
// time, simulating a provider whose Value errors after earlier providers have
// already been constructed.
type failingValueProvider struct {
	field string
	err   error
}

func (p failingValueProvider) FieldName() string { return p.field }
func (p failingValueProvider) Prototype() any    { return struct{}{} }
func (p failingValueProvider) Value(http.ResponseWriter, *http.Request) (any, error) {
	return struct{}{}, p.err
}

// TestDotValuePartialFinalize verifies that when a provider's Value fails
// partway through constructing a dot value, the providers that were already
// built get their Finalize called (with the construction error) so they don't
// leak resources such as open DB transactions.
func TestDotValuePartialFinalize(t *testing.T) {
	rec := &finalizeRecorder{}
	d, err := makeDot([]DotProvider{
		recordingFinalizeProvider{field: "A", rec: rec},
		failingValueProvider{field: "B", err: fmt.Errorf("boom")},
	})
	if err != nil {
		t.Fatalf("unexpected error from makeDot: %v", err)
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	val, err := d.value(w, r)
	if err == nil {
		t.Fatal("expected an error when a later provider's Value fails, got nil")
	}
	if val != nil {
		t.Errorf("expected a nil dot value on error, got %v", val)
	}
	if !rec.called {
		t.Error("expected the earlier provider's Finalize to run during partial unwind")
	}
	if rec.gotErr == nil {
		t.Error("expected the construction error to be passed to Finalize")
	}
}

func TestMakeDotNilPrototype(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("makeDot panicked instead of returning an error: %v", r)
		}
	}()

	provider := testNilPrototypeProvider{field: "Test"}
	_, err := makeDot([]DotProvider{provider})
	if err == nil {
		t.Fatal("expected a non-nil error when Prototype returns nil, got nil")
	}
}
