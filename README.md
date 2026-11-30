# freeagent-mcp

A small [MCP](https://modelcontextprotocol.io) server for one person's
[FreeAgent](https://www.freeagent.com) account, written in Go. Runs locally over stdio
(Claude Code) or remotely as a Claude custom connector.

## Setup

1. Create an app at <https://dev.freeagent.com> with redirect URL
   `http://localhost:8765/callback`.
2. Create `.env` in this folder:
   ```
   FREEAGENT_CLIENT_ID=...
   FREEAGENT_CLIENT_SECRET=...
   ```
3. Build and log in once:
   ```
   go build -o freeagent-mcp .
   ./freeagent-mcp login
   ```
   The token is saved to `~/.config/freeagent-mcp/token.json` and refreshed automatically.
4. Register with Claude Code:
   ```
   claude mcp add freeagent --scope user -- /path/to/freeagent-mcp
   ```

## Tools

| Tool | What it does |
|---|---|
| `get_company` | Company details and current user |
| `list_bank_accounts` | Bank accounts and balances |
| `list_bank_transactions` | Transactions for an account (e.g. `view=unexplained`) |
| `list_invoices` | Sales invoices |
| `list_bills` | Bills |
| `list_expenses` | Expense claims |
| `list_contacts` | Clients and suppliers |
| `profit_and_loss` | P&L summary for a date range |
| `balance_sheet` | Balance sheet as at a date |
| `freeagent_get` | Any other GET endpoint (projects, timeslips, VAT returns, …) |

Pagination is followed automatically (up to 10 pages of 100).

### Write tools

| Tool | What it does |
|---|---|
| `needs_attention` | Review queue, unexplained transactions, open invoices, unbilled time (read-only) |
| `approve_explanations` | Approve explanations FreeAgent marked for review |
| `explain_transaction` | Categorise a transaction, or match it to an invoice/bill/transfer |
| `delete_explanations` | Undo explanations (preview unless `confirm`) |
| `create_timeslips` / `update_timeslip` / `delete_timeslips` | Timesheets (delete previews unless `confirm`) |
| `create_invoice_draft` | Draft invoice from a project's unbilled timeslips. Never sends |
| `mark_invoice_sent` / `email_invoice` / `delete_invoice` | Preview unless `confirm`; drafts only |
| `mark_invoice_draft` | Undo mark-as-sent |

## Remote connector (Claude app)

`freeagent-mcp serve-http` serves MCP at `/mcp` with a built-in single-user OAuth
server (dynamic client registration limited to Claude's callback URLs, PKCE,
password login with lockout, rotating refresh tokens, hashed token storage).

Extra settings: `PUBLIC_URL` (https address), `CONNECTOR_PASSWORD` (16+ chars),
`LISTEN_ADDR` (`:8080`), `CONNECTOR_STATE_PATH`, `FREEAGENT_UPSTREAM` (send API
calls via a relay, e.g. `http://caddy:8097`).

`deploy/` holds an example container setup: a scratch image (`Dockerfile`), a
compose file with no route out (`compose.example.yml`) and `deploy.sh`, which
reads `DEPLOY_SSH`, `DEPLOY_DIR` and `PUBLIC_URL` from your `.env`.

Example Caddy config: the connector is only reachable by Anthropic's outbound
ranges (see Anthropic's "IP addresses" docs) and your LAN, except the password
page, and FreeAgent is reached through an internal relay:

```caddyfile
http://:8097 {                      # not published; internal networks only
    @api path /v2/*
    handle @api {
        reverse_proxy https://api.freeagent.com {
            header_up Host {upstream_hostport}
        }
    }
    respond 404
}

freeagent.example.com {
    @blocked {
        not path /authorize
        not remote_ip 160.79.104.0/21 153.61.208.0/20 192.168.0.0/16
    }
    respond @blocked 403
    reverse_proxy freeagent:8080
}
```

Then in Claude: Settings → Connectors → Add custom connector →
`https://freeagent.example.com/mcp`, and sign in with `CONNECTOR_PASSWORD`.

## Optional settings

| Variable | Default |
|---|---|
| `FREEAGENT_SANDBOX` | `false` — set `true` to use api.sandbox.freeagent.com |
| `FREEAGENT_TOKEN_PATH` | `~/.config/freeagent-mcp/token.json` |
| `FREEAGENT_REDIRECT_PORT` | `8765` |

## Development

```
go test ./...
go vet ./...
```
