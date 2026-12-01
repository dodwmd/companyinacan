# Tasks: supplier bills

- [x] Migration, triggers, store rules, duplicate protection, purchase order match
- [x] Approval through can-core; standalone separation of duties
- [x] Mark paid; due and overdue
- [x] REST API, OpenAPI, web UI, route contract
- [x] Erasure, retention, audit, manifest
- [x] Tests; `docs/finance.md`, `docs/status.md`
- [x] Use the approval queue and chain of `specs/070`
- [ ] After `specs/071` (`can export`) merges: classify the `bills` table in `core/modbackup/exportspec.go`
- [ ] Ledger posting for bills and their payments
- [ ] Compose end-to-end and browser coverage
