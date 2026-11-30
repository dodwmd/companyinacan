# Implementation Plan: 1:1 action items become work issues

**Spec**: [spec.md](spec.md)

## Approach

Synchronous calls from `people` to `work` over the connection pattern of specs/057, not events: the person needs
the issue key and a refusal at once, status must be live, and an event would put the title through can-core.

| Part | Where |
|---|---|
| Wire types and client | `core/worklink` |
| Tracker routes, reference table | `core/work/actionlinks.go`, `migrations/006_action_links.sql` |
| People service, refresh and carry-over | `core/people/actionissues.go`, `oneonone.go`, `migrations/008_action_issues.sql` |
| API and web UI | `core/people/api.go`, `ui_pages.go`, `ui/templates/partials.html` |
| Grant, secret, optional connection | `core/server/modsecrets`, `reconcile/wiring.go`, `installer/links.go` |
| Declarations | `modules/{people,work}`, `deploy/base/admission-policy.yaml` |

## Decisions

- **A grant gated by a setting of the provider** (`Grant.ProviderSetting`), unlike equity's opt-in of the consumer:
  the operator names the project once, in the module that owns it, and the same line turns the connection on.
- **Optional**: unlike the other grants a missing provider credential is skipped, so a held or failed tracker
  upgrade does not stop `people`.
- **A reference table in `work`** instead of the `Idempotency-Key` store, which forgets after 7 days.
- **Status is pulled** when a meeting is read; no subscription, no copy of tracker data beyond done or open.

## Testing

- `core/people/actionissues_test.go`: authorisation, the exact request body, retries, carry-over, degraded states,
  erasure, UI.
- `core/work/actionlinks_test.go`: credential isolation, idempotency, fields of the status answer, deletion,
  erasure, reserved identity.
- `core/server/{installer,reconcile}`: policies, copied credential, optionality, approval hold.
- `test/wiring/actionissues_test.go`: the real services over HTTP, and a search of what tracker readers see.
