# Provider: `nats`

Package: [`providers/dotnats`](https://pkg.go.dev/github.com/infogulch/xtemplate/providers/dotnats) · Provider type: `"nats"` · Caddyfile module: `xtemplate.providers.nats`

Exposes a NATS client connection (and JetStream context) to templates for connecting to an external NATS server. Use [`bus`](bus.md) when you only need single-process topic fan-out without an external broker.

## Capabilities

`DotProvider`, `Initializer`, `Closer`.

## Configuration

| JSON field | Caddyfile block / key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"Nats"` → `.Nats`). |
| `nats_config.conn_options` | `conn_options { url <string> }` | `*nats.Options` | `nil` | Client connection options. In raw JSON, `nats.Options` fields have no `json` tags so field names are PascalCase (e.g. `"Url": "nats://127.0.0.1:4222"`). Zero `Timeout` defaults to `nats.DefaultTimeout`. Caddyfile `url` maps to `"Url"`. |
| *(Go only)* `JetStreamOptions` | — | `[]jetstream.JetStreamOpt` | `nil` | Optional JetStream client options passed to `jetstream.New`. |

### JSON

```json
{
  "type": "nats",
  "name": "Nats",
  "nats_config": {
    "conn_options": {
      "Url": "nats://127.0.0.1:4222"
    }
  }
}
```

### Caddyfile

```Caddyfile
provider nats Nats {
	conn_options {
		url nats://127.0.0.1:4222
	}
}
```

### Go

```go
dotnats.WithNats("Nats", connOpts, jsOpts)
// Or inject an existing *nats.Conn (e.g. shared across reloads or connected to a caller-managed embedded NATS server):
dotnats.WithNatsConn("Nats", conn, jsOpts)
```

## Template API (`*dotnats.DotNats`)

`DotNats` embeds `*nats.Conn` and `jetstream.JetStream` and provides string-friendly wrappers for templates:

| Method | Signature | Behavior |
|---|---|---|
| `Publish` | `(subject, message string) error` | Publishes `message` bytes to `subject`. |
| `Subscribe` | `(subject string) (<-chan *nats.Msg, error)` | Subscribes to `subject` and returns a buffered channel (capacity 16) of `*nats.Msg` for `{{range}}`. Unsubscribes and closes when the request context is cancelled; drops messages if the consumer falls behind. |
| `Request` | `(subject, data string, timeout ...time.Duration) (*nats.Msg, error)` | Sends a request/reply message on `subject` and returns the reply `*nats.Msg`. Default timeout is `5s`; pass at most one `time.Duration` override. |

All exported methods on `*nats.Conn` and `jetstream.JetStream` are also accessible directly on the dot field.

## Lifecycle and notes

- `Init` requires either an injected Go `Conn` (via `WithNatsConn`) or a non-nil `nats_config`.
- `Close` drains owned connections after in-flight requests finish; Go-injected `Conn` handles are left open.

## Example

```html
{{define "POST /notify"}}
{{$_ := .Nats.Publish "events.note" (.Req.FormValue "text")}}
ok
{{end}}

{{define "SSE /events"}}
{{range .Nats.Subscribe "events.>"}}
{{$.Flush.SendSSE .Subject (printf "%s" .Data)}}
{{end}}
{{end}}
```
