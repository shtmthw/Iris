# LEADS.md amendment 1

Written 2026-12-15 for Claude Code. **`LEADS.md` as first issued is already being built.** This file lists only what changed since then. Apply it on top of whatever is built. Everything in `LEADS.md` not mentioned here stands unchanged.

Why it changed: Matt decided the same day to run Iris as a hosted server on an Azure VM with no login (`HOSTING.md`), and that leads run there and nowhere else. Building `HOSTING.md` itself (public host, caps, audit log, retention, tunnel) is a separate task. Don't start it from this file.

Markers as in `LEADS.md`.

---

## A1. Section 2, "Who runs it": leads live on the hosted server

Replace the second paragraph of `LEADS.md` 2 with:

> Leads run on **the hosted server only** (`HOSTING.md`; Matt, 2026-12-15): one shared list for the whole team. The team installers (`install/`) MUST leave `leads.enabled` false.
>
> On the hosted server the site asks for no credentials (`HOSTING.md` 0.1), so anyone with the link can read the lead list, emails included, and change statuses. Matt accepts this. A5 adds undo for status changes.

**Code impact:** none beyond A4 and A5. `leads.enabled` still defaults to false.

---

## A2. Section 9.3: corrected reason for no avatars

`LEADS.md` 9.3 said the page CSP allows images only from `'self'` and `data:`. That was wrong: the built CSP also allows `https://i.ytimg.com`. The rule is unchanged (no avatars or thumbnails on lead pages); only the reason is corrected:

> No avatars or thumbnails [DEFAULT]. Channel avatars are served from `yt3.ggpht.com`, which the page CSP doesn't allow, and this feature doesn't need them.

**Code impact:** none. Don't widen the CSP for leads.

---

## A3. Section 12, Safety: email addresses and serving

Replace the "Email addresses" and "Serving off localhost" bullets with:

> - **Email addresses** are personal data. They live only in `leads.json` (0600), appear only on the Leads pages and in `GET /api/leads`, and MUST NOT be put in a page `<title>`, a URL, a query string, a redirect or a log line. Since 2026-12-23 (Matt) a Mail button on Follow up opens a draft in the person's own mail, whose address holds the emails; it is made on the click and never stands in a page.
> - **Serving:** local installs bind loopback only. The hosted server is public with no credentials, by Matt's decision (`HOSTING.md` 0 and 0.1). Its safeguards are in `HOSTING.md` 2.

**Code impact:** make sure no route takes an email address in its path or query. `POST /api/leads/{channel_id}/emails` already takes it in the JSON body, so keep it there. The lead page's `<title>` is the channel title only.

**Test:** `web/leads` renders a lead with emails and asserts no email appears in `<title>`, in any `href` other than the copy button's data attribute, or in any `Location` header.

---

## A4. Section 16: two example configs

Replace the `iris.example.json` line in `LEADS.md` 16 with:

> - `iris.example.json`: the `leads` block (11), with `enabled: false`
> - `iris.hosted.example.json` (new; `HOSTING.md` 3): the `leads` block with `enabled: true` and placeholder `sender` fields

If `HOSTING.md` hasn't been built yet, create `iris.hosted.example.json` now with only the `leads` block filled in plus the rest copied from `iris.example.json`. `HOSTING.md` adds its own keys later.

**Test:** the installer e2e (`install/test/`) asserts the installed config has `leads.enabled: false`.

---

## A5. New: Undo a status change

Since anyone with the link can change a lead's status on the hosted server, a mistaken or unwanted change must be easy to reverse.

**Rule.** The **most recent** status change of a lead can be undone within `leads.undo_window` [DEFAULT 24 h]. Undo restores the previous status and its `status_at`. It is exempt from the transition rules in `LEADS.md` 3, since it only restores a state the lead was in before.

**Opted out.** Undoing `opted_out` removes from `suppression.json` the hashes that this change added, and no others. A hash that was already on the list, or that another lead's opt-out also added, stays. So `suppression.json` entries gain one field:

```json
{"emails":[{"address_sha256":"…","at":"…","added_by":["<channel_id>"]}]}
```

Undo removes the lead's channel id from `added_by`, and deletes the entry only when `added_by` becomes empty. Entries written before this amendment have no `added_by`; treat them as permanent (never removed by undo).

**History.** `history` entries gain `"undo": true` on the entry that records the undo. An undo can't itself be undone, and only one undo is allowed per change.

**Route.** `POST /api/leads/{channel_id}/status/undo`, with an empty body. It gets the same Origin check as other POSTs. It answers 409 with a reason when there is nothing to undo, the window has passed, or the last entry is already an undo.

**UI.** Next to the status on each lead: "Undo (changed to Contacted 3 h ago)", shown only while the undo is allowed. **Remove** has no undo [DEFAULT]: removing a lead still asks for a confirm step, as in `LEADS.md` 9.3.

**Config.** `leads.undo_window` (Duration, [DEFAULT "24h"], range 1 min to 7 days).

**Tests (unit):**

- undo restores the previous status and `status_at`
- undo outside the window, twice, or on an undo entry gives 409
- undoing `opted_out` removes only the hashes that change added: a hash shared with another opted-out lead stays, and so does a pre-amendment entry with no `added_by`
- Origin check on the route

**Acceptance criterion added to `LEADS.md` 13.3:**

| # | Criterion |
|---|---|
| 11 | The last status change of a lead can be undone within `undo_window`; undoing an opt-out never removes a suppression entry that another lead or an earlier record also holds |

---

## A6. Where to record it

- `iris/README.md`, in the leads section: "Amendment 1 (LEADA.md) applied", plus any differences from it.
- No change to `PIPELINE.md` from this file. The `PIPELINE.md` 12.1 and 11.3 edits belong to `HOSTING.md`.
