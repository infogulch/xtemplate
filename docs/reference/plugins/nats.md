# Plugin: `nats`

Package: [`plugins/dotnats`](https://pkg.go.dev/github.com/infogulch/xtemplate/plugins/dotnats) · Plugin type: `"nats"` · Caddyfile module: `xtemplate.plugins.nats`

Exposes a NATS client connection (and JetStream context) to templates for connecting to an external NATS server. Use [`bus`](bus.md) when you only need single-process topic fan-out without an external broker.

## Capabilities

`DotProvider`, `Initializer`, `Finalizer`, `Closer`, `Documenter`.

## Configuration

| JSON field | Caddyfile block / key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"Nats"` → `.Nats`). |
| `conn_options` | `conn_options { url <string> }` | `*nats.Options` | `nil` | Client connection options seeded onto `nats.GetDefaultOptions()`. In raw JSON, `nats.Options` fields have no `json` tags so field names are PascalCase (e.g. `"Url": "nats://127.0.0.1:4222"`). Caddyfile `url` maps to `"Url"`. |
| *(Go only)* `Conn` | — | `*nats.Conn` | `nil` | Pre-connected NATS client (not drained/closed when the instance retires). |
| *(Go only)* `JetStreamOptions` | — | `[]jetstream.JetStreamOpt` | `nil` | Optional JetStream client options passed to `jetstream.New`. |

### JSON

```json
{
  "type": "nats",
  "name": "Nats",
  "conn_options": {
    "Url": "nats://127.0.0.1:4222"
  }
}
```

### Caddyfile

```Caddyfile
plugin nats Nats {
	conn_options {
		url nats://127.0.0.1:4222
	}
}
```

### Go

```go
dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats", ConnOptions: connOpts, JetStreamOptions: jsOpts})
// Or inject an existing *nats.Conn (e.g. shared across reloads or connected to a caller-managed embedded NATS server):
dotnats.WithNATS(dotnats.DotNATSConfig{Name: "Nats", Conn: conn, JetStreamOptions: jsOpts})
```

## Template API (`*dotnats.DotNATS`)

`DotNATS` provides safe template wrappers for NATS without exposing destructive connection methods (`Close`/`Drain`):

| Method | Signature | Behavior |
|---|---|---|
| `Publish` | `(subject, message string) (string, error)` | Publishes `message` bytes to `subject`. |
| `Subscribe` | `(subject string) (<-chan *nats.Msg, error)` | Subscribes to `subject` and returns a buffered channel (capacity 16) of `*nats.Msg` for `{{range}}`. Unsubscribes and closes when the request context cancels, the instance reloads/shuts down, or template execution ends; drops messages if the consumer falls behind. |
| `Request` | `(subject, data string, timeout ...time.Duration) (*nats.Msg, error)` | Sends a request/reply message on `subject` bound to the request context and returns the reply `*nats.Msg`. Default timeout is `5s`; pass at most one positive `time.Duration` override. |
| `JetStream` | `() SafeJetStream` | Returns the safe JetStream handle (`Publish`, `Stream`, `Consumer`, `KeyValue`, `ObjectStore`, etc.) without exposing raw `Conn()`. |

## Lifecycle and notes

- `Init` requires either an injected Go `Conn` or non-nil `conn_options`.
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
