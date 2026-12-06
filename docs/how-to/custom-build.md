# Custom build

Ship a binary with the drivers, plugins, controllers, and defaults you need.

## Stock entries

| Build | Path | Notes |
|---|---|---|
| GitHub release / default CLI | `./cmd/xtemplate` | Plugins + watchfs + git; default controller `watchfs` |
| Docker image | `infogulch/xtemplate` | Same entry; ldflag sets listen `:80` |

## App package

| Import | Role |
|---|---|
| `github.com/infogulch/xtemplate/app` | CLI load + serve (`app.Main`) |

Optional controllers (blank-import to register):

| Import | Type string |
|---|---|
| `github.com/infogulch/xtemplate/controllers/watchfs` | `watchfs` |
| `github.com/infogulch/xtemplate/controllers/git` | `git` |

Core `DefaultControllerType` is `"os"` so library embeds have no background watchers by default. Set it once during startup (in `main` or `init`, before constructing a `Server` or calling `app.LoadConfig`) if your binary should default to another registered controller such as `"watchfs"`; controller packages themselves only call `RegisterController` and never mutate it.

## Minimal main

Default `cmd/xtemplate/main.go` shape:

```go
package main

import (
	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/app"

	_ "github.com/infogulch/xtemplate/plugins/dotsql"
	// … other plugins …
	_ "github.com/infogulch/xtemplate/controllers/git"
	_ "github.com/infogulch/xtemplate/controllers/watchfs"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func main() {
	xtemplate.DefaultControllerType = "watchfs"
	app.Main()
}
```

Pass overrides:

```go
app.Main(
	xtemplate.WithFuncMaps(myFuncs),
	xtemplate.WithPlugin(func() xtemplate.Plugin { return myPlugin{} }),
)
```

## Drivers and plugins

Blank-import `database/sql` drivers and plugin packages so `RegisterPlugin` runs in `init`. See [Create a plugin](create-a-plugin.md).

## Embed templates

```go
//go:embed all:templates
var templates embed.FS

func main() {
	sub, err := fs.Sub(templates, "templates")
	if err != nil {
		panic(err)
	}
	app.Main(xtemplate.WithFS(sub))
}
```

## Caddy custom build

```shell
xcaddy build \
  --with github.com/infogulch/xtemplate/caddy/standard
```

Or pick individual `plugins/*/caddyfile` and `controllers/*/caddyfile` modules.
