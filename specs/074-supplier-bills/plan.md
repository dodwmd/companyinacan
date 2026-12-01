# Plan: supplier bills

Inside the existing finance service (`core/finance`); no new service, dependency or capability.

| Part | Where |
|---|---|
| Table, triggers | `migrations/011_supplier_bills.sql` |
| Rules, queries | `bills.go` |
| can-core request and decision | `billapprovals.go`, the `bill` kind in `queued.go`, `coreapprovals.go` |
| REST | `api_bills.go`, routes in `api.go`, `specs/014-finance-basics/contracts/openapi.yaml` |
| Web UI | `ui_pages_bills.go`, `ui_messages_bills.go`, `ui/templates/bill*.html`, `specs/031-finance-ui/contracts/ui-routes.md` |
| Erasure, retention | `erasure.go`, `parties.go`, `retention.go` |
| Manifest | `modules/finance/module.yaml` 0.4.0: approval type `bill`, data class `finance-bill`, `/bills` routed with the UI |

Decisions:

* Bills are a fourth kind in the approval queue of `specs/070`, beside purchase orders: no second path.
* Lines are priced by the existing `priceLines`/`CalcLine`, so there is one rounding rule.
* Attachment metadata reuses the expense `Receipt` shape.
