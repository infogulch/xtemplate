# Plugin: `bus`

Package: [`plugins/dotbus`](https://pkg.go.dev/github.com/infogulch/xtemplate/plugins/dotbus) · Plugin type: `"bus"` · Caddyfile module: `xtemplate.plugins.bus`

Process-local multi-producer, multi-consumer topic fan-out for SSE and live UI updates with no external broker. Use [`nats`](nats.md) instead when you need multi-process delivery, request/reply, or durable streams.

## Capabilities

`DotProvider`, `Initializer`, `Finalizer`, `Closer`, `Documenter`.

## Configuration

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"Bus"` → `.Bus`). |
| `buffer` | `buffer` | `int` | `16` | Per-subscriber channel capacity (`0` uses default `16`; negative values fail `Init`). |

### JSON

```json
{
  "type": "bus",
  "name": "Bus",
  "buffer": 16
}
```

### Caddyfile

```Caddyfile
plugin bus Bus {
	buffer 16
}
```

### Go

```go
dotbus.WithBus(dotbus.DotBusConfig{Name: "Bus", Buffer: 16}) // 0 uses DefaultBuffer (16)
```

## Template API (`*dotbus.DotBus`)

| Method | Signature | Behavior |
|---|---|---|
| `Publish` | `(topic, message string) (string, error)` | Delivers `message` to all current subscribers of `topic`. Non-blocking: slow subscribers whose buffer is full drop the message. |
| `Subscribe` | `(topic string) (<-chan string, error)` | Subscribes to `topic` and returns a receive-only channel for `{{range}}`. Automatically unsubscribes and closes when the request context is cancelled or the instance reloads/stops. |

## Lifecycle and notes

- Each instance reload creates a fresh bus; when the previous instance is retired, active subscriber channels are closed cleanly so SSE `{{range}}` loops terminate and in-flight requests drain.
- Delivery is best-effort and in-memory only — messages published while no subscriber is listening are not retained.
- When pairing `bus` with [`sql`](sql.md), call `{{$_ := .DB.Commit}}` **before** `.Bus.Publish` so subscribers re-querying the database immediately see the committed write. In SSE handlers that run an initial `.DB` query before subscribing, call `{{$_ := .DB.Commit}}` before entering `{{range}}` so the stream does not hold a SQL transaction open.
- SSE handlers flush `200 OK` + `Content-Type: text/event-stream` headers automatically before template execution, so subscribers establish connections immediately without needing a dummy handshake event. (If a client or test needs an explicit barrier confirming `.Bus.Subscribe` has registered, emit an initial frame right after `Subscribe`.)

## Example

```html
{{define "SSE /events"}}
{{range .Bus.Subscribe "messages"}}
{{$.Flush.SendSSE "message" .}}
{{end}}
{{end}}

{{define "POST /messages"}}
{{.Req.ParseForm}}
{{$_ := .Bus.Publish "messages" (.Req.FormValue "msg")}}
{{.Resp.SetStatus 204}}
{{end}}
```

Complete apps: [`examples/sse-chat`](../../../examples/sse-chat/), [`examples/datastar`](../../../examples/datastar/).
