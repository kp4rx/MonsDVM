# Virtual OLED mirror

Until version 0.11 the dashboard showed a live copy of the OLED display. Version 1.0 left it out, because hardly
anybody needs it and every open page got each new picture. The code is kept here in case it is wanted again. Nothing in
this folder is built.

| File | Where it was |
|---|---|
| `oled.html` | `internal/web/static/index.html`, first card in `.mid-grid` |
| `oled.css` | `internal/web/static/app.css`; `.mid-grid` had `grid-template-columns: auto minmax(0, 1fr)` and `align-items: start`, and one column below 1080 px |
| `oled.js` | `internal/web/static/app.js` |
| `oled.go.txt` | `internal/web/server.go`, `internal/engine/engine.go` and `internal/display/oled.go`, as marked |

To bring it back, copy the parts to these places. `OLED.Snapshot` and `OLED.OnChange` still exist in `internal/display`
(tests use them), and the status still has `oled_enabled` and `oled_type`. `/api/oled` needs a login: do not add it to
`publicPaths` or `remoteRoutes`, since the picture shows who is talking. The complete old state is in Git at version
0.11.6 (commit 397ebc3).
