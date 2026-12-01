# 081: outbound webhooks

SPEC.md section 3.7 ("Automation & webhooks"): the owner subscribes an outside address to company events and
can-core delivers them. Inbound webhooks and a workflow module are not part of this.

## Who

Permission `platform.webhooks`, held by the owner (not by `operator`). Every change (add, new secret, switch on or
off, delete, replace the sealing key) needs a sign-in or confirmation at most 10 minutes old, and is audited (`webhook.create`,
`webhook.rotate_secret`, `webhook.replace_key`, `webhook.enable`, `webhook.disable`, `webhook.delete`, and `webhook.auto_disable` by
`can-core`). The audit entry names the receiver's host, never the path or query of its address.

Admin UI: `/webhooks`. Admin API: `/api/v1/webhooks`
([admin-api.yaml](../005-can-core-mvp/contracts/admin-api.yaml)).

## What can be sent

The list is fixed in `core/server/outhook/payload.go`; nothing configures it. An event is sent only when it comes
from the publisher named, only with the data fields listed, and a field only when its value has the expected shape.

| Event type | Publisher | `data` fields sent |
|---|---|---|
| `lead.created.v1` | forms | `lead_id`, `form_id`, `submitted_at` |
| `invoice.sent.v1` | finance | `invoice_id`, `number`, `kind`, `currency`, `total_minor`, `due_date`, `sent_at` |
| `invoice.paid.v1` | finance | `invoice_id`, `number`, `currency`, `total_minor`, `paid_minor`, `paid_at` |
| `invoice.overdue.v1` | finance | `invoice_id`, `due_date`, `days_overdue`, `count` |
| `contract.signed.v1` | finance | `contract_id`, `version`, `signed_at` |
| `contract.declined.v1` | finance | `contract_id`, `version` |
| `work.issue.created.v1` | work | `issue_key`, `project`, `type`, `priority`, `status`*, `created_at` |
| `work.issue.updated.v1` | work | `issue_key`, `project`, `version`, `updated_at` |
| `work.issue.transitioned.v1` | work | `issue_key`, `project`, `from`*, `to`*, `to_category`, `transitioned_at` |
| `work.issue.priority_changed.v1` | work | `issue_key`, `project`, `from`, `to`, `version`, `changed_at` |
| `job.opened.v1` | jobs | `job_id`, `employment_type`, `remote`, `reopened`, `opened_at` |

\* Only the names of the default workflow (`todo`, `in_progress`, `in_review`, `done`, `cancelled`). A project's own
status names are free text and are left out; `to_category` still says where an issue went.

No names, addresses, titles, party ids or actors. No events of sign-in, people, leave, time, expenses,
performance, 1:1s, feedback, equity, board or entity (votes included), applications, approvals or files. Amounts
and record numbers of invoices are business data and are sent when the owner subscribes to them. There is no way to
send more: adding a type or field is a code change. Project keys (in `issue_key` and `project`) and form ids are
short identifiers somebody chose, and are sent as they are.

## Request

`POST` to the address, `Content-Type: application/json`, body `{"id","type","time","source","data"}` (at most
16 KiB). Headers as for module webhooks: `X-Can-Event-Id`, `X-Can-Event-Type`, `X-Can-Attempt`,
`X-Can-Timestamp` (unix seconds), `X-Can-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + body)>`.

The key is the whole secret string (`whsec_...`), shown once when it is made. A receiver verifies the signature
over the raw body with a constant-time comparison, refuses a timestamp more than a few minutes off, and discards an
`X-Can-Event-Id` it has already handled (delivery is at least once, and not ordered). Any 2xx answer is success.

## Secrets

Stored sealed (AES-256-GCM, bound to the subscription) with a key in `webhook-seal.key` beside the state database
(mode 0600, made on first use). The key is not in the database, so database dumps, backups and `can export` do not
give the secrets away; someone who can read can-core's whole data volume has both.

The key is **not backed up**: the backup plan excludes `webhook-seal.key` and `webhook-seal.key.tmp` from can-core's
volume.

**A server whose backup was set up by an older `can` still copies the key** until its backup script is rewritten.
`can upgrade` does not rewrite it (it warns). Before adding the first webhook, run `can up` with `--backup-endpoint`,
`--backup-bucket` and `--backup-credentials-file`, or on the server `can backup install --kit <kit file> --enable` with
the new `can`. If a backup ran with a webhook present under the old script, those snapshots hold the key beside the
sealed secrets until they expire. A new secret is sealed with the same key, so that alone is not enough: after
rewriting the script, **replace the sealing key** (Webhooks page, or `POST /api/v1/webhooks/replace-key`), then make a
new secret for every webhook, give it to the receiver and switch the webhook on. Replacing the key switches every
webhook off and gives up what was waiting.

The script states its generation (`# can-backup-generation:`), so `can up` without the backup flags and `can upgrade`
judge the script on the server, also one written there by `can backup install`.

A restore **switches every webhook off** (one switched off or deleted after the backup would otherwise come back
on) and gives up deliveries that were waiting in the backup. The owner switches each wanted one on again; on a new
server, which has no key, make a new secret first and give it to the receiver.

`can export` includes the id, name, event types and state of a subscription, never its address (it may carry a
token) or secret. The address is plain text in the state database.

## Where it may connect

- `https` on port 443 only, TLS verified, no user name or password, a public host name (no IP literals, no
  single-label, `localhost`, `.local`, `.internal`, `.svc`, `.cluster.local`, `.lan` or `.home.arpa` names).
- At every connection, on the address actually dialled (so DNS rebinding does not help): refused unless public.
  Private, loopback, link-local (cloud metadata), carrier-grade NAT, multicast, special-purpose ranges, IPv6 outside
  global unicast (NAT64 judged by the embedded address), Azure's `168.63.129.16`, and this server's own addresses
  (`CAN_NODE_IP`, `CAN_PUBLIC_IPS`, interfaces) are refused. Cluster pod and service ranges are private.
- **A public address behind NAT is not known to can-core.** Where the server's public address is not on an interface
  or the node address (a cloud 1:1 NAT, a home router), `CAN_PUBLIC_IPS` is what makes it refused, and `can up` does
  not set it. A webhook could then post to this server's own public hosts on 443, which anyone on the internet can
  reach too; whether such a request arrives with a pod source address has not been tested.
- No proxy, no redirects (a 3xx is a failure), no connection reuse. The receiver's response body is not stored.

**NetworkPolicy: unchanged.** `allow-can-core-egress` already lets can-core reach port 443 over IPv4. Receivers
that are IPv6 only are not reachable on a cluster. That rule also covers private addresses (for the API server), so
the check above, not the policy, is what keeps webhooks off the inside.

## Delivery and limits

The queue is the event outbox: one `deliveries` row per event and subscription, with the backoff, eight attempts,
dead letter, delivery log (Events page, module `webhook:<id>`) and requeue of module deliveries. Separate workers
take these rows; the dispatcher for modules never sees them.

| Limit | Value |
|---|---|
| Subscriptions | 10 |
| Requests in flight | 4 in all, 1 per subscription |
| Time per request | 5 s (3 s to connect) |
| Waiting deliveries per subscription | 200; further events are not queued, only counted on the page |
| Delivery log kept | 7 days |
| After a failed attempt | the whole subscription waits 5 s, doubling up to 1 hour |
| Switched off | after 15 failed attempts in a row (more than 5 hours of failures) |

A switched-off subscription gives up what was waiting (dead, can be requeued once it is on again) and, when
can-core or a restore switched it off, is in the "Needs attention" list of those who hold `platform.webhooks`.

## Known limits

- Dead webhook deliveries count in the same "event deliveries given up" attention item, `can_webhook_dead_letters`
  gauge and diagnostics as module deliveries.
- Requeueing a dead delivery needs `platform.operate`, as for any delivery; it sends the filtered notice to the
  address the owner set.
- An event published in the same instant a subscription is switched off may stay waiting until it is pruned.
- No test-delivery button, no per-subscription filter beyond the type, no custom headers.

## Verification

Unit tests with fake receivers on the loopback interface (the guard itself is tested to refuse them). Not run: any
real receiver, the compose and browser suites, a cluster (including the NetworkPolicy).
