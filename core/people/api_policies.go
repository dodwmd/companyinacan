package people

import (
	"context"
	"net/http"
)

// policyBodyLimit bounds a request that publishes a policy text (maxPolicyBody, encoded).
const policyBodyLimit = 256 << 10

// routesPolicies registers the company policy routes (contract:
// specs/012-people-directory/contracts/people-api.yaml; specs/084-policies).
func (a *API) routesPolicies(route func(pattern string, fn handlerFn)) {
	items := func(v any, err error) (int, any, error) {
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, map[string]any{"items": v}, nil
	}
	route("GET /v1/policies", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		return items(a.Svc.ListPolicies(ctx, ac))
	})
	route("POST /v1/policies", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in PolicyInput
		if err := decodeLimit(r, &in, policyBodyLimit); err != nil {
			return 0, nil, err
		}
		v, err := a.Svc.CreatePolicy(ctx, ac, in)
		return http.StatusCreated, v, err
	})
	route("GET /v1/policies/mine", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		return items(a.Svc.MyPolicies(ctx, ac))
	})
	route("GET /v1/policies/overdue", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		return items(a.Svc.OverduePolicies(ctx, ac))
	})
	route("GET /v1/policies/{id}/versions", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		return items(a.Svc.PolicyVersions(ctx, ac, r.PathValue("id")))
	})
	route("POST /v1/policies/{id}/versions", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in PolicyInput
		if err := decodeLimit(r, &in, policyBodyLimit); err != nil {
			return 0, nil, err
		}
		v, err := a.Svc.PublishPolicyVersion(ctx, ac, r.PathValue("id"), in)
		return http.StatusCreated, v, err
	})
	route("POST /v1/policies/{id}/archive", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		return http.StatusNoContent, nil, a.Svc.ArchivePolicy(ctx, ac, r.PathValue("id"))
	})
	route("GET /v1/policy-versions/{id}", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		v, err := a.Svc.GetPolicyVersion(ctx, ac, r.PathValue("id"))
		return http.StatusOK, v, err
	})
	route("POST /v1/policy-versions/{id}/acknowledge", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		var in struct {
			SHA256 string `json:"sha256"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		k, err := a.Svc.AcknowledgePolicy(ctx, ac, r.PathValue("id"), in.SHA256)
		return http.StatusOK, k, err
	})
	route("GET /v1/policy-versions/{id}/report", func(ctx context.Context, ac Actor, r *http.Request) (int, any, error) {
		rep, err := a.Svc.PolicyCompletion(ctx, ac, r.PathValue("id"))
		return http.StatusOK, rep, err
	})
}
