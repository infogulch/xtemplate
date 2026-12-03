# Authz (Native ReBAC + HTMX)

Demonstrates `providers/dotauthz` enforcing fail-closed HTTP authorization alongside `.Authz.Can` keeping HTMX UI controls in sync with middleware rules:

- **Ops-only config (`config.json`)**: configures identity headers (`X-Remote-User`), trusted proxies (`127.0.0.1` / `::1`), user role assignments, and SQLite connection.
- **Template-colocated policy (`{{meta "authz" ...}}`)**: route rules live directly on each route in `templates/index.html`, while shared role hierarchy (`role admin member`) and static asset coverage (`public GET /assets/`) live in `templates/.authz.html`.
- **Build-time coverage verification**: `xtemplate check -f config.json` validates all `meta "authz"` syntax and verifies every registered route (including static assets) is covered without opening the database.
- **SQLite row-level ReBAC**: `DELETE /notes/{id}` allows `admin` OR the note's owner via `SELECT 1 FROM notes WHERE id = ? AND owner = ?`.
- **UI sync**: Delete buttons (`hx-delete="/notes/{{.id}}"`) are rendered only when `$.Authz.Can "DELETE" (printf "/notes/%v" .id)` is true.

## Run

```sh
mise run example-authz
# Validate authz rules and route coverage offline:
(cd examples/authz && xtemplate check -f config.json)
# Try as different users:
curl -H 'X-Remote-User: bob' http://localhost:9008/
curl -X DELETE -H 'X-Remote-User: bob' http://localhost:9008/notes/1   # 403
curl -X DELETE -H 'X-Remote-User: alice' http://localhost:9008/notes/2 # 200
```
