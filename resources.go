package main

// Table-driven coverage of FreeAgent record types. Each entry generates
// list_*, get_*, create_*, update_* and delete_* tools as configured, so adding
// a record type is one table row rather than five hand-written tools.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// linkFields maps body fields that hold a FreeAgent URL to their collection,
// so callers may pass a bare ID (or nominal code for categories).
var linkFields = map[string]string{
	"contact": "contacts", "project": "projects", "user": "users", "task": "tasks",
	"category": "categories", "bank_account": "bank_accounts", "invoice": "invoices",
	"bill": "bills", "paid_invoice": "invoices", "paid_bill": "bills", "paid_user": "users",
	"transfer_bank_account": "bank_accounts", "bank_transaction": "bank_transactions",
}

// expandLinks turns IDs into URLs for known link fields, recursively.
func (c *Client) expandLinks(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if coll, ok := linkFields[k]; ok {
				switch s := val.(type) {
				case string:
					out[k] = c.URL(coll, s)
					continue
				case float64:
					out[k] = c.URL(coll, fmt.Sprint(int64(s)))
					continue
				}
			}
			out[k] = c.expandLinks(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = c.expandLinks(val)
		}
		return out
	}
	return v
}

type resource struct {
	path     string // API collection, e.g. "contacts"
	singular string // JSON root and tool suffix, e.g. "contact"
	label    string // human name, e.g. "contact"

	listFilters string // which ListArgs fields apply (documentation)
	fields      string // create/update field guide (documentation)

	list, get, create, update, del bool

	sensitiveCreate, sensitiveUpdate, sensitiveDelete bool
	// fields refused on update unless sensitive tools are enabled
	sensitiveUpdateFields []string

	transitions []string // e.g. mark_as_sent
}

var resources = []resource{
	{path: "contacts", singular: "contact", label: "contact (client or supplier)",
		listFilters: "view (all, active, clients, suppliers, active_projects, completed_projects, open_clients, open_suppliers, hidden), sort",
		fields:      "organisation_name or first_name+last_name (required), email, phone_number, address1, town, region, postcode, country, default_payment_terms_in_days, charge_sales_tax (Always/Never/Auto), sales_tax_registration_number",
		list:        true, get: true, create: true, update: true, del: true,
		sensitiveUpdateFields: []string{"email", "billing_email"}},
	{path: "projects", singular: "project", label: "project",
		listFilters: "view (active, completed, cancelled, hidden), contact, sort",
		fields:      "contact (required), name (required), status (Active/Completed/Cancelled/Hidden, required), currency (required), budget_units (Hours/Days/Monetary, required), budget (required, 0 for none), normal_billing_rate, billing_period (hour/day/week/month/year), hours_per_day, starts_on, ends_on",
		list:        true, get: true, create: true, update: true, del: true},
	{path: "tasks", singular: "task", label: "project task",
		listFilters: "project, view (all, active, completed, hidden)",
		fields:      "create needs project (pass as `project` in fields); name (required), is_billable, billing_rate, billing_period (hour/day/...), status (Active/Completed/Hidden)",
		list:        true, get: true, create: true, update: true, del: true},
	{path: "expenses", singular: "expense", label: "expense claim",
		listFilters: "view (recent, recurring), from_date, to_date, project",
		fields:      "user (required, default you), category (nominal code, required), dated_on (required), gross_value (required; negative = money you spent), description, currency, sales_tax_rate, project, rebill_type (cost/markup/price)",
		list:        true, get: true, create: true, update: true, del: true},
	{path: "bills", singular: "bill", label: "bill (purchase invoice)",
		listFilters: "view (all, open, overdue, open_or_overdue, paid, recurring), from_date, to_date, contact, project",
		fields:      "contact (required), reference (required), dated_on (required), due_on (required), currency, comments, bill_items: [{category (nominal code), description, total_value, sales_tax_rate}]",
		list:        true, get: true, create: true, update: true, del: true},
	{path: "estimates", singular: "estimate", label: "estimate (quote)",
		listFilters: "view (all, recent, draft, non_draft, sent, approved, rejected, invoiced), from_date, to_date, contact, project",
		fields:      "contact (required), dated_on (required), currency (required), estimate_type (Estimate/Quote/Proposal), reference, project, notes, estimate_items: [{item_type (Hours/Days/Services/...), quantity, price, description}]",
		list:        true, get: true, create: true, update: true, del: true,
		transitions: []string{"mark_as_sent", "mark_as_draft", "mark_as_approved", "mark_as_rejected"}},
	{path: "credit_notes", singular: "credit_note", label: "credit note",
		listFilters: "view (all, recent_open_or_overdue, open, overdue, draft, refunded), from_date, to_date, contact, project",
		fields:      "contact (required), dated_on (required), currency, reference, credit_note_items: [{item_type, quantity, price, description}]",
		list:        true, get: true, create: true, update: true, del: true,
		transitions: []string{"mark_as_sent", "mark_as_draft"}},
	{path: "users", singular: "user", label: "user (person with access to the account)",
		listFilters: "view (all, staff, active_staff, advisors, active_advisors)",
		fields:      "email, first_name, last_name, role, permission_level (0-8)",
		list:        true, get: true, create: true, update: true, del: true,
		sensitiveCreate: true, sensitiveUpdate: true, sensitiveDelete: true},
	{path: "bank_accounts", singular: "bank_account", label: "bank account",
		fields: "name, bank_name, type (StandardBankAccount/CreditCardAccount/PaypalAccount), currency, opening_balance, is_primary, account_number, sort_code, iban, bic",
		get:    true, create: true, update: true,
		sensitiveCreate: true, sensitiveUpdate: true},
	{path: "bank_transactions", singular: "bank_transaction", label: "bank transaction (with its explanations)", get: true},
	{path: "bank_transaction_explanations", singular: "bank_transaction_explanation", label: "bank transaction explanation",
		listFilters: "bank_account (required), from_date, to_date",
		fields:      "category, description, gross_value, dated_on, sales_tax_rate, project, marked_for_review (false approves it), paid_invoice, paid_bill, transfer_bank_account",
		list:        true, get: true, update: true},
	{path: "timeslips", singular: "timeslip", label: "timeslip",
		listFilters: "view (all, unbilled, running), from_date, to_date, project, user, task",
		list:        true, get: true},
	{path: "invoices", singular: "invoice", label: "invoice",
		fields: "dated_on, payment_terms_in_days, reference, comments, po_reference, invoice_items: [{item_type, quantity, price, description}] (include an item's id to change it, or id + _destroy: 1 to remove it)",
		get:    true, update: true},
}

type ListArgs struct {
	View        string `json:"view,omitempty"`
	FromDate    string `json:"from_date,omitempty" jsonschema:"YYYY-MM-DD"`
	ToDate      string `json:"to_date,omitempty" jsonschema:"YYYY-MM-DD"`
	Contact     string `json:"contact,omitempty" jsonschema:"contact ID or URL"`
	Project     string `json:"project,omitempty" jsonschema:"project ID or URL"`
	User        string `json:"user,omitempty" jsonschema:"user ID or URL"`
	Task        string `json:"task,omitempty" jsonschema:"task ID or URL"`
	BankAccount string `json:"bank_account,omitempty" jsonschema:"bank account ID or URL"`
	Sort        string `json:"sort,omitempty"`
}

type GetArgs struct {
	ID string `json:"id" jsonschema:"ID or URL"`
}

type CreateArgs struct {
	Fields map[string]any `json:"fields" jsonschema:"the record's fields (see tool description); IDs are accepted for linked records"`
}

type UpdateArgs struct {
	ID     string         `json:"id" jsonschema:"ID or URL"`
	Fields map[string]any `json:"fields" jsonschema:"only the fields to change"`
}

type TransitionArgs struct {
	ID         string `json:"id" jsonschema:"ID or URL"`
	Transition string `json:"transition"`
	Confirm    bool   `json:"confirm,omitempty" jsonschema:"must be true to do it; otherwise a preview is returned"`
}

var destructive = &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(false)}

func registerResources(s *mcp.Server, c *Client, p Policy) {
	me := &meCache{}
	for _, r := range resources {
		r := r
		if r.list {
			addTool(s, p, false, &mcp.Tool{
				Name:        "list_" + r.path,
				Description: "List " + r.label + "s. Filters: " + r.listFilters + ". Pagination is followed automatically.",
				Annotations: ro,
			}, func(ctx context.Context, _ *mcp.CallToolRequest, a ListArgs) (*mcp.CallToolResult, any, error) {
				params := map[string]string{
					"view": a.View, "from_date": a.FromDate, "to_date": a.ToDate, "sort": a.Sort,
					"contact": c.URL("contacts", a.Contact), "project": c.URL("projects", a.Project),
					"user": c.URL("users", a.User), "task": c.URL("tasks", a.Task),
					"bank_account": c.URL("bank_accounts", a.BankAccount),
				}
				res, err := c.Get(ctx, "/"+r.path, params)
				if err != nil {
					return nil, nil, err
				}
				return jsonResult(res)
			})
		}
		if r.get {
			addTool(s, p, false, &mcp.Tool{
				Name:        "get_" + r.singular,
				Description: "Get one " + r.label + " by ID or URL.",
				Annotations: ro,
			}, func(ctx context.Context, _ *mcp.CallToolRequest, a GetArgs) (*mcp.CallToolResult, any, error) {
				u := c.URL(r.path, a.ID)
				if r.path == "invoices" {
					u += "?nested_invoice_items=true"
				}
				res, err := c.GetOne(ctx, u)
				if err != nil {
					return nil, nil, err
				}
				return jsonResult(res)
			})
		}
		if r.create {
			addTool(s, p, r.sensitiveCreate, &mcp.Tool{
				Name:        "create_" + r.singular,
				Description: "Create a " + r.label + ". Fields: " + r.fields + ".",
				Annotations: writeSafe,
			}, func(ctx context.Context, _ *mcp.CallToolRequest, a CreateArgs) (*mcp.CallToolResult, any, error) {
				if len(a.Fields) == 0 {
					return nil, nil, errors.New("fields is empty")
				}
				if r.path == "expenses" && a.Fields["user"] == nil {
					u, err := me.get(ctx, c)
					if err != nil {
						return nil, nil, err
					}
					a.Fields["user"] = u
				}
				path := "/" + r.path
				if r.path == "tasks" {
					// FreeAgent takes a new task's project as a query parameter.
					proj, _ := a.Fields["project"].(string)
					if proj == "" {
						return nil, nil, errors.New("fields.project is required for a task")
					}
					delete(a.Fields, "project")
					path += "?project=" + url.QueryEscape(c.URL("projects", proj))
				}
				body := map[string]any{r.singular: c.expandLinks(a.Fields)}
				res, err := c.Send(ctx, http.MethodPost, path, body)
				if err != nil {
					return nil, nil, err
				}
				return jsonResult(res)
			})
		}
		if r.update {
			addTool(s, p, r.sensitiveUpdate, &mcp.Tool{
				Name:        "update_" + r.singular,
				Description: "Change fields on a " + r.label + ". Fields: " + r.fields + ".",
				Annotations: destructive,
			}, func(ctx context.Context, _ *mcp.CallToolRequest, a UpdateArgs) (*mcp.CallToolResult, any, error) {
				if len(a.Fields) == 0 {
					return nil, nil, errors.New("fields is empty")
				}
				if !p.AllowSensitive {
					for _, f := range r.sensitiveUpdateFields {
						if _, ok := a.Fields[f]; ok {
							return nil, nil, fmt.Errorf("changing %s is disabled (set FREEAGENT_ENABLE_SENSITIVE_TOOLS=true to allow): it would redirect FreeAgent's own emails", f)
						}
					}
				}
				body := map[string]any{r.singular: c.expandLinks(a.Fields)}
				res, err := c.Send(ctx, http.MethodPut, c.URL(r.path, a.ID), body)
				if err != nil {
					return nil, nil, err
				}
				return jsonResult(res)
			})
		}
		if r.del {
			addTool(s, p, r.sensitiveDelete, &mcp.Tool{
				Name:        "delete_" + r.path,
				Description: "Delete " + r.label + "s. Returns a preview unless confirm=true.",
				Annotations: destructive,
			}, func(ctx context.Context, _ *mcp.CallToolRequest, a DeleteArgs) (*mcp.CallToolResult, any, error) {
				return deleteMany(ctx, c, r.path, r.singular, a)
			})
		}
		if len(r.transitions) > 0 {
			addTool(s, p, false, &mcp.Tool{
				Name:        "transition_" + r.singular,
				Description: "Change a " + r.label + "'s status. transition: " + strings.Join(r.transitions, ", ") + ". Returns a preview unless confirm=true.",
				Annotations: destructive,
			}, func(ctx context.Context, _ *mcp.CallToolRequest, a TransitionArgs) (*mcp.CallToolResult, any, error) {
				if !containsStr(r.transitions, a.Transition) {
					return nil, nil, fmt.Errorf("transition must be one of %s", strings.Join(r.transitions, ", "))
				}
				u := c.URL(r.path, a.ID)
				if !a.Confirm {
					cur, err := c.GetOne(ctx, u)
					if err != nil {
						return nil, nil, err
					}
					return preview(a.Transition+" "+r.label, cur[r.singular])
				}
				if _, err := c.Send(ctx, http.MethodPut, u+"/transitions/"+a.Transition, nil); err != nil {
					return nil, nil, err
				}
				res, err := c.GetOne(ctx, u)
				if err != nil {
					return nil, nil, err
				}
				return jsonResult(res)
			})
		}
	}

	// ---- extras that don't fit the table ----

	addTool(s, p, false, &mcp.Tool{
		Name:        "list_categories",
		Description: "List accounting categories (income, cost of sales, admin expenses, general) with their nominal codes, for explaining transactions and expenses.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, any, error) {
		res, err := c.GetOne(ctx, "/categories")
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "start_timer",
		Description: "Start the timer on a timeslip.",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a GetArgs) (*mcp.CallToolResult, any, error) {
		res, err := c.Send(ctx, http.MethodPost, c.URL("timeslips", a.ID)+"/timer", nil)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})
	addTool(s, p, false, &mcp.Tool{
		Name:        "stop_timer",
		Description: "Stop the running timer on a timeslip (its hours are updated).",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a GetArgs) (*mcp.CallToolResult, any, error) {
		res, err := c.Send(ctx, http.MethodDelete, c.URL("timeslips", a.ID)+"/timer", nil)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "cancel_invoice",
		Description: "Cancel (write off) a sent invoice. Returns a preview unless confirm=true.",
		Annotations: destructive,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a InvoiceActionArgs) (*mcp.CallToolResult, any, error) {
		inv, err := c.invoice(ctx, a.Invoice)
		if err != nil {
			return nil, nil, err
		}
		if !a.Confirm {
			return preview("cancel invoice", invoiceSummary(inv))
		}
		if _, err := c.Send(ctx, http.MethodPut, str(inv, "url")+"/transitions/mark_as_cancelled", nil); err != nil {
			return nil, nil, err
		}
		inv, _ = c.invoice(ctx, a.Invoice)
		return jsonResult(invoiceSummary(inv))
	})

	for _, rep := range []struct{ name, path, desc string }{
		{"trial_balance", "/accounting/trial_balance/summary", "Trial balance summary (optional from_date/to_date)."},
		{"tax_timeline", "/company/tax_timeline", "Upcoming tax deadlines and amounts (VAT, corporation tax, self assessment, payroll)."},
	} {
		rep := rep
		addTool(s, p, false, &mcp.Tool{Name: rep.name, Description: rep.desc, Annotations: ro},
			func(ctx context.Context, _ *mcp.CallToolRequest, a DateRange) (*mcp.CallToolResult, any, error) {
				res, err := c.Get(ctx, rep.path, map[string]string{"from_date": a.FromDate, "to_date": a.ToDate})
				if err != nil {
					return nil, nil, err
				}
				return jsonResult(res)
			})
	}
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
