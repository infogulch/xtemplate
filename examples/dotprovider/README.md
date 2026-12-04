# dotprovider example

A custom dot provider (the repository pattern): a small Go type exposes hardcoded in-memory data to templates as `{{.Shop}}`. `templates/index.html` ranges over `{{.Shop.Products}}` and looks one up with `{{.Shop.Product 1}}`.

Run it:

```sh
mise run example-dotprovider
```

Then open http://localhost:9006/.

## Writing a dot provider

Implement `xtemplate.DotProvider` (`FieldName() string`, `Prototype() any`, `Value(http.ResponseWriter, *http.Request) (any, error)`), then register a factory via `xtemplate.WithPlugin(func() xtemplate.Plugin { return p })` passed to `app.Main`. Each Instance / Reload invokes the factory for a fresh plugin value. `FieldName` is the dot field name (`Shop` here); `Prototype` is a typed zero value for reflection; `Value` returns the value assigned to `{{.Shop}}` for each request. `Init` is optional (save the instance context there if request-time code needs it). See `main.go`.
