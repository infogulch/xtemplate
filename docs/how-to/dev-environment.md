# How to set up your development environment

Configure a fast edit-reload-check loop and Go template syntax highlighting for xtemplate projects.

## The development loop

The release `xtemplate` binary defaults to the `watchfs` controller, which watches your template directory and swaps in a newly compiled instance whenever files change.

```shell
xtemplate -f config.json --log-level -4
```

- **Keep `--minify` off in development** (it is off by default) so parse and runtime error line numbers match your template files.
- **Failed reloads are non-destructive.** If a save introduces a syntax error or invalid field reference, xtemplate logs the `file:line` error and continues serving the previous working instance until you fix it.
- **Watch extra directories** such as data or content folders with `--watch data` (repeatable) and tune event coalescing with `--debounce 200ms`. See the [CLI reference](../reference/cli.md).
- **Run offline static checks** before committing or in a save hook:

```shell
xtemplate check -f config.json
```

`xtemplate check` validates template syntax, `.` / `$` field and method chains against configured plugin prototypes, `{{template}}` / `.X.Template` targets, `{{meta}}` declarations, and `dotauthz` route coverage without opening databases or starting a server. See [How to test template apps](test-template-apps.md) for Hurl and Go `httptest` workflows.

## Syntax highlighting with Tree-sitter

xtemplate templates use standard Go `html/template` syntax (typically saved as `.html` files). Editors that support Tree-sitter can highlight both Go template actions (`{{ ... }}`) and the surrounding HTML/CSS/JS using the existing [`gotmpl`](https://github.com/ngalaiko/tree-sitter-go-template) grammar with an HTML language injection on `(text)` nodes.

Because template files usually share the `.html` extension with plain HTML, scope the filetype override to your project's `templates/` directory (or configure `--template-ext .gohtml` if you prefer a dedicated extension).

### Neovim

Install the `gotmpl` and `html` parsers (e.g. via `nvim-treesitter`), map your templates directory to `gotmpl`, and add an HTML injection query.

In your Neovim config (`init.lua`):

```lua
vim.filetype.add({
  extension = {
    gohtml = "gotmpl",
    gotmpl = "gotmpl",
  },
  pattern = {
    [".*/templates/.*%.html"] = "gotmpl",
  },
})
```

In `~/.config/nvim/after/queries/gotmpl/injections.scm`:

```scheme
;; extends
((text) @injection.content
  (#set! injection.language "html")
  (#set! injection.combined))
```

### Helix

Extend the built-in `gotmpl` language entry in `~/.config/helix/languages.toml` (using `**/` so globs match full paths at any depth):

```toml
[[language]]
name = "gotmpl"
file-types = [
  "gotmpl",
  "gohtml",
  { glob = "**/templates/*.html" },
  { glob = "**/templates/**/*.html" },
]
```

And add `~/.config/helix/runtime/queries/gotmpl/injections.scm` (keeping Helix's built-in `comment` injection alongside combined `html` injection):

```scheme
((comment) @injection.content
  (#set! injection.language "comment"))

((text) @injection.content
  (#set! injection.language "html")
  (#set! injection.combined))
```

### Zed

Install the **Gotmpl** extension from Zed's extension registry (`hjr265/zed-gotmpl`, which bundles the `gotmpl` Tree-sitter grammar and HTML injection as `"Go HTML Template"`), then scope `.html` files inside your project by adding `.zed/settings.json`:

```json
{
  "file_types": {
    "Go HTML Template": [
      "**/templates/*.html",
      "**/templates/**/*.html"
    ]
  }
}
```

### VS Code

Install a Go template syntax extension (for example `jinliming2.vscode-go-template`) and associate your project's template directory in `.vscode/settings.json`:

```json
{
  "files.associations": {
    "templates/**/*.html": "gotmpl"
  }
}
```

> **Tip:** Disable HTML auto-formatters and HTML language-server diagnostics on template files if they choke on `{{ ... }}` actions inside attributes or tags.

## Built-in LSP (`xtemplate lsp`)

xtemplate ships a built-in Language Server Protocol server over stdio (`xtemplate lsp`) backed by the same offline analyzer as `xtemplate check`. Because it runs from your `xtemplate` binary (or your custom `app.Main(...)` build), completions, hover documentation, and diagnostics reflect the exact plugins, `FuncMap`s, and `{{meta}}` handlers active in your project — without binding a port or opening databases.

**Features:**
- Live diagnostics (`publishDiagnostics`) on unsaved buffers for parse errors, invalid `.` / `$` / `$var` chains, undefined `{{template}}` / `.X.Template` targets, relative path escapes, invalid `{{meta}}` rules, and duplicate routes
- Completions for `.` / `$.` / `$var.` plugin fields and methods (with named-parameter Go signatures and doc comments), `{{template "..."}}` / `.X.Template "..."` targets (including `./` relative paths), `FuncMap` functions, and `{{meta "..."}}` directive names
- Go-to-definition (`definition`), find all callers (`references`), hover docs (`hover`), and file route/partial outline (`documentSymbol`)

When started with no arguments, `xtemplate lsp` auto-discovers `config.json`, `xtemplate.json`, or `templates/` in your editor's workspace root (and reloads config when you save a `.json` file). Pass `-f path/to/config.json` or a template directory if your layout differs.

### Neovim

Using Neovim 0.11+ built-in LSP (`vim.lsp.config`):

```lua
vim.lsp.config("xtemplate", {
  cmd = { "xtemplate", "lsp" },
  filetypes = { "gotmpl" },
  root_markers = { "config.json", "xtemplate.json", "templates" },
})
vim.lsp.enable("xtemplate")
```

### Helix

In `~/.config/helix/languages.toml` (verify with `hx --health gotmpl`):

```toml
[language-server.xtemplate]
command = "xtemplate"
args = ["lsp"]

[[language]]
name = "gotmpl"
roots = ["config.json", "xtemplate.json", "templates"]
file-types = [
  "gotmpl",
  "gohtml",
  { glob = "**/templates/*.html" },
  { glob = "**/templates/**/*.html" },
]
language-servers = ["xtemplate"]
```

### Zed / VS Code

- **Zed:** Zed registers custom language servers through a Zed extension targeting `"Go HTML Template"` (running `xtemplate lsp` from `PATH`, or a custom binary configured under `"lsp": { "xtemplate": { "binary": { "path": "...", "arguments": ["lsp"] } } }` in `.zed/settings.json`).
- **VS Code:** Configure a generic LSP client extension to launch `xtemplate lsp` (or `./my-custom-xtemplate lsp` for custom Go builds) on Go template buffers with the workspace root set to your project directory.

For quick CLI or pre-commit checks outside an editor, `xtemplate check -f config.json` outputs `file:line` diagnostics suitable for terminal watchers and CI.

## Working with coding agents

xtemplate gives coding agents a fast, deterministic edit-verify loop without requiring a headless browser or live infrastructure:

1. **Static check on every edit:** Run `xtemplate check -f config.json` to catch template syntax errors, typos in `.` / `$` / `$var` plugin chains, missing `{{template}}` / `.X.Template` targets, invalid `{{meta}}` directives, and uncovered `dotauthz` routes in milliseconds without opening databases.
2. **HTTP integration checks:** Run [Hurl](https://hurl.dev/) suites against a temporary `xtemplate` process (or Go `httptest` tests against `xtemplate.Config.Instance()`) to verify rendered HTML, status codes, headers, and SQL/FS mutations end to end. See [How to test template apps](test-template-apps.md).
3. **LSP integration (when supported):** Point agent harnesses with LSP support at `xtemplate lsp` (or your custom Go binary's `lsp` subcommand) so the agent gets live diagnostics and plugin method signatures directly.

A minimal `AGENTS.md` snippet you can adapt for your own xtemplate app repository:

```markdown
## xtemplate workflow

- Run `xtemplate check -f config.json` after editing templates or `config.json` to validate syntax, dot field/method chains, template references, and `{{meta}}` rules offline.
- Run your HTTP test suite (e.g. `hurl --test tests/*.hurl` or `go test ./...`) against a local instance before finishing.
- Keep `minify` disabled during development so error line numbers match template files.
- Put authorization rules in `{{meta "authz" ...}}` at the top of each route template and keep operational settings (trusted proxies, roles, DB DSN) in `config.json`.
```
