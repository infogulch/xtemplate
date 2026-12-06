// Package ctrlhook lets internal packages (such as app) materialize a
// controller on an xtemplate.Config without exporting the CLI-specific
// MaterializeController plumbing on the root xtemplate API.
package ctrlhook

var materialize func(cfg any, preferType string) (string, error)

// Register installs root xtemplate's Config.materializeController bridge.
func Register(fn func(cfg any, preferType string) (string, error)) {
	materialize = fn
}

// Materialize invokes the registered materializeController bridge on cfg.
func Materialize(cfg any, preferType string) (string, error) {
	return materialize(cfg, preferType)
}
