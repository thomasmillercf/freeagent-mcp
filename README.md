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

73 tools by default (78 with sensitive tools on, 34 in read-only mode). Any
linked record (contact, project, task, user, category, bank account, invoice,
bill) can be given as an ID or a full URL; categories use nominal codes.

**Workflow tools**

| Tool | What it does |
|---|---|
| `needs_attention` | Review queue, unexplained transactions, open invoices and unbilled time, in one call |
| `approve_explanations` | Approve explanations FreeAgent marked for review |
| `explain_transaction` | Categorise a transaction, or match it to an invoice, bill or transfer |
| `create_timeslips` | Log time for several days at once |
| `create_invoice_draft` | Draft invoice from a project's unbilled timeslips (never sends) |
| `mark_invoice_sent` / `mark_invoice_draft` / `email_invoice` / `cancel_invoice` | Invoice status changes; preview unless `confirm` |

**Records** (generated from one table in `resources.go`): `list_*`, `get_*`,
`create_*`, `update_*` and `delete_*` (preview unless `confirm`) for contacts,
projects, tasks, expenses, bills, estimates and credit notes;
`transition_estimate` / `transition_credit_note`; users and bank accounts
(writes are sensitive); single bank transactions, explanations, timeslips
(plus `start_timer` / `stop_timer`) and invoices.

**Reports**: `profit_and_loss`, `balance_sheet`, `trial_balance`,
`tax_timeline`, `list_categories`, `get_company`, `list_bank_accounts`,
`list_bank_transactions`, `list_invoices`, and `freeagent_get` for any other
read-only endpoint. Pagination is followed automatically.

## Security

Text returned by FreeAgent (bank references, contact names, comments) can be
written by third parties, so it may contain instructions aimed at the model.
The server tells the model to treat it as data, and limits what such text could
achieve:

- Every tool is annotated read-only, write or destructive, so clients can ask
  before acting. Deletes, sending, emailing, cancelling and status changes
  return a preview and only run when repeated with `confirm=true`.
- **Sensitive tools are off** unless `FREEAGENT_ENABLE_SENSITIVE_TOOLS=true`:
  creating, changing or deleting users; creating or changing bank accounts;
  changing a contact's email; emailing an invoice anywhere other than the
  client's address on file.
- `FREEAGENT_READ_ONLY=true` registers only read-only tools.

Inspired in part by [samaxbytez/freeagent-mcp](https://github.com/samaxbytez/freeagent-mcp).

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
| `FREEAGENT_READ_ONLY` | `false` |
| `FREEAGENT_ENABLE_SENSITIVE_TOOLS` | `false` |

## Development

```
go test ./...
go vet ./...
```
