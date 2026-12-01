package xtemplate

import "testing"

func TestConfigMinifyDefault(t *testing.T) {
	// New() (the documented constructor) defaults Minify to false, matching the
	// CLI's default:"false" tag.
	if m := New().Minify; m == nil || *m {
		t.Error("New() should default Minify to false")
	}

	// SetDefaults() must default an unset (nil) Minify to false, so the documented
	// default holds regardless of construction path (not just via New()).
	c := &Config{}
	c.SetDefaults()
	if c.Minify == nil || *c.Minify {
		t.Error("SetDefaults() should default an unset Minify to false")
	}

	// An explicit Minify=true must survive re-application of SetDefaults, which
	// Server and Instance call internally. If SetDefaults clobbered it, minify
	// could never be enabled via the Go API.
	explicitTrue := true
	c = &Config{Minify: &explicitTrue}
	c.SetDefaults()
	if c.Minify == nil || !*c.Minify {
		t.Error("SetDefaults() must not clobber an explicit Minify=true")
	}
}
