package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/internal/lsp"
	"github.com/spf13/afero"
)

// LSP runs the xtemplate Language Server Protocol server over r and w
// (typically os.Stdin and os.Stdout). Accepts the same flags as [Check] plus an
// optional leading template directory path (e.g. `xtemplate lsp ./templates`).
// When no -f/--config-file flag or leading directory is given, the server
// auto-discovers config.json, xtemplate.json, or templates/ in the editor's
// workspace root.
func LSP(args []string, r io.Reader, w io.Writer, overrides ...xtemplate.Option) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	var leadingDir string
	flagArgs := args
	if len(flagArgs) > 0 && !strings.HasPrefix(flagArgs[0], "-") {
		leadingDir = flagArgs[0]
		flagArgs = flagArgs[1:]
	}

	version := (Config{}).Version()
	srv := lsp.NewServer(r, w, version, logger, func(workspaceRoot string) (xtemplate.Config, string, error) {
		return loadLSPConfig(workspaceRoot, leadingDir, flagArgs, overrides)
	})
	return srv.Run()
}

func loadLSPConfig(workspaceRoot, leadingDir string, flagArgs []string, overrides []xtemplate.Option) (xtemplate.Config, string, error) {
	effectiveArgs := append([]string(nil), flagArgs...)
	configDir := workspaceRoot

	// Auto-discover config.json / xtemplate.json in workspaceRoot when no -f flag or leading dir was passed.
	p0, err := scanPass0(effectiveArgs)
	if err != nil {
		return xtemplate.Config{}, "", err
	}
	if len(p0.configFiles) == 0 && leadingDir == "" && workspaceRoot != "" {
		for _, candidate := range []string{"config.json", "xtemplate.json"} {
			full := filepath.Join(workspaceRoot, candidate)
			if info, statErr := os.Stat(full); statErr == nil && !info.IsDir() {
				effectiveArgs = append([]string{"-f", full}, effectiveArgs...)
				configDir = workspaceRoot
				break
			}
		}
	} else if len(p0.configFiles) > 0 {
		first := p0.configFiles[0]
		if !filepath.IsAbs(first) && workspaceRoot != "" {
			if _, statErr := os.Stat(first); statErr != nil {
				if abs := filepath.Join(workspaceRoot, first); fileExists(abs) {
					configDir = filepath.Dir(abs)
				}
			}
		} else {
			configDir = filepath.Dir(first)
		}
	}

	cfg, err := LoadConfig(effectiveArgs)
	if err != nil {
		return xtemplate.Config{}, "", err
	}
	cfg.Logger = slog.New(slog.DiscardHandler)

	var extra []xtemplate.Option
	if leadingDir != "" {
		dir := leadingDir
		if !filepath.IsAbs(dir) && workspaceRoot != "" && !dirExists(dir) {
			if cand := filepath.Join(workspaceRoot, dir); dirExists(cand) {
				dir = cand
			}
		}
		extra = append(extra, xtemplate.WithTemplateDir(dir))
	}
	if _, err := cfg.Options(append(extra, overrides...)...); err != nil {
		return xtemplate.Config{}, "", err
	}

	// Resolve templateDir without starting watchers or provider Initializers.
	tplDir := ""
	if cfg.TemplateFS == nil && cfg.Controller != nil {
		opts, err := cfg.Controller.Init(context.Background(), slog.New(slog.DiscardHandler))
		if err != nil {
			return xtemplate.Config{}, "", err
		}
		cfg.Controller = nil
		cfg.ControllerRaw = nil
		if _, err := cfg.Options(opts...); err != nil {
			return xtemplate.Config{}, "", err
		}
	}
	if bp, ok := cfg.TemplateFS.(*afero.BasePathFs); ok {
		if realPath, rpErr := bp.RealPath(""); rpErr == nil {
			tplDir = realPath
		}
	}
	// If the controller defaulted to a relative path (e.g. "templates") and
	// the LSP's CWD differs from workspaceRoot/configDir, re-root to configDir.
	if tplDir != "" && !filepath.IsAbs(tplDir) && configDir != "" {
		cand := filepath.Join(configDir, tplDir)
		if dirExists(cand) {
			tplDir = cand
			cfg.TemplateFS = afero.NewBasePathFs(afero.NewOsFs(), tplDir)
		}
	}
	if tplDir == "" && workspaceRoot != "" {
		if cand := filepath.Join(workspaceRoot, "templates"); dirExists(cand) {
			tplDir = cand
		} else {
			tplDir = workspaceRoot
		}
		if cfg.TemplateFS == nil {
			cfg.TemplateFS = afero.NewBasePathFs(afero.NewOsFs(), tplDir)
		}
	}
	return cfg.Config, tplDir, nil
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
