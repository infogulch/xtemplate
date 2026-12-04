# Configuration

xtemplate configuration appears in three shapes that describe the same ideas: CLI flags, JSON (file or inline), and Caddyfile (plus Caddy JSON). Library users set [`xtemplate.Config`](https://pkg.go.dev/github.com/infogulch/xtemplate#Config) in Go or pass [`Option`](https://pkg.go.dev/github.com/infogulch/xtemplate#Option) funcs.

## Precedence (CLI app)

When using `app.Main` / `app.LoadConfig`, later sources win:

1. Built-in defaults (lowest)
2. `--config-file` / `-f` files (in order)
3. `--config` / `-c` inline JSON fragments (in order)
4. CLI flags (highest)

Details: [CLI reference](cli.md).

## Core fields

| JSON key | CLI | Default | Description |
|---|---|---|---|
| `controller` | `--controller-type` + type flags | `DefaultControllerType` (core `os`; CLI often `watchfs`) | Template controller object (`type` + fields) |
| `template_extension` | `--template-ext` | `.html` | Extension for path-template files |
| `minify` | `-m` / `--minify` | `false` | Minify templates at load (`--minify` to enable) |
| `precompress` | `--precompress` | `[]` | Static file encodings: `gzip`, `zstd`, `br` |
| `left` | `--ldelim` | `{{` | Left delimiter |
| `right` | `--rdelim` | `}}` | Right delimiter |
| `plugins` | (JSON / Caddyfile only) | `[]` | Plugin configs |
| `crossorigin` | (JSON / Caddyfile object) | enabled | CSRF / cross-origin protection |

App-only (not on `xtemplate.Config` itself):

| JSON key | CLI | Default | Description |
|---|---|---|---|
| `listen` | `-l` / `--listen` | `0.0.0.0:8080` | HTTP listen address |
| `log_level` | `--log-level` | `-2` | Numeric `slog` level (`-4` debug, `-2` request access log, `0` lifecycle only, `4` warn, `8` error; see [CLI reference](cli.md#log-levels)) |

Go-only options (not in JSON): `Controller`, `FuncMaps`, `Handlers`, `Ctx`, `Logger`, and plugins via `WithPlugin` factories (or package helpers like `dotbus.WithBus`). Template root helpers: `WithFS`, `WithTemplateFS`, `WithTemplateDir`.

### Controller types

| `type` | Package | Typical fields |
|---|---|---|
| `os` | core | `path` (default `templates`) |
| `watchfs` | `controllers/watchfs` | `path`, `watch_dirs`, `debounce` |
| `git` | `controllers/git` | `repo`, `ref`, `interval`, `path` (subdir in clone) |

When `controller` / `--controller-type` is omitted, the effective type is [`DefaultControllerType`](https://pkg.go.dev/github.com/infogulch/xtemplate#DefaultControllerType). In-process template roots use `WithFS` / `WithTemplateFS` / `WithTemplateDir` (no controller type).

## CLI

Flag list and controller-type selection: [CLI reference](cli.md).

```shell
./xtemplate -t templates -l :8080 -f config.json
```

## JSON

```json
{
  "controller": {"type": "os", "path": "templates"},
  "template_extension": ".html",
  "minify": true,
  "precompress": ["gzip"],
  "plugins": [
    {
      "type": "fs",
      "name": "FS",
      "path": "data"
    },
    {
      "type": "sql",
      "name": "DB",
      "driver": "sqlite3",
      "connstr": "file:./app.sqlite",
      "max_open_conns": 1
    },
    {
      "type": "flags",
      "name": "Flags",
      "values": {
        "env": "production",
        "version": "1.2.3"
      }
    },
    {
      "type": "bus",
      "name": "Bus",
      "buffer": 16
    },
    {
      "type": "nats",
      "name": "Nats",
      "conn_options": {
        "Url": "nats://127.0.0.1:4222"
      }
    },
    {
      "type": "smtp",
      "name": "Email",
      "host": "smtp.example.com",
      "from": "noreply@example.com",
      "username": "smtp-user",
      "password": "smtp-pass"
    },
    {
      "type": "authz",
      "name": "Authz",
      "user_header": "X-Remote-User",
      "trusted_proxies": ["127.0.0.1", "::1"],
      "user_roles": {
        "alice": ["admin"]
      },
      "driver": "sqlite3",
      "connstr": "file:./app.sqlite"
    }
  ],
  "crossorigin": {
    "disabled": false,
    "trusted_origins": ["https://example.com"],
    "insecure_bypass_patterns": []
  }
}
```

Watchfs / git examples:

```json
{ "controller": { "type": "watchfs", "path": "templates", "watch_dirs": ["data"], "debounce": "200ms" } }
{ "controller": { "type": "git", "repo": "https://example.com/site.git", "ref": "main", "interval": "30s", "path": "templates" } }
```

### Plugin types

| `type` | Package | Reference | Typical fields |
|---|---|---|---|
| `sql` | `plugins/dotsql` | [`sql`](plugins/sql.md) | `name`, `driver`, `connstr`, `max_open_conns` |
| `fs` | `plugins/dotfs` | [`fs`](plugins/fs.md) | `name`, `path`, `writable` (bool, default false) |
| `flags` | `plugins/dotflags` | [`flags`](plugins/flags.md) | `name`, `values` (string map) |
| `bus` | `plugins/dotbus` | [`bus`](plugins/bus.md) | `name`, `buffer` (int, default 16) |
| `nats` | `plugins/dotnats` | [`nats`](plugins/nats.md) | `name`, `conn_options` |
| `smtp` | `plugins/dotsmtp` | [`smtp`](plugins/smtp.md) | `name`, `host`, `from`, `port`, …, `send_timeout` |
| `authz` | `plugins/dotauthz` | [`authz`](plugins/authz.md) | `name`, `user_header`, `roles_header`, `trusted_proxies`, `user_roles`, `driver`, `connstr` |

Unknown `type` values error at load with a hint to import the registering package. The standard CLI blank-imports all core plugins.

Duration fields (`send_timeout`, controller `interval` / `debounce`, etc.) accept a JSON **string** only (e.g. `"30s"`, `"1m"`). Numeric nanosecond integers are rejected. (Exception: `nats` `conn_options` decodes directly into `nats.Options`, whose `time.Duration` fields use Go's default nanosecond integer encoding and PascalCase field names.)

Multiple plugins of the same type are allowed if their `name` fields differ.

## Caddyfile

Default without a `controller` block is **os** with `xtemplate/caddy` alone, or **watchfs** when using `xtemplate/caddy/standard`. In Caddy JSON config, `funcs_modules` lists optional `xtemplate.funcs.*` Caddy module names.

```Caddyfile
route {
	xtemplate {
		controller os {
			path templates
		}
		# or: controller watchfs { path templates }
		template_extension .html
		minify true
		delimiters {{ }}
		precompress gzip br

		crossorigin {
			disabled false
			trusted_origins https://example.com
		}

		plugin sql DB {
			driver  sqlite3
			connstr file:./app.sqlite
		}
		plugin fs FS {
			path data
		}
		plugin flags Flags {
			env production
		}
		plugin authz Authz {
			user_header     X-Remote-User
			trusted_proxies 127.0.0.1 ::1
			user_roles      alice admin
			driver          sqlite3
			connstr         file:./app.sqlite
		}
	}
}
```

Details: [`caddy/README.md`](../../caddy/README.md).

## Library (Go)

```go
cfg := xtemplate.New()
// Server() uses DefaultControllerType when no Controller / TemplateFS, or:
//   xtemplate.WithFS(embedFS)
//   xtemplate.WithTemplateDir("templates")
//   xtemplate.WithTemplateFS(aferoFS)
//   xtemplate.WithController(&xtemplate.OSController{Path: "templates"})

srv, err := cfg.Server()
// inst, err := cfg.Instance() // requires WithTemplateFS/Dir
```

`app.Main(overrides...)` applies the same options after loading CLI/JSON.
