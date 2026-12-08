# The shop agent: Claude Code on Hiri's API

The shop agent is a Claude agent with its own staff account, **Shop Agent**. It helps staff get through the day's orders, troubleshoots stuck work, and keeps wholesale invoices paid up in Hiri. It reaches Hiri only through the JSON API at `/api/v1/`, with a personal access token. It can't sign in to the admin, and it can only do what its role and its token both allow.

It runs in **Claude Code**. Claude Code calls the API with `curl` and finds out what's there from `GET /api/v1/describe`. There is no Hiri CLI and no MCP server.

## What it can and can't do

| It can | Route | Permission |
|---|---|---|
| Say who it is and what its token allows | `whoami` | none |
| List every route and its inputs | `describe` | none |
| List and read orders, with line items, shipments and invoice state | `orders.list`, `orders.get` | `orders:view` |
| Read the fulfillment queue and the delivery load list | `fulfillment.queue`, `fulfillment.load_list` | `orders:view` |
| Read the catalog (no stock) | `products.list`, `products.get` | `products:view` |
| Read the audit log (no before/after snapshots) | `audit.list` | `audit:view` |
| Read failed background jobs (arguments redacted) | `jobs.dead` | `jobs:view` |
| Set an order's internal note | `orders.note` | `orders:view` |
| Read and save dealer's choice picks | `orders.picks`, `orders.save_picks` | `orders:view` / `orders:fulfill` |
| Move an order through fulfillment, and undo the steps that have an undo | `orders.fulfill`, `orders.ship`, `orders.ready_for_pickup`, `orders.picked_up`, `orders.out_for_delivery`, `orders.revert_fulfillment`, `orders.revert_shipment` | `orders:fulfill` |
| Mark a wholesale order paid on an invoice it found paid in QuickBooks | `orders.mark_paid` | `invoices:sync` |

**Not in the API:** refunds, cancellations, labels, address and shipping-method changes, changing a line's coffee or grind, catalog and customer edits, and retrying or dismissing jobs. Those stay in the admin, with a person.

**These steps email the customer:**
- `orders.ready_for_pickup`: "your order is ready".
- `orders.out_for_delivery`: "on its way".
- `orders.ship`, but only when the order already has a label with tracking. A refunded label keeps its tracking number, so shipping such an order still emails the customer a dead tracking number.
- `orders.mark_paid` with `send_confirmation: true`: a payment confirmation.

Guest orders get none of these, since there's no account to email. An email that has already gone, or is already queued, can't be called back, even when the step itself is reverted.

**Steps with no undo here:** `orders.ready_for_pickup`, `orders.picked_up` and `orders.mark_paid`.

**The rules match the admin's, and add one for unpaid orders.** A step the admin wouldn't offer is refused, and the error names what blocked it: a cancelled or refunded order, a pickup order to ship, a step from the wrong state, or dealer's choice picks not yet saved. On top of that:
- **Unpaid orders need a person's say-so.** Fulfill, ready for pickup and out for delivery refuse an order that isn't paid (`payment_status` other than `captured`), unless the request says `allow_unpaid: true`. The agent sends that only when a person has told it to go ahead with that order. The audit entry then records `unpaid_allowed` and the payment status the order had.
- **What `allow_unpaid` unlocks.** A wholesale order on terms (`pending_invoice`, `invoiced`, `partially_paid` or `overdue`) can be fulfilled. Any unpaid pickup or delivery order can be marked ready or sent out. An unpaid retail order still can't be fulfilled, flag or no flag.
- **The admin is unchanged.** Staff can still mark unpaid pickup and delivery orders ready or out without being asked, and the admin still won't fulfill an order on terms.
- **QuickBooks itself is outside Hiri's reach here.** Hiri isn't connected to QuickBooks in production, and every wholesale account is billed by hand. The agent reads QuickBooks through its own QuickBooks connector, and `orders.mark_paid` takes its word for what it found.

## Setting it up

### 1. Create the Shop Agent account (once)
In the admin, go to **Settings → Team** and use **Invite a team member**. Name it **Shop Agent** and choose the **Agent** role.
- An agent account is never sent an invite and never sets a password, so the email address only has to be unique. It's never mailed.
- An agent's role can't be changed afterwards, and a person can't be turned into an agent.

### 2. Make its token
Go to **Settings → API tokens** (admins only). Find the Shop Agent account and make a token:
- **Name:** where it will be used, e.g. "Shop PC, Claude Code".
- **Scopes:** tick everything the agent's role offers, `invoices:sync` included. That scope lets it mark orders paid, which can email the customer and can't be undone. How an invoice is matched to its order isn't decided yet, so until it is, the agent's rules have it show a person each match and wait for a yes. Leaving out a scope takes that ability away from this token, and only this token.
- **Expires after:** the form defaults to 90 days. Choose 365 (the most) unless you want to renew it sooner. Put the expiry date in the shop calendar. An expired token answers 401, and the agent stops working.

The page shows the token **once**. It looks like `hiri_pat_<id>_<secret>`. Copy it straight into the next step. Don't paste it into a chat, an email or a document.

### 3. Give it to Claude Code
Claude Code reads the token from an environment variable, so Claude never has to type the secret. It still sits in plain text in your shell profile or user environment, so anything that prints the environment (`env`, `printenv`, `curl -v`, reading the profile) would show it. The agent's rules forbid those. Set it on the machine that runs Claude Code:

```sh
export HIRI_URL=https://rockabillyroasting.com
export HIRI_TOKEN=hiri_pat_...      # from step 2
```

On Windows (PowerShell, for your user only):

```powershell
[Environment]::SetEnvironmentVariable("HIRI_URL", "https://rockabillyroasting.com", "User")
[Environment]::SetEnvironmentVariable("HIRI_TOKEN", "hiri_pat_...", "User")
```

**On Windows, make Claude Code use Git Bash only.** The agent's rules are written for Bash. Claude Code on Windows can also run commands through its PowerShell tool, which is on by default even when Git Bash is installed, and there those commands break. Breaking means failed requests, not wrong changes, but enough failed sign-ins lock the PC out (see below). So:
1. Install [Git for Windows](https://git-scm.com/downloads/win). It provides Git Bash, which Claude Code's Bash tool needs.
2. Turn the PowerShell tool off. In `%USERPROFILE%\.claude\settings.json` (create it if it's missing), add:

   ```json
   { "env": { "CLAUDE_CODE_USE_POWERSHELL_TOOL": "0" } }
   ```

   If the file already has an `env` block, add the line to it.

Restart the terminal, then check it works. In a Mac or Linux terminal, or Git Bash on Windows:

```sh
curl -sS -H "Authorization: Bearer $HIRI_TOKEN" "$HIRI_URL/api/v1/whoami"
```

In PowerShell (plain `curl` is a different command there, and variables are spelled `$env:`):

```powershell
curl.exe -sS -H "Authorization: Bearer $env:HIRI_TOKEN" "$env:HIRI_URL/api/v1/whoami"
```

Get it right in a few tries: ten failed sign-ins from one address within 15 minutes locks that address out of the API for the rest of the window.

The answer names the Shop Agent account and lists what the token is allowed to do.

### 4. Give Claude Code its working rules
Put the rules below in the `CLAUDE.md` of the folder you run the agent from. Claude Code reads that file at the start of every session.

**Leave Claude Code asking before it runs `curl`.** Nothing in Hiri makes a person approve a write. The agent's rules and Claude Code's prompt before each command are the only checks, so keep the prompt:
- Don't add `curl` to its allowed commands.
- When it asks, never answer "don't ask again". That saves an allow rule and ends the review of each write.
- Keep Claude Code in its default permission mode. Accept-edits mode is fine too, since it still asks before `curl`. Never use auto mode or bypass permissions mode: both run `curl` without asking.
- Read each write before approving it. A URL ending in `?dry_run=1` is a rehearsal that changes nothing; without it, the change is real.

## Rules for the agent (copy into its CLAUDE.md)

```markdown
# Hiri shop agent

You help the Rockabilly Roasting shop crew through Hiri's API. You act as the
"Shop Agent" staff account; everything you change is in Hiri's audit log
under that name.

## Calling the API
- Base URL is $HIRI_URL; authenticate with -H "Authorization: Bearer $HIRI_TOKEN".
  Never run anything that would show the token's value: don't print, echo or
  write it out, list the environment (env, printenv, set), trace a request
  (curl -v), or read shell profiles or settings files.
- Start a session with GET /api/v1/whoami, then GET /api/v1/describe: it lists
  every route, its method and path, its parameters, the permission it needs,
  whether it writes, whether it takes ?dry_run=1, and a summary that says what
  it refuses and whether it emails the customer. Trust describe over memory.
- Lists answer {"items", "total", "limit", "offset"}; page with limit (max 200)
  and offset.
- Errors answer {"error", "code", "request_id"}. Codes: unauthenticated,
  permission_denied, not_found, method_not_allowed, conflict, invalid,
  rate_limited, unavailable, internal. Quote the request_id when you report one.
- Stay under 120 requests a minute. On 429, wait for Retry-After.

## Writing
- Every write (POST) needs an Idempotency-Key header, dry runs included: a
  fresh random value (uuidgen, or openssl rand -hex 16) for each change you mean to make. If a write
  times out or you are unsure it landed, resend the exact same command, same
  key and byte-for-byte the same body: Hiri answers with the first result
  (header Idempotent-Replayed: true) and changes nothing twice. A body that
  differs at all, even in field order or spacing, is a 409. Never reuse a key
  for a different change.
- Bodies are JSON with Content-Type: application/json. Unknown fields are refused.
- Dry run first: send the write with ?dry_run=1 and the same body. It answers
  with the order as it would become and changes nothing, emails nobody. Show
  the person what will change, then send it for real.
- Ask a person before any step that emails a customer (ready_for_pickup,
  out_for_delivery, ship on an order with tracking, mark_paid with
  send_confirmation true) and before any step with no undo.
- Unpaid orders: fulfill, ready_for_pickup and out_for_delivery refuse an
  order whose payment_status isn't captured. Send {"allow_unpaid": true} only
  when a person has told you, in this conversation, to go ahead with that
  order though it is unpaid. Never decide it yourself, and never carry one
  approval over to another order.
- A refusal (409 conflict, or 422 invalid) names its reason in "error": the
  order is in the wrong state for that change, it isn't paid, dealer's choice
  picks aren't saved yet, or (409) the Idempotency-Key was already used for a different
  request. Don't work around a refusal; tell the person.
- orders.note REPLACES the internal note: read it with orders.get and send the
  whole note back with your addition.

## Wholesale invoices
- Find wholesale orders awaiting payment with
  GET /api/v1/orders?channel=wholesale&payment_status=<status>, for each of
  pending_invoice, invoiced, overdue and partially_paid. A pending_invoice
  order can be marked paid only if its invoice.qb_invoice_id is null.
- Look the invoice up in QuickBooks yourself. Mark the order paid
  (orders.mark_paid) only when the invoice is paid IN FULL (balance 0), and
  cite its QuickBooks invoice number as qb_invoice_number.
- Matching an invoice to its order: NOT YET DECIDED. Until the shop sets the
  rule here, show the person the order and the invoice you think match, and
  mark paid only after they confirm. Hiri cannot check your match, and a paid
  mark cannot be undone through the API.
- send_confirmation: false unless the person asks for the customer to be told.

## Out of bounds
Refunds, cancellations, labels, address or shipping-method changes, catalog and
customer edits, and job retries are not in the API. Tell the person what you
found and that it needs doing in the admin.
```

## Turning it off

- **One token:** **Settings → API tokens**, then Revoke. Its next request is refused.
- **Everything the agent holds:** deactivate **Shop Agent** under **Settings → Team**. That revokes all its tokens in the same step.
- **Tighter, not off:** revoke the token and make a new one with fewer scopes. For example, leave out `invoices:sync` and it can't mark orders paid.

## Checking what it did

Every change the agent makes is in the audit log (**user menu → Audit log**) with **Shop Agent** as the actor, the action and the order. Click Shop Agent on any entry to see everything it did.

The page doesn't show an entry's details. Each one also records the request id, the token it came through (`via: token:<id>`), `unpaid_allowed` when a person let a step go ahead on an unpaid order, and, for `orders.mark_paid`, the `qb_invoice_number` the agent cited. To see those, ask the agent to read the entry through `GET /api/v1/audit`.
