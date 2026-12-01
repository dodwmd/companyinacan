# Web UI routes (specs/075)

Served by `can-board` when `ui.enabled`. `Module` is the instance that serves the route (`both`: either).
Everything but `/login`, `/static` and the manifest needs a session; every `POST` needs the CSRF token and a
same-origin request. `Step-up`: a ticked box and the sign-in token typed again (token session) or an admin
sign-in of the last 5 minutes (launch ticket); `dissolve` only when the posted status is `dissolved`.
`{sub}` is a filing id. A test compares this table with the code.

| Route | Module | Step-up |
|---|---|---|
| `GET /login` | both | no |
| `POST /login` | both | no |
| `GET /login/ticket` | both | no |
| `POST /login/ticket` | both | no |
| `POST /logout` | both | no |
| `GET /{$}` | both | no |
| `GET /entities` | entity | no |
| `POST /entities` | entity | no |
| `GET /entities/{id}` | entity | no |
| `GET /entities/{id}/identifiers` | entity | no |
| `POST /entities/{id}/status` | entity | dissolve |
| `POST /entities/{id}/contacts` | entity | no |
| `POST /entities/{id}/documents` | entity | no |
| `POST /entities/{id}/share-classes` | entity | no |
| `GET /entities/{id}/registers/{register}` | entity | no |
| `POST /entities/{id}/registers/{register}` | entity | yes |
| `POST /entities/{id}/registers/{register}/attest` | entity | yes |
| `GET /entities/{id}/filings` | entity | no |
| `POST /entities/{id}/obligations` | entity | no |
| `GET /entities/{id}/filings/{sub}` | entity | no |
| `POST /entities/{id}/filings/{sub}` | entity | yes |
| `GET /filings` | entity | no |
| `GET /bodies` | board | no |
| `POST /bodies` | board | no |
| `GET /bodies/{id}` | board | no |
| `POST /bodies/{id}/members` | board | no |
| `POST /bodies/{id}/members/end` | board | no |
| `POST /bodies/{id}/meetings` | board | no |
| `POST /bodies/{id}/resolutions` | board | no |
| `GET /meetings/{id}` | board | no |
| `POST /meetings/{id}/status` | board | no |
| `POST /meetings/{id}/agenda` | board | no |
| `POST /meetings/{id}/attendance` | board | no |
| `POST /meetings/{id}/pack` | board | no |
| `POST /meetings/{id}/pack/issue` | board | no |
| `POST /meetings/{id}/minutes` | board | no |
| `POST /meetings/{id}/actions` | board | no |
| `GET /minutes/{id}` | board | no |
| `POST /minutes/{id}` | board | no |
| `POST /minutes/{id}/approve` | board | yes |
| `GET /resolutions/{id}` | board | no |
| `POST /resolutions/{id}/amend` | board | no |
| `POST /resolutions/{id}/propose` | board | no |
| `POST /resolutions/{id}/conflicts` | board | no |
| `POST /resolutions/{id}/open-vote` | board | no |
| `POST /resolutions/{id}/vote` | board | yes |
| `POST /resolutions/{id}/close` | board | yes |
| `POST /resolutions/{id}/withdraw` | board | yes |
| `GET /actions` | board | no |
| `POST /actions/{id}` | board | no |
| `GET /static/{file}` | both | no |
| `GET /manifest.webmanifest` | both | no |
