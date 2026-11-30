package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Write tools. Safety rules:
//   - invoices are only ever created as drafts;
//   - sending/emailing an invoice and every delete return a preview unless
//     called with confirm=true;
//   - everything else (approve, explain, timeslips) runs directly, relying on
//     the client's own per-call approval prompt.

func boolPtr(b bool) *bool { return &b }

var (
	ro          = &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(false)}
	writeSafe   = &mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)}
	writeDanger = &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)}
)

// ---------- helpers ----------

type meCache struct {
	mu  sync.Mutex
	url string
}

func (m *meCache) get(ctx context.Context, c *Client) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.url != "" {
		return m.url, nil
	}
	r, err := c.GetOne(ctx, "/users/me")
	if err != nil {
		return "", err
	}
	m.url = str(obj(r, "user"), "url")
	if m.url == "" {
		return "", errors.New("could not determine current user")
	}
	return m.url, nil
}

func str(m map[string]any, k string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func obj(m map[string]any, k string) map[string]any {
	o, _ := m[k].(map[string]any)
	return o
}

func preview(action string, details any) (*mcp.CallToolResult, any, error) {
	return jsonResult(map[string]any{
		"preview_only": true,
		"action":       action,
		"details":      details,
		"next_step":    "Nothing has been changed. Show this to the user and, if they agree, call this tool again with confirm=true.",
	})
}

func invoiceSummary(inv map[string]any) map[string]any {
	items := []map[string]any{}
	if list, ok := inv["invoice_items"].([]any); ok {
		for _, it := range list {
			if m, ok := it.(map[string]any); ok {
				items = append(items, map[string]any{
					"description": m["description"], "item_type": m["item_type"],
					"quantity": m["quantity"], "price": m["price"],
				})
			}
		}
	}
	return map[string]any{
		"id": IDOf(str(inv, "url")), "url": inv["url"], "reference": inv["reference"],
		"status": inv["status"], "dated_on": inv["dated_on"], "due_on": inv["due_on"],
		"contact_name": inv["contact_name"], "currency": inv["currency"],
		"net_value": inv["net_value"], "sales_tax_value": inv["sales_tax_value"],
		"total_value": inv["total_value"], "invoice_items": items,
	}
}

func (c *Client) invoice(ctx context.Context, idOrURL string) (map[string]any, error) {
	r, err := c.GetOne(ctx, c.URL("invoices", idOrURL)+"?nested_invoice_items=true")
	if err != nil {
		// resolve() rejects the query string in some forms; fall back.
		r, err = c.GetOne(ctx, c.URL("invoices", idOrURL))
		if err != nil {
			return nil, err
		}
	}
	inv := obj(r, "invoice")
	if inv == nil {
		return nil, errors.New("invoice not found")
	}
	return inv, nil
}

// ---------- argument types ----------

type ApproveArgs struct {
	ExplanationIDs []string `json:"explanation_ids" jsonschema:"IDs or URLs of bank transaction explanations that are marked for review (from needs_attention)"`
}

type ExplainArgs struct {
	BankTransaction     string `json:"bank_transaction" jsonschema:"bank transaction ID or URL"`
	Category            string `json:"category,omitempty" jsonschema:"category nominal code (e.g. 285) or URL; see freeagent_get /categories. Not needed for invoice/bill payments or transfers"`
	Description         string `json:"description,omitempty" jsonschema:"explanation description"`
	GrossValue          string `json:"gross_value,omitempty" jsonschema:"amount to explain (negative for money out); defaults to the transaction's unexplained amount"`
	DatedOn             string `json:"dated_on,omitempty" jsonschema:"YYYY-MM-DD; defaults to the transaction date"`
	PaidInvoice         string `json:"paid_invoice,omitempty" jsonschema:"invoice ID/URL if this is a customer payment"`
	PaidBill            string `json:"paid_bill,omitempty" jsonschema:"bill ID/URL if this is a bill payment"`
	TransferBankAccount string `json:"transfer_bank_account,omitempty" jsonschema:"bank account ID/URL if this is a transfer between your accounts"`
	SalesTaxRate        string `json:"sales_tax_rate,omitempty" jsonschema:"VAT rate percent, e.g. 20 or 0"`
	Project             string `json:"project,omitempty" jsonschema:"optional project ID/URL"`
}

type DeleteArgs struct {
	IDs     []string `json:"ids" jsonschema:"IDs or URLs to delete"`
	Confirm bool     `json:"confirm,omitempty" jsonschema:"must be true to actually delete; otherwise a preview is returned"`
}

type TimeslipEntry struct {
	DatedOn string  `json:"dated_on" jsonschema:"YYYY-MM-DD"`
	Hours   float64 `json:"hours" jsonschema:"hours worked, e.g. 8 or 1.5"`
	Comment string  `json:"comment,omitempty" jsonschema:"optional note"`
}

type CreateTimeslipsArgs struct {
	Project string          `json:"project" jsonschema:"project ID or URL"`
	Task    string          `json:"task,omitempty" jsonschema:"task ID or URL; optional if the project has exactly one task"`
	User    string          `json:"user,omitempty" jsonschema:"user ID or URL; defaults to you"`
	Entries []TimeslipEntry `json:"entries" jsonschema:"one entry per day"`
}

type UpdateTimeslipArgs struct {
	Timeslip string   `json:"timeslip" jsonschema:"timeslip ID or URL"`
	DatedOn  string   `json:"dated_on,omitempty"`
	Hours    *float64 `json:"hours,omitempty"`
	Comment  *string  `json:"comment,omitempty"`
	Task     string   `json:"task,omitempty" jsonschema:"task ID or URL"`
}

type InvoiceItem struct {
	ItemType    string  `json:"item_type,omitempty" jsonschema:"Hours, Days, Services, Products, Expenses, Comment, etc."`
	Quantity    float64 `json:"quantity,omitempty"`
	Price       float64 `json:"price,omitempty"`
	Description string  `json:"description"`
}

type CreateInvoiceArgs struct {
	Project            string        `json:"project" jsonschema:"project ID or URL; the client contact is taken from the project"`
	DatedOn            string        `json:"dated_on,omitempty" jsonschema:"YYYY-MM-DD, defaults to today"`
	PaymentTermsInDays *int          `json:"payment_terms_in_days,omitempty" jsonschema:"defaults to the terms on this project's most recent invoice, else 30"`
	IncludeTimeslips   string        `json:"include_timeslips,omitempty" jsonschema:"how to bill the project's unbilled timeslips: billed_grouped_by_timeslip_task (default), billed_grouped_by_single_timeslip, billed_grouped_by_timeslip, billed_grouped_by_timeslip_date, or none"`
	Reference          string        `json:"reference,omitempty" jsonschema:"invoice reference; defaults to FreeAgent's next number"`
	Comments           string        `json:"comments,omitempty"`
	ExtraItems         []InvoiceItem `json:"extra_items,omitempty" jsonschema:"additional manual line items"`
}

type InvoiceActionArgs struct {
	Invoice string `json:"invoice" jsonschema:"invoice ID or URL"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true to actually do it; otherwise a preview is returned"`
}

type EmailInvoiceArgs struct {
	Invoice string `json:"invoice" jsonschema:"invoice ID or URL"`
	To      string `json:"to,omitempty" jsonschema:"recipient email; defaults to the contact's email via FreeAgent's template"`
	Subject string `json:"subject,omitempty"`
	Body    string `json:"body,omitempty"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true to actually send; otherwise a preview is returned"`
}

type NeedsAttentionArgs struct {
	IncludeHidden bool `json:"include_hidden_accounts,omitempty"`
}

// ---------- registration ----------

func registerWriteTools(s *mcp.Server, c *Client, p Policy) {
	me := &meCache{}

	addTool(s, p, false, &mcp.Tool{
		Name: "needs_attention",
		Description: "One-stop check of what needs doing: bank transactions marked for review (with their " +
			"explanation IDs, ready for approve_explanations), unexplained transactions per account, " +
			"open/overdue invoices, and unbilled timeslips.",
		Annotations: ro,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ NeedsAttentionArgs) (*mcp.CallToolResult, any, error) {
		accts, err := c.Get(ctx, "/bank_accounts", nil)
		if err != nil {
			return nil, nil, err
		}
		slim := func(tx map[string]any) map[string]any {
			out := map[string]any{
				"id": IDOf(str(tx, "url")), "dated_on": tx["dated_on"], "amount": tx["amount"],
				"unexplained_amount": tx["unexplained_amount"], "description": tx["description"],
			}
			var exps []map[string]any
			if list, ok := tx["bank_transaction_explanations"].([]any); ok {
				for _, e := range list {
					if em, ok := e.(map[string]any); ok {
						exps = append(exps, map[string]any{
							"explanation_id": IDOf(str(em, "url")), "description": em["description"],
							"category": em["category"], "gross_value": em["gross_value"],
							"marked_for_review": em["marked_for_review"],
						})
					}
				}
			}
			if exps != nil {
				out["explanations"] = exps
			}
			return out
		}
		accounts := []map[string]any{}
		list, _ := accts.Data["bank_accounts"].([]any)
		for _, a := range list {
			am, _ := a.(map[string]any)
			if am == nil {
				continue
			}
			entry := map[string]any{"account": am["name"], "account_id": IDOf(str(am, "url")), "balance": am["current_balance"]}
			for _, view := range []string{"marked_for_review", "unexplained"} {
				r, err := c.Get(ctx, "/bank_transactions", map[string]string{"bank_account": str(am, "url"), "view": view})
				if err != nil {
					entry[view+"_error"] = err.Error()
					continue
				}
				txs, _ := r.Data["bank_transactions"].([]any)
				var out []map[string]any
				for _, t := range txs {
					if tm, ok := t.(map[string]any); ok {
						out = append(out, slim(tm))
					}
				}
				if len(out) > 0 {
					entry[view] = out
				}
			}
			if entry["marked_for_review"] != nil || entry["unexplained"] != nil || entry["marked_for_review_error"] != nil || entry["unexplained_error"] != nil {
				accounts = append(accounts, entry)
			}
		}
		result := map[string]any{"bank_accounts_needing_attention": accounts}
		if r, err := c.Get(ctx, "/invoices", map[string]string{"view": "open_or_overdue"}); err == nil {
			invs := []map[string]any{}
			if l, ok := r.Data["invoices"].([]any); ok {
				for _, i := range l {
					if im, ok := i.(map[string]any); ok {
						invs = append(invs, map[string]any{"id": IDOf(str(im, "url")), "reference": im["reference"], "status": im["status"], "contact_name": im["contact_name"], "total_value": im["total_value"], "due_on": im["due_on"]})
					}
				}
			}
			result["open_or_overdue_invoices"] = invs
		}
		if r, err := c.Get(ctx, "/timeslips", map[string]string{"view": "unbilled"}); err == nil {
			byProject := map[string]float64{}
			count := 0
			if l, ok := r.Data["timeslips"].([]any); ok {
				for _, t := range l {
					if tm, ok := t.(map[string]any); ok {
						var h float64
						fmt.Sscan(str(tm, "hours"), &h)
						byProject[IDOf(str(tm, "project"))] += h
						count++
					}
				}
			}
			result["unbilled_timeslips"] = map[string]any{"count": count, "hours_by_project_id": byProject}
		}
		return jsonResult(result)
	})

	addTool(s, p, false, &mcp.Tool{
		Name: "approve_explanations",
		Description: "Approve bank transaction explanations that FreeAgent guessed and marked for review. " +
			"Get explanation IDs from needs_attention. Returns each explanation's marked_for_review afterwards.",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a ApproveArgs) (*mcp.CallToolResult, any, error) {
		if len(a.ExplanationIDs) == 0 {
			return nil, nil, errors.New("explanation_ids is empty")
		}
		var results []map[string]any
		for _, id := range a.ExplanationIDs {
			r, err := c.Send(ctx, http.MethodPut, c.URL("bank_transaction_explanations", id),
				map[string]any{"bank_transaction_explanation": map[string]any{"marked_for_review": false}})
			if err != nil {
				results = append(results, map[string]any{"id": IDOf(id), "error": err.Error()})
				continue
			}
			e := obj(r, "bank_transaction_explanation")
			results = append(results, map[string]any{"id": IDOf(id), "approved": e != nil && e["marked_for_review"] != true, "marked_for_review": e["marked_for_review"], "description": e["description"]})
		}
		return jsonResult(results)
	})

	addTool(s, p, false, &mcp.Tool{
		Name: "explain_transaction",
		Description: "Explain (categorise) an unexplained bank transaction. Use category for ordinary " +
			"income/expenses (look up codes with freeagent_get /categories), paid_invoice for a customer " +
			"payment, paid_bill for a bill payment, or transfer_bank_account for a transfer.",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a ExplainArgs) (*mcp.CallToolResult, any, error) {
		txURL := c.URL("bank_transactions", a.BankTransaction)
		e := map[string]any{"bank_transaction": txURL}
		if a.GrossValue == "" || a.DatedOn == "" {
			r, err := c.GetOne(ctx, txURL)
			if err != nil {
				return nil, nil, err
			}
			tx := obj(r, "bank_transaction")
			if a.GrossValue == "" {
				a.GrossValue = str(tx, "unexplained_amount")
			}
			if a.DatedOn == "" {
				a.DatedOn = str(tx, "dated_on")
			}
		}
		e["gross_value"] = a.GrossValue
		e["dated_on"] = a.DatedOn
		if a.Description != "" {
			e["description"] = a.Description
		}
		switch {
		case a.PaidInvoice != "":
			e["paid_invoice"] = c.URL("invoices", a.PaidInvoice)
		case a.PaidBill != "":
			e["paid_bill"] = c.URL("bills", a.PaidBill)
		case a.TransferBankAccount != "":
			e["transfer_bank_account"] = c.URL("bank_accounts", a.TransferBankAccount)
		case a.Category != "":
			e["category"] = c.URL("categories", a.Category)
		default:
			return nil, nil, errors.New("give one of category, paid_invoice, paid_bill or transfer_bank_account")
		}
		if a.SalesTaxRate != "" {
			e["sales_tax_rate"] = a.SalesTaxRate
		}
		if a.Project != "" {
			e["project"] = c.URL("projects", a.Project)
		}
		r, err := c.Send(ctx, http.MethodPost, "/bank_transaction_explanations", map[string]any{"bank_transaction_explanation": e})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(r)
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "delete_explanations",
		Description: "Delete bank transaction explanations (making the transactions unexplained again). Preview unless confirm=true.",
		Annotations: writeDanger,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a DeleteArgs) (*mcp.CallToolResult, any, error) {
		return deleteMany(ctx, c, "bank_transaction_explanations", "bank_transaction_explanation", a)
	})

	addTool(s, p, false, &mcp.Tool{
		Name: "create_timeslips",
		Description: "Log time against a project: one entry per day (e.g. 8 hours for each weekday). " +
			"Find project and task IDs with freeagent_get /projects and /tasks.",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a CreateTimeslipsArgs) (*mcp.CallToolResult, any, error) {
		if len(a.Entries) == 0 {
			return nil, nil, errors.New("entries is empty")
		}
		project := c.URL("projects", a.Project)
		task := c.URL("tasks", a.Task)
		if task == "" {
			r, err := c.Get(ctx, "/tasks", map[string]string{"project": project})
			if err != nil {
				return nil, nil, err
			}
			tasks, _ := r.Data["tasks"].([]any)
			if len(tasks) != 1 {
				return nil, nil, fmt.Errorf("project has %d tasks; pass task explicitly (tasks: %v)", len(tasks), tasks)
			}
			task = str(tasks[0].(map[string]any), "url")
		}
		user := c.URL("users", a.User)
		if user == "" {
			u, err := me.get(ctx, c)
			if err != nil {
				return nil, nil, err
			}
			user = u
		}
		var slips []map[string]any
		for _, e := range a.Entries {
			if _, err := time.Parse("2006-01-02", e.DatedOn); err != nil {
				return nil, nil, fmt.Errorf("bad dated_on %q: want YYYY-MM-DD", e.DatedOn)
			}
			if e.Hours <= 0 || e.Hours > 24 {
				return nil, nil, fmt.Errorf("bad hours %v on %s", e.Hours, e.DatedOn)
			}
			ts := map[string]any{"project": project, "task": task, "user": user, "dated_on": e.DatedOn, "hours": e.Hours}
			if e.Comment != "" {
				ts["comment"] = e.Comment
			}
			slips = append(slips, ts)
		}
		r, err := c.Send(ctx, http.MethodPost, "/timeslips", map[string]any{"timeslips": slips})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(r)
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "update_timeslip",
		Description: "Change a timeslip's date, hours, comment or task.",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a UpdateTimeslipArgs) (*mcp.CallToolResult, any, error) {
		ts := map[string]any{}
		if a.DatedOn != "" {
			ts["dated_on"] = a.DatedOn
		}
		if a.Hours != nil {
			ts["hours"] = *a.Hours
		}
		if a.Comment != nil {
			ts["comment"] = *a.Comment
		}
		if a.Task != "" {
			ts["task"] = c.URL("tasks", a.Task)
		}
		if len(ts) == 0 {
			return nil, nil, errors.New("nothing to update")
		}
		r, err := c.Send(ctx, http.MethodPut, c.URL("timeslips", a.Timeslip), map[string]any{"timeslip": ts})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(r)
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "delete_timeslips",
		Description: "Delete timeslips. Preview unless confirm=true.",
		Annotations: writeDanger,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a DeleteArgs) (*mcp.CallToolResult, any, error) {
		return deleteMany(ctx, c, "timeslips", "timeslip", a)
	})

	addTool(s, p, false, &mcp.Tool{
		Name: "create_invoice_draft",
		Description: "Create a DRAFT invoice for a project, pulling in its unbilled timeslips. Nothing is sent " +
			"to the client; use mark_invoice_sent or email_invoice afterwards. Returns the draft for review.",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a CreateInvoiceArgs) (*mcp.CallToolResult, any, error) {
		projectURL := c.URL("projects", a.Project)
		pr, err := c.GetOne(ctx, projectURL)
		if err != nil {
			return nil, nil, err
		}
		project := obj(pr, "project")
		contact := str(project, "contact")
		if contact == "" {
			return nil, nil, errors.New("project has no contact")
		}
		inv := map[string]any{"contact": contact, "project": projectURL}
		if a.DatedOn == "" {
			a.DatedOn = time.Now().Format("2006-01-02")
		}
		inv["dated_on"] = a.DatedOn
		terms := 30
		if a.PaymentTermsInDays != nil {
			terms = *a.PaymentTermsInDays
		} else if r, err := c.Get(ctx, "/invoices", map[string]string{"project": projectURL, "sort": "-created_at", "per_page": "1"}); err == nil {
			if l, ok := r.Data["invoices"].([]any); ok && len(l) > 0 {
				if im, ok := l[0].(map[string]any); ok && im["payment_terms_in_days"] != nil {
					fmt.Sscan(str(im, "payment_terms_in_days"), &terms)
				}
			}
		}
		inv["payment_terms_in_days"] = terms
		switch a.IncludeTimeslips {
		case "":
			inv["include_timeslips"] = "billed_grouped_by_timeslip_task"
		case "none":
		default:
			inv["include_timeslips"] = a.IncludeTimeslips
		}
		if a.Reference != "" {
			inv["reference"] = a.Reference
		}
		if a.Comments != "" {
			inv["comments"] = a.Comments
		}
		if len(a.ExtraItems) > 0 {
			inv["invoice_items"] = a.ExtraItems
		}
		r, err := c.Send(ctx, http.MethodPost, "/invoices", map[string]any{"invoice": inv})
		if err != nil {
			return nil, nil, err
		}
		created := obj(r, "invoice")
		if created == nil {
			return jsonResult(r)
		}
		return jsonResult(map[string]any{"created_draft": invoiceSummary(created), "note": "This is a draft; nothing has been sent."})
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "mark_invoice_sent",
		Description: "Mark an invoice as sent (finalises it, without emailing). Preview unless confirm=true.",
		Annotations: writeDanger,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a InvoiceActionArgs) (*mcp.CallToolResult, any, error) {
		inv, err := c.invoice(ctx, a.Invoice)
		if err != nil {
			return nil, nil, err
		}
		if !strings.EqualFold(str(inv, "status"), "Draft") {
			return nil, nil, fmt.Errorf("invoice %v is already %v (only drafts can be marked as sent)", inv["reference"], inv["status"])
		}
		if !a.Confirm {
			return preview("mark invoice as sent", invoiceSummary(inv))
		}
		if _, err := c.Send(ctx, http.MethodPut, str(inv, "url")+"/transitions/mark_as_sent", nil); err != nil {
			return nil, nil, err
		}
		inv, _ = c.invoice(ctx, a.Invoice)
		return jsonResult(map[string]any{"done": true, "invoice": invoiceSummary(inv)})
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "mark_invoice_draft",
		Description: "Move an invoice back to draft (undo mark_invoice_sent).",
		Annotations: writeSafe,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a InvoiceActionArgs) (*mcp.CallToolResult, any, error) {
		if _, err := c.Send(ctx, http.MethodPut, c.URL("invoices", a.Invoice)+"/transitions/mark_as_draft", nil); err != nil {
			return nil, nil, err
		}
		inv, err := c.invoice(ctx, a.Invoice)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(invoiceSummary(inv))
	})

	addTool(s, p, false, &mcp.Tool{
		Name: "email_invoice",
		Description: "Email an invoice to the client's address on file using FreeAgent's email template. Custom " +
			"recipients/subject/body need FREEAGENT_ENABLE_SENSITIVE_TOOLS. Preview unless confirm=true.",
		Annotations: writeDanger,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a EmailInvoiceArgs) (*mcp.CallToolResult, any, error) {
		inv, err := c.invoice(ctx, a.Invoice)
		if err != nil {
			return nil, nil, err
		}
		email := map[string]any{}
		if !p.AllowSensitive && (a.To != "" || a.Subject != "" || a.Body != "") {
			return nil, nil, errors.New("custom recipients/subject/body are disabled (set FREEAGENT_ENABLE_SENSITIVE_TOOLS=true); omit them to send FreeAgent's template email to the client's address on file")
		}
		if a.To == "" && a.Subject == "" && a.Body == "" {
			email["use_template"] = true
		} else {
			if a.To == "" {
				return nil, nil, errors.New("give `to` when using a custom subject/body")
			}
			email["to"], email["subject"], email["body"] = a.To, a.Subject, a.Body
		}
		if !a.Confirm {
			return preview("email invoice to client", map[string]any{"invoice": invoiceSummary(inv), "email": email})
		}
		if _, err := c.Send(ctx, http.MethodPost, str(inv, "url")+"/send_email", map[string]any{"invoice": map[string]any{"email": email}}); err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"sent": true, "invoice": invoiceSummary(inv)})
	})

	addTool(s, p, false, &mcp.Tool{
		Name:        "delete_invoice",
		Description: "Delete a DRAFT invoice (its timeslips become unbilled again). Refuses non-drafts. Preview unless confirm=true.",
		Annotations: writeDanger,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a InvoiceActionArgs) (*mcp.CallToolResult, any, error) {
		inv, err := c.invoice(ctx, a.Invoice)
		if err != nil {
			return nil, nil, err
		}
		if !strings.EqualFold(str(inv, "status"), "Draft") {
			return nil, nil, fmt.Errorf("invoice %v is %v, not Draft; only drafts can be deleted here", inv["reference"], inv["status"])
		}
		if !a.Confirm {
			return preview("delete draft invoice", invoiceSummary(inv))
		}
		if _, err := c.Send(ctx, http.MethodDelete, str(inv, "url"), nil); err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"deleted": true, "reference": inv["reference"]})
	})
}

func deleteMany(ctx context.Context, c *Client, collection, root string, a DeleteArgs) (*mcp.CallToolResult, any, error) {
	if len(a.IDs) == 0 {
		return nil, nil, errors.New("ids is empty")
	}
	if !a.Confirm {
		var items []any
		for _, id := range a.IDs {
			r, err := c.GetOne(ctx, c.URL(collection, id))
			if err != nil {
				items = append(items, map[string]any{"id": IDOf(id), "error": err.Error()})
				continue
			}
			items = append(items, r[root])
		}
		return preview("delete "+collection, items)
	}
	var results []map[string]any
	for _, id := range a.IDs {
		_, err := c.Send(ctx, http.MethodDelete, c.URL(collection, id), nil)
		res := map[string]any{"id": IDOf(id), "deleted": err == nil}
		if err != nil {
			res["error"] = err.Error()
		}
		results = append(results, res)
	}
	return jsonResult(results)
}
