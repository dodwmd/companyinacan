package people

import (
	"context"
	"net/http"
	"strconv"
)

// routesAssets adds the equipment register (specs/083-assets).
func (a *API) routesAssets(route func(string, handlerFn)) {
	route("GET /v1/assets", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		items, next, err := a.Svc.ListAssets(ctx, ac, qint(r, "cursor"), limit)
		out := map[string]any{"items": items}
		if next > 0 {
			out["next_cursor"] = strconv.FormatInt(next, 10)
		}
		return http.StatusOK, out, err
	})
	route("POST /v1/assets", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in AssetInput
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		x, err := a.Svc.CreateAsset(ctx, ac, in)
		return http.StatusCreated, x, err
	})
	route("GET /v1/assets/leavers", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		rep, err := a.Svc.AssetLeavers(ctx, ac)
		return http.StatusOK, rep, err
	})
	route("GET /v1/assets/{id}", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		x, err := a.Svc.GetAsset(ctx, ac, r.PathValue("id"))
		return http.StatusOK, x, err
	})
	route("POST /v1/assets/{id}/assign", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in struct {
			PersonID string `json:"person_id"`
			Date     string `json:"date"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		x, err := a.Svc.AssignAsset(ctx, ac, r.PathValue("id"), in.PersonID, in.Date)
		return http.StatusOK, x, err
	})
	route("POST /v1/assets/{id}/return", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in struct {
			AssignmentID string `json:"assignment_id"`
			Date         string `json:"date"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		x, err := a.Svc.ReturnAsset(ctx, ac, r.PathValue("id"), in.AssignmentID, in.Date)
		return http.StatusOK, x, err
	})
	route("POST /v1/assets/{id}/retire", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in struct {
			NotReturned string `json:"not_returned_assignment_id"`
			Date        string `json:"date"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		x, err := a.Svc.RetireAsset(ctx, ac, r.PathValue("id"), in.NotReturned, in.Date)
		return http.StatusOK, x, err
	})
	route("GET /v1/people/{id}/assets", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		x, err := a.Svc.AssetsOfPerson(ctx, ac, r.PathValue("id"))
		return http.StatusOK, x, err
	})
}
