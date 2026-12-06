package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/analyze"
	"github.com/infogulch/xtemplate/internal/ctrlhook"

	"github.com/alexflint/go-arg"
)

// Config is the CLI app configuration: listen address, log level, and embedded
// xtemplate.Config for template/server options.
type Config struct {
	xtemplate.Config
	Listen      string   `json:"listen" arg:"-l,--listen" help:"address to listen on"`
	LogLevel    *int     `json:"log_level" arg:"--log-level" default:"-2" help:"slog level (-4=debug, -2=access, 0=info, 4=warn, 8=error)"`
	Configs     []string `json:"-" arg:"-c,--config,separate" help:"inline JSON config fragment (repeatable)"`
	ConfigFiles []string `json:"-" arg:"-f,--config-file,separate" help:"path to JSON config file (repeatable)"`

	helpMode string
}

// controllerTypeFlag is kept separate to avoid polluting app.Config.
type controllerTypeFlag struct {
	Type string `arg:"--controller-type" help:"template controller type (uses this build's default when omitted)"`
}

// defaultListenAddress allows a build-time override:
//
//	-ldflags="-X 'github.com/infogulch/xtemplate/app.defaultListenAddress=0.0.0.0:80'"
//
// Docker sets listen :80 via -ldflags.
var defaultListenAddress = "0.0.0.0:8080"

func (a *Config) logLevel() slog.Level {
	if a.LogLevel == nil {
		return slog.Level(-2)
	}
	return slog.Level(*a.LogLevel)
}

// SetDefaults sets the default values for this Config.
func (a *Config) SetDefaults() *Config {
	return a.setDefaultsWith(os.Stdout)
}

func (a *Config) setDefaultsWith(logOut io.Writer) *Config {
	a.Listen = defaultListenAddress
	a.Logger = slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: a.logLevel()}))
	a.Config.SetDefaults()
	return a
}

// Description is shown at the top of --help.
func (c Config) Description() string {
	switch c.helpMode {
	case "check":
		return "Validate templates, routes, and plugin references offline without starting a server.\nAccepts an optional leading template directory path (e.g. `xtemplate check ./templates`)."
	case "lsp":
		return "Run the xtemplate Language Server Protocol server over stdio for editor tooling.\nAccepts an optional leading template directory path (e.g. `xtemplate lsp ./templates`)."
	default:
		return "Hypermedia web server built from a directory of Go templates.\nSubcommands: `check` (validate templates offline), `lsp` (Language Server Protocol over stdio)."
	}
}

// Epilogue is shown at the end of --help.
func (c Config) Epilogue() string {
	prog := filepath.Base(os.Args[0])
	switch c.helpMode {
	case "check":
		return fmt.Sprintf(`Examples:
    Validate ./templates with default settings:
    ❯ %[1]s check

    Validate a specific template directory:
    ❯ %[1]s check ./public

    Validate templates against plugins declared in config.json:
    ❯ %[1]s check -f config.json`, prog)
	case "lsp":
		return fmt.Sprintf(`Examples:
    Auto-discover config.json or templates/ in the editor workspace:
    ❯ %[1]s lsp

    Serve LSP for a specific template directory or config file:
    ❯ %[1]s lsp ./templates
    ❯ %[1]s lsp -f config.json`, prog)
	}
	controllers := strings.Join(xtemplate.RegisteredControllerTypes(), ", ")
	if controllers == "" {
		controllers = "(none registered)"
	}
	def := xtemplate.DefaultControllerType
	return fmt.Sprintf(`Controller types (this build): %s
Default --controller-type: %s
Examples:
    Listen on port 80 (this build's default controller):
    ❯ %[3]s --listen :80

    Specify a template directory (os/watchfs/git path):
    ❯ %[3]s --template-dir public

    No auto-reload:
    ❯ %[3]s --controller-type os

    Use git controller:
    ❯ %[3]s --controller-type git --git-repo https://example.com/site.git

    Parse template files matching a custom extension; enable minify:
    ❯ %[3]s --template-ext ".go.html" --minify

    Validate templates, routes, and plugin references without starting a server:
    ❯ %[3]s check -f config.json

    Start the Language Server Protocol server over stdio for editor tooling:
    ❯ %[3]s lsp`, controllers, def, prog)
}

// version is stamped at build time for releases via
// -ldflags="-X 'github.com/infogulch/xtemplate/app.version=v1.2.3'". When unset
// (e.g. `go install ...@version` or a plain `go build`), Version() falls back to
// the module/VCS info embedded by the Go toolchain.
var version = ""

func (Config) Version() string {
	if version != "" {
		return version
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "development"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var rev, dirty string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	if rev != "" {
		if len(rev) > 12 {
			rev = rev[:12]
		}
		return "devel-" + rev + dirty
	}
	return "development"
}

// Main can be called from your func main() if you want your program to act like
// the default xtemplate cli, or use it as a reference for making your own.
// Provide config options to override the defaults like:
//
//	app.Main(xtemplate.WithFooConfig())
func Main(overrides ...xtemplate.Option) {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "check" {
		if err := Check(args[1:], overrides...); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(args) > 0 && args[0] == "lsp" {
		if err := LSP(args[1:], os.Stdin, os.Stdout, overrides...); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		return
	}
	config, err := LoadConfig(args)
	if err != nil {
		// Logger may not be ready; print to stderr.
		fmt.Fprintf(os.Stderr, "failed to load configuration: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(config.Ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	config.Ctx = ctx
	if err := Serve(config, overrides...); err != nil {
		config.Logger.Error("server exited with error", slog.Any("error", err))
		os.Exit(1)
	}
}

// Check loads configuration from args, applies overrides, and validates
// templates, routes, and plugins offline (without running plugin
// Initializers or INIT templates). Non-fatal warnings (such as deprecated
// Sprout aliases) are written to stderr without failing the exit code. Accepts
// the same flags as Serve plus an optional leading template directory path
// (e.g. `xtemplate check ./templates`).
func Check(args []string, overrides ...xtemplate.Option) error {
	return check(args, os.Stderr, overrides...)
}

func splitLeadingDir(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

func check(args []string, warnOut io.Writer, overrides ...xtemplate.Option) error {
	var extra []xtemplate.Option
	if dir, rest := splitLeadingDir(args); dir != "" {
		extra = append(extra, xtemplate.WithTemplateDir(dir))
		args = rest
	}
	config, err := loadConfig(args, "", "check", io.Discard, os.Stdout, true)
	if err != nil {
		return err
	}
	if _, err := config.Options(append(extra, overrides...)...); err != nil {
		return err
	}
	config.Logger = slog.New(slog.DiscardHandler)
	analysis, err := analyze.Config(config.Config)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range analysis.Diagnostics {
		loc := d.File
		if line := analysis.LineOf(d.File, d.StartOffset); line > 0 {
			loc = fmt.Sprintf("%s:%d", d.File, line)
		}
		msg := d.Message
		if loc != "" {
			msg = loc + ": " + msg
		}
		if d.Severity == analyze.SeverityWarning {
			if warnOut != nil {
				_, _ = fmt.Fprintf(warnOut, "warning: %s\n", msg)
			}
			continue
		}
		errs = append(errs, errors.New(msg))
	}
	return errors.Join(errs...)
}

var errHelpOrVersion = errors.New("help or version printed")

// LoadConfig merges configuration: CLI flags > inline JSON > files > defaults.
// Pipeline: defaults → pass0 bootstrap → merge JSON → materialize controller
// (CLI type > JSON > default) → parse CLI (help/version exit via go-arg) →
// finalize. Pass nil for os.Args[1:].
func LoadConfig(args []string) (*Config, error) {
	return loadConfig(args, "", "", os.Stdout, os.Stdout, true)
}

func loadConfig(args []string, baseDir, helpMode string, logOut, helpOut io.Writer, exitOnHelp bool) (*Config, error) {
	if args == nil {
		args = os.Args[1:]
	}

	config := &Config{helpMode: helpMode}
	config.setDefaultsWith(logOut)
	// Leave pointer fields nil until finalize so go-arg uses their struct
	// `default:"..."` tags cleanly in --help instead of formatting pointer addresses.
	config.Minify = nil

	p0, err := scanPass0(args)
	if err != nil {
		return config, err
	}

	if err := mergeJSON(config, p0.configFiles, p0.configs, baseDir); err != nil {
		return config, err
	}

	// Empty controllerType means no CLI override (JSON / default win).
	effectiveType, err := ctrlhook.Materialize(&config.Config, p0.controllerType)
	if err != nil {
		return config, err
	}

	if err := parseCLI(config, config.Controller, args, helpOut, exitOnHelp); err != nil {
		return config, err
	}

	finalize(config, effectiveType, logOut)
	return config, nil
}

// pass0 holds argv scan results before full go-arg parsing.
// Hand-scanned because go-arg needs the concrete controller type as a dest for
// type-specific flags, but that type depends on --controller-type and JSON
// (chicken-and-egg). See docs/reference/cli.md.
type pass0 struct {
	controllerType string
	configFiles    []string
	configs        []string
}

// scanPass0 scans argv for --controller-type, -f/--config-file, and -c/--config
// without full go-arg on controller structs. Help/version are left to go-arg.
func scanPass0(args []string) (pass0, error) {
	var p pass0
	types, err := flagValues(args, "--controller-type")
	if err != nil {
		return p, err
	}
	if n := len(types); n > 0 {
		p.controllerType = types[n-1] // last wins
	}
	if p.configFiles, err = flagValues(args, "-f", "--config-file"); err != nil {
		return p, err
	}
	if p.configs, err = flagValues(args, "-c", "--config"); err != nil {
		return p, err
	}
	return p, nil
}

// flagValues collects every occurrence of the named flags from args: separate
// form (name value) or inline form (name=value). Stops at "--". Left-to-right.
func flagValues(args []string, names ...string) ([]string, error) {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		for _, name := range names {
			if a == name {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("%s requires a value", name)
				}
				i++
				out = append(out, args[i])
				break
			}
			if strings.HasPrefix(a, name+"=") {
				out = append(out, strings.TrimPrefix(a, name+"="))
				break
			}
		}
	}
	return out, nil
}

// mergeJSON applies config files then inline fragments in order. Later sources win.
// Unknown fields are rejected so misspelled config keys fail closed.
func mergeJSON(config *Config, configFiles, configs []string, baseDir string) error {
	apply := func(data []byte, origin string) error {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(config); err != nil {
			return fmt.Errorf("%s: %w", origin, err)
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			return fmt.Errorf("%s: unexpected trailing JSON content", origin)
		}
		return nil
	}
	for _, name := range configFiles {
		path := resolveRelativeFile(name, baseDir)
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read config file %q: %w", name, err)
		}
		if err := apply(data, fmt.Sprintf("config file %q", name)); err != nil {
			return err
		}
	}
	for _, conf := range configs {
		if err := apply([]byte(conf), "--config"); err != nil {
			return err
		}
	}
	return nil
}

func resolveRelativeFile(name, baseDir string) string {
	if baseDir == "" || filepath.IsAbs(name) || fileExists(name) {
		return name
	}
	if cand := filepath.Join(baseDir, name); fileExists(cand) {
		return cand
	}
	return name
}

// parseCLI binds argv into app config and the already-materialized controller.
// typeFlag absorbs --controller-type so go-arg does not reject it.
// --help / --version print to helpOut and either exit (exitOnHelp) or return errHelpOrVersion.
func parseCLI(config *Config, controller xtemplate.Controller, args []string, helpOut io.Writer, exitOnHelp bool) error {
	var typeFlag controllerTypeFlag
	argCfg := arg.Config{Program: filepath.Base(os.Args[0])}
	if config.helpMode != "" {
		argCfg.Program += " " + config.helpMode
	}
	parser, err := arg.NewParser(argCfg, config, controller, &typeFlag)
	if err != nil {
		return err
	}
	switch err := parser.Parse(args); {
	case errors.Is(err, arg.ErrHelp):
		// Render help from a copy with nil pointer fields so go-arg formats
		// struct default tags instead of hex pointer addresses even when JSON
		// config was merged prior to --help.
		if config.Minify != nil || config.LogLevel != nil {
			clean := *config
			clean.Minify = nil
			clean.LogLevel = nil
			if hp, hpErr := arg.NewParser(argCfg, &clean, controller, &typeFlag); hpErr == nil {
				parser = hp
			}
		}
		parser.WriteHelp(helpOut)
		if exitOnHelp {
			os.Exit(0)
		}
		return errHelpOrVersion
	case errors.Is(err, arg.ErrVersion):
		_, _ = fmt.Fprintln(helpOut, config.Version())
		if exitOnHelp {
			os.Exit(0)
		}
		return errHelpOrVersion
	case err != nil:
		return fmt.Errorf("failed to parse cli flags: %w", err)
	}
	return nil
}

// finalize fills any remaining defaults and rebuilds the logger after flags/JSON
// so --log-level applies.
func finalize(config *Config, effectiveType string, logOut io.Writer) {
	if config.Minify == nil {
		defaultMinify := false
		config.Minify = &defaultMinify
	}
	config.Logger = slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: config.logLevel()}))
	config.Logger.Debug("loaded configuration", slog.String("controller_type", effectiveType), slog.Any("listen", config.Listen))
}

// Serve sets up the xtemplate server from config and serves it.
// Serve blocks until the server stops.
func Serve(config *Config, options ...xtemplate.Option) error {
	if _, err := config.Options(options...); err != nil {
		return fmt.Errorf("failed to apply overrides: %w", err)
	}
	server, err := config.Server()
	if err != nil {
		return fmt.Errorf("failed to start server: %w", err)
	}
	err = server.Serve(config.Listen)
	config.Logger.Info("server stopped", slog.Any("exit", err))
	return err
}
