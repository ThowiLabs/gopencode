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
- Connected MCP clients get the same manager as tools on
  the existing MCP server (through the host seam — the two
  modules never import each other): `tunnel_start {port,
  label?}` returns the record (`id`, `label`, `local_port`,
  `public_url`, `status` `starting`/`up`/`unknown`/`not
  running`, `created_at`, `uptime_s`, `started_by`; no
  last-check or latency until health checks land — status
  is the tunnel client's state only, never faked),
  `tunnel_list`, `tunnel_stop {id}`, `tunnel_status {id}`.
  Shared/global ownership: any connected client may list,
  stop or check any tunnel; an unknown or stopped id is
  `unknown tunnel`, indistinguishable from never-existing.
  Strict argument decoding, like the server's own tools.

Explicit start only: nothing auto-raises on startup or on
`/start-mcp`, `/stop-mcp` does not stop project tunnels
(the MCP server's own tunnel is separate and dies with it),
and rotating the MCP token does not stop them either. The
target is always `127.0.0.1:<port>` — never a LAN address
or hostname. At most 8 tunnels run at once; starting an
already-tunnelled port returns the existing tunnel instead
of a second URL; a port another gopencode module listens
on (the MCP server's listener) is refused, so a tunnel
never publishes another module's endpoint outside its
management. Every start/stop leaves a green trace row in
the active tab naming the actor (the client name, or
`user`), a URL landing or dropping traces once, and the
strip summarizes the tunnels that are up — label and
public host only, never the full URL.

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
`/tunnels`, `/tunnel-start`, `/tunnel-stop` and the four
tunnel tools with it; the MCP server keeps working, and
deleting the MCP server instead leaves this module working
(slash commands only).
