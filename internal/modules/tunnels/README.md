# Tunnels module

Public Gradio tunnels for local projects: one loopback port,
one temporary `https://<random>.gradio.live` URL, so a dev
server on this machine can be reviewed from a browser
anywhere. Pure Go, no downloaded binary — the same
`internal/gradio` client the MCP server module uses for its
own tunnel (the two modules never import each other; either
can be deleted without breaking the other).

- `/tunnel-start <port> [label]` exposes `127.0.0.1:<port>`
  and opens the `/tunnels` dialog on it. The label defaults
  to `localhost:<port>`. Starting a port that is already up
  reports the existing tunnel instead of minting a second
  URL to the same app.
- `/tunnels` lists every tunnel: label, port, public host,
  status (`starting` / `up` / `unknown` / `not running`),
  last check and latency (absent — shown as `—` — until
  health checks land). Enter copies a live tunnel's URL
  (OSC52, with a clip.exe fallback on Windows) or re-raises
  a saved one; `x` stops the selected tunnel; Esc closes
  only the dialog. With no tunnels it shows how to start
  one, not an error.
- `/tunnel-stop <id-or-label>` stops a tunnel.

Explicit start only: nothing auto-raises on startup or on
`/start-mcp`, and `/stop-mcp` does not stop project tunnels
(the MCP server's own tunnel is separate and dies with it).
The target is always `127.0.0.1:<port>` — never a LAN
address or hostname.

**Anyone with a tunnel URL can reach that local port.** The
URL is the only barrier; the app's own auth, if it has any,
still applies, and a dev server without auth is public to
anyone who has the URL. Treat it like a password and stop
the tunnel when done. The URL changes on every reconnect
and expires in 72 h–7 d; it dies with the process. This is
Gradio's free share infrastructure used off-label: Hugging
Face can change, rate-limit or block it.

Only configs persist: `settings.json` under
`"tunnels": [{"label": "my-site", "port": 5173}]`, written
atomically with every other key preserved. Stopping a
tunnel explicitly (`/tunnel-stop`, `x`) removes its config.
Disabling the module in `/modules` or quitting gopencode
stops every tunnel but keeps the configs: after a relaunch
they show muted in `/tunnels` ("not running — press Enter
to raise") and re-raising is one keypress. Nothing is
re-raised automatically.

Removing the module — delete `internal/modules/tunnels/`
plus its line in `internal/modules/all.go` — removes
`/tunnels`, `/tunnel-start` and `/tunnel-stop` with it.
