# Contract: the tracker's routes for the people module

Served by `can-work`, called only by `can-people`. Types: `core/worklink`.
`Authorization: Bearer <CAN_WORK_PEOPLE_TOKEN>`; every other credential is 401. These routes are not part of the
`work` capability schema or of the tracker's scoped API.

## POST /v1/action-items

```json
{"ref": "ref_<random>", "title": "Write the handover plan", "assignee": "user:rep",
 "due_date": "2026-12-15", "priority": "P2"}
```

`due_date` is optional; `priority` is P1, P2 or P3; unknown fields are 400.

| Status | Body |
|---|---|
| 201 | `{"ref", "key", "status", "category", "priority", "due_date", "created": true}` |
| 200 | the same for the issue the reference already has, `"created": false` |
| 409 | `{"code": "not_configured"}` or `{"code": "project_unavailable"}` |
| 410 | `{"code": "gone"}`: the issue of this reference was deleted |
| 422 | invalid fields |

## POST /v1/action-items/status

`{"refs": ["ref_..."]}`, at most 100.

200: `{"items": [{"ref", "key", "status", "category", "priority", "due_date"}]}`. A deleted issue is
`{"ref", "gone": true}`; an unknown reference is left out.
