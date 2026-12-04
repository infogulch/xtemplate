// Package watchfs is a Controller that serves templates from a local
// directory and reloads when watched paths change. JSON type: "watchfs".
package watchfs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/infogulch/watch"
	"github.com/infogulch/xtemplate"
	"github.com/spf13/afero"
)

func init() {
	xtemplate.RegisterController("watchfs", func() xtemplate.Controller { return &Controller{} })
}

// Controller watches Path (and optional WatchDirs) and reloads on change.
type Controller struct {
	// Path is the templates directory. Default "templates".
	Path string `json:"path,omitempty" arg:"-t,--template-dir" default:"templates"`

	// WatchDirs lists extra directories to watch (in addition to Path).
	WatchDirs []string `json:"watch_dirs,omitempty" arg:"--watch,separate"`

	// Debounce is the fs event debounce interval. Default 200ms.
	Debounce xtemplate.Duration `json:"debounce,omitempty" arg:"--debounce"`
}

func (s *Controller) effective() (path string, debounce time.Duration, dirs []string, err error) {
	path = s.Path
	if path == "" {
		path = "templates"
	}
	debounce = s.Debounce.Duration()
	if debounce < 0 {
		return "", 0, nil, fmt.Errorf("xtemplate: watchfs debounce must not be negative, got %s", s.Debounce)
	}
	if debounce == 0 {
		debounce = 200 * time.Millisecond
	}
	dirs = append(append([]string{}, s.WatchDirs...), path)
	return path, debounce, dirs, nil
}

// Init returns the directory FS as sticky.
func (s *Controller) Init(_ context.Context, _ *slog.Logger) ([]xtemplate.Option, error) {
	path, _, _, err := s.effective()
	if err != nil {
		return nil, err
	}
	fs := afero.NewBasePathFs(afero.NewOsFs(), path)
	return []xtemplate.Option{xtemplate.WithTemplateFS(fs)}, nil
}

// Start watches for changes and reloads from sticky. Stops when server.Context() is cancelled.
func (s *Controller) Start(server *xtemplate.Server) error {
	_, debounce, dirs, err := s.effective()
	if err != nil {
		return err
	}
	log := server.Logger()
	if log == nil {
		log = slog.Default()
	}
	log = log.WithGroup("controller")
	ctx := server.Context()

	halt, err := watch.Watch(dirs, debounce, log.WithGroup("fswatch"), func() bool {
		if ctx.Err() != nil {
			return false
		}
		if err := server.Reload(); err != nil {
			if ctx.Err() != nil {
				return false
			}
			log.Error("reload failed", slog.Any("error", err))
		}
		return true
	})
	if err != nil {
		return err
	}

	context.AfterFunc(ctx, func() {
		close(halt)
	})
	return nil
}
