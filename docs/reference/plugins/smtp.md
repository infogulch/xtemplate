# Plugin: `smtp`

Package: [`plugins/dotsmtp`](https://pkg.go.dev/github.com/infogulch/xtemplate/plugins/dotsmtp) · Plugin type: `"smtp"` · Caddyfile module: `xtemplate.plugins.smtp`

Exposes synchronous, send-only SMTP email delivery to templates. Body rendering stays with `.X.Template`; this provider only delivers rendered strings. There is no built-in queue — compose with [`nats`](nats.md) / JetStream if you need durable asynchronous delivery.

## Capabilities

`DotProvider`, `Initializer`, `Documenter`.

## Configuration

| JSON field | Caddyfile key | Type | Default | Notes |
|---|---|---|---|---|
| `name` | `<field>` token | `string` | *(required)* | Exported dot field name (e.g. `"Email"` → `.Email`). |
| `host` | `host` | `string` | *(required)* | SMTP server hostname. |
| `from` | `from` | `string` | *(required)* | Default RFC 5322 sender address (validated in `Init`; may be overridden per send). |
| `port` | `port` | `int` | `587` (`465` when `tls: "tls"`) | SMTP server port (`1`–`65535`). |
| `username` | `username` | `string` | `""` | SMTP auth username. |
| `password` | `password` | `string` | `""` | SMTP auth password. |
| `auth` | `auth` | `string` | auto | SASL mechanism: `"plain"`, `"login"`, `"cram-md5"`, `"none"`, or `""` (auto: `"plain"` if `username` is non-empty, else `"none"`). |
| `tls` | `tls` | `string` | `"starttls"` | Transport policy: `"starttls"` (mandatory STARTTLS, port 587), `"tls"` (implicit TLS, port 465), or `"none"`. |
| `helo` | `helo` | `string` | `os.Hostname()` | Explicit EHLO/HELO identity (useful inside containers). |
| `max_recipients` | `max_recipients` | `int` | `50` | Maximum total `To` + `Cc` + `Bcc` recipients per send. |
| `max_message_bytes` | `max_message_bytes` | `int64` | `1048576` (1 MiB) | Maximum `len(html) + len(text)` bytes per send. |
| `send_timeout` | `send_timeout` | duration string | `"30s"` | Bounds a single dial + send. JSON accepts Go duration **strings** only (e.g. `"30s"`), never numeric nanoseconds. |

### JSON

```json
{
  "type": "smtp",
  "name": "Email",
  "host": "smtp.example.com",
  "port": 587,
  "from": "noreply@example.com",
  "username": "smtp-user",
  "password": "smtp-pass",
  "tls": "starttls",
  "send_timeout": "30s"
}
```

### Caddyfile

```Caddyfile
plugin smtp Email {
	host         smtp.example.com
	port         587
	from         noreply@example.com
	username     smtp-user
	password     smtp-pass
	tls          starttls
	send_timeout 30s
}
```

### Go

```go
dotsmtp.WithSMTP(dotsmtp.DotSMTPConfig{
	Name: "Email",
	Host: "smtp.example.com",
	From: "noreply@example.com",
})
```

## Template API (`*dotsmtp.DotSMTP`)

| Method | Signature | Behavior |
|---|---|---|
| `Send` | `(to any, subject string, body any, extra ...map[string]any) (string, error)` | Sends one HTML email synchronously (bounded by `send_timeout` and request context) and returns the generated `Message-ID`. |

### `Send` arguments

- `to`: a single RFC 5322 address string (display-name form allowed) or a `[]string` / `[]any` list of address strings. Recipients are **not** split on commas.
- `subject`: `Subject` header string.
- `body`: HTML body (`string` or `template.HTML` as returned by `.X.Template`).
- `extra`: optional single `map[string]any` (built with `dict` in templates). Supported keys:
  - `"cc"` — single address or list (same rules as `to`)
  - `"bcc"` — single address or list (same rules as `to`)
  - `"from"` — string overriding default `from`
  - `"replyTo"` — string `Reply-To` address
  - `"text"` — string plaintext alternative part
  - Unknown keys and wrong value types return an error.

## Lifecycle and notes

- `Init` validates settings and constructs the client without dialing; each `Send` dials a fresh connection so idle sockets do not go stale.
- Cancelling the HTTP request aborts an in-flight `Send`.

## Example

```html
{{define "POST /invite"}}
{{$to := .Req.FormValue "email"}}
{{$body := .X.Template "./.invite-email.html" .}}
{{$msgID := .Email.Send $to "You're invited" $body (dict "text" "Open the app to accept your invite.")}}
Sent ({{$msgID}})
{{end}}
```
