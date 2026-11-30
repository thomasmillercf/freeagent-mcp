package main

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// All tools are read-only: the client only ever issues GET requests.

type DateRange struct {
	FromDate string `json:"from_date,omitempty" jsonschema:"start date YYYY-MM-DD (optional)"`
	ToDate   string `json:"to_date,omitempty" jsonschema:"end date YYYY-MM-DD (optional)"`
}

type NoArgs struct{}

type BankTxArgs struct {
	BankAccount string `json:"bank_account" jsonschema:"bank account ID or full URL (get these from list_bank_accounts)"`
	View        string `json:"view,omitempty" jsonschema:"one of: all, unexplained, explained, manual, imported, marked_for_review (default all)"`
	DateRange
}

type ViewDateArgs struct {
	View string `json:"view,omitempty" jsonschema:"optional FreeAgent view filter (see tool description for allowed values)"`
	DateRange
}

type ContactArgs struct {
	View string `json:"view,omitempty" jsonschema:"one of: all, active, clients, suppliers, active_projects, completed_projects, open_clients, open_suppliers, hidden (default active)"`
}

type AsAtArgs struct {
	AsAtDate string `json:"as_at_date,omitempty" jsonschema:"date YYYY-MM-DD (optional, defaults to today)"`
}

type RawGetArgs struct {
	Path  string            `json:"path" jsonschema:"API path relative to /v2, e.g. /projects or /users/me or /accounting/transactions"`
	Query map[string]string `json:"query,omitempty" jsonschema:"optional query string parameters"`
}

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func registerTools(s *mcp.Server, c *Client) {
	get := func(ctx context.Context, path string, params map[string]string) (*mcp.CallToolResult, any, error) {
		res, err := c.Get(ctx, path, params)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_company",
		Annotations: ro,
		Description: "Get the FreeAgent company details (name, type, accounting year end, VAT status) and the current user.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, any, error) {
		company, err := c.Get(ctx, "/company", nil)
		if err != nil {
			return nil, nil, err
		}
		me, err := c.Get(ctx, "/users/me", nil)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"company": company.Data["company"], "user": me.Data["user"]})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_bank_accounts",
		Annotations: ro,
		Description: "List all bank accounts with current balances.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/bank_accounts", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_bank_transactions",
		Annotations: ro,
		Description: "List transactions for one bank account. Use view=unexplained to see what still needs explaining.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a BankTxArgs) (*mcp.CallToolResult, any, error) {
		acct := a.BankAccount
		if !strings.HasPrefix(acct, "http") {
			acct = c.BaseURL + "/bank_accounts/" + acct
		}
		return get(ctx, "/bank_transactions", map[string]string{
			"bank_account": acct, "view": a.View, "from_date": a.FromDate, "to_date": a.ToDate,
		})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_invoices",
		Annotations: ro,
		Description: "List sales invoices. view: all, recent_open_or_overdue, open, overdue, open_or_overdue, draft, scheduled_to_email, last_N_months (e.g. last_3_months).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a ViewDateArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/invoices", map[string]string{"view": a.View, "from_date": a.FromDate, "to_date": a.ToDate})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_bills",
		Annotations: ro,
		Description: "List bills (purchases). view: all, open, overdue, open_or_overdue, paid, recurring.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a ViewDateArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/bills", map[string]string{"view": a.View, "from_date": a.FromDate, "to_date": a.ToDate})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_expenses",
		Annotations: ro,
		Description: "List expense claims. view: recent, recurring.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a ViewDateArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/expenses", map[string]string{"view": a.View, "from_date": a.FromDate, "to_date": a.ToDate})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_contacts",
		Annotations: ro,
		Description: "List contacts (clients and suppliers).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a ContactArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/contacts", map[string]string{"view": a.View})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "profit_and_loss",
		Annotations: ro,
		Description: "Profit and loss summary for a date range (defaults to the current accounting year to date).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a DateRange) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/accounting/profit_and_loss/summary", map[string]string{"from_date": a.FromDate, "to_date": a.ToDate})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "balance_sheet",
		Annotations: ro,
		Description: "Balance sheet as at a date.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a AsAtArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, "/accounting/balance_sheet", map[string]string{"as_at_date": a.AsAtDate})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "freeagent_get",
		Annotations: ro,
		Description: "Read-only GET of any FreeAgent API v2 endpoint not covered by the other tools, " +
			"e.g. /projects, /timeslips, /estimates, /categories, /accounting/trial_balance/summary, " +
			"/accounting/transactions, /vat_returns, /corporation_tax_returns, /users/me. " +
			"Pagination is followed automatically.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a RawGetArgs) (*mcp.CallToolResult, any, error) {
		return get(ctx, a.Path, a.Query)
	})
}
