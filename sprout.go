package xtemplate

import (
	"log/slog"

	"github.com/go-sprout/sprout"
	"github.com/go-sprout/sprout/registry/checksum"
	"github.com/go-sprout/sprout/registry/conversion"
	"github.com/go-sprout/sprout/registry/encoding"
	"github.com/go-sprout/sprout/registry/env"
	"github.com/go-sprout/sprout/registry/filesystem"
	"github.com/go-sprout/sprout/registry/maps"
	"github.com/go-sprout/sprout/registry/network"
	"github.com/go-sprout/sprout/registry/numeric"
	"github.com/go-sprout/sprout/registry/random"
	"github.com/go-sprout/sprout/registry/reflect"
	"github.com/go-sprout/sprout/registry/regex"
	"github.com/go-sprout/sprout/registry/semver"
	"github.com/go-sprout/sprout/registry/slices"
	"github.com/go-sprout/sprout/registry/std"
	"github.com/go-sprout/sprout/registry/strings"
	"github.com/go-sprout/sprout/registry/time"
	"github.com/go-sprout/sprout/registry/uniqueid"
)

// newSproutHandler builds xtemplate's native Sprout handler: all 17 stable
// Sprout registries (equivalent to group/all with the modern pipeline-friendly
// regex registry instead of the deprecated regexp registry, and without the
// sprigin compatibility layer, backward, or crypto registries).
func newSproutHandler(logger *slog.Logger) *sprout.DefaultHandler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return sprout.New(
		sprout.WithLogger(logger),
		sprout.WithRegistries(
			checksum.NewRegistry(),
			conversion.NewRegistry(),
			encoding.NewRegistry(),
			env.NewRegistry(),
			filesystem.NewRegistry(),
			maps.NewRegistry(),
			network.NewRegistry(),
			numeric.NewRegistry(),
			random.NewRegistry(),
			reflect.NewRegistry(),
			regex.NewRegistry(),
			semver.NewRegistry(),
			slices.NewRegistry(),
			std.NewRegistry(),
			strings.NewRegistry(),
			time.NewRegistry(),
			uniqueid.NewRegistry(),
		),
	)
}
