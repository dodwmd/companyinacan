package companyexport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/dodwmd/companyinacan/core/exportfmt"
)

// What of can-core's state database an export holds. Every column of every table is named here
// (TestCoreExportClassifiesEveryColumn).

type table = exportfmt.Table

const (
	whySecret   = "credential, key material or sign-in state"
	whyPlumbing = "delivery or job state of the platform, not company data"
)

func plain(name, desc, columns string) table {
	return table{Name: name, Description: desc, Columns: columns}
}

func skip(name, why string) table { return table{Name: name, Skip: why} }

var coreTables = []table{
	{Name: "admin_users", Description: "Accounts that sign in to the admin UI", Columns: "id username created_at auth_source disabled_at email email_set_by",
		Omitted: map[string]string{"password_hash": whySecret, "totp_secret": whySecret, "totp_last_step": whySecret}},
	plain("sso_identities", "Single sign-on identities", "id issuer_hash subject user_id email name groups_json amr_json created_at last_login linked_by email_verified"),
	plain("rbac_assignments", "Role assignments", "subject role scope granted_by granted_at"),
	plain("rbac_overrides", "Changes to the roles' permissions", "role permission effect set_by set_at"),
	{Name: "modules", Description: "Installed modules and their manifests", Columns: "id version namespace service_account state manifest_json updated_at",
		Omitted: map[string]string{"hmac_secret": whySecret, "settings_hash": whyPlumbing, "last_error": whyPlumbing, "content_json": whyPlumbing,
			"pending_json": whyPlumbing, "approved_upgrade": whyPlumbing, "applied_json": whyPlumbing}},
	plain("capability_providers", "Which module provides what", "capability module_id service port schema"),
	plain("primary_providers", "Primary provider per capability", "capability module_id"),
	plain("audit_log", "The hash-chained audit log of the control plane", "seq time actor action target detail prev_hash hash"),
	plain("approval_policies", "Approval policies", "type policy_json updated_at"),
	{Name: "approval_requests", Description: "Approval requests", Columns: "id module_id type requester ref title amount status outcome_reason policy_json created_at expires_at escalate_at escalated decided_at",
		Omitted: map[string]string{"payload_json": "copy of module data, which is exported with the module", "idem_key": whyPlumbing, "request_hash": whyPlumbing}},
	plain("approval_steps", "Steps of requests", "request_id idx stage name quorum status approvers"),
	plain("approval_decisions", "Decisions", "id request_id step_idx actor on_behalf_of kind comment at"),
	plain("approval_delegations", "Delegations", "id delegator delegate from_ts to_ts revoked"),
	plain("notify_prefs", "Notification choices", "subject type channel enabled"),
	plain("notify_settings", "Notification settings", "subject email quiet_start quiet_end tz digest"),
	{Name: "notify_channels", Description: "Outbound webhook channels", Columns: "name", Omitted: map[string]string{"url": whySecret}},
	{Name: "outbound_webhooks", Description: "Outbound webhook subscriptions (not their addresses or signing secrets)", Columns: "id name events state disabled_reason created_by created_at",
		Omitted: map[string]string{"url": whySecret, "secret_sealed": whySecret, "failures": whyPlumbing, "retry_after": whyPlumbing, "dropped": whyPlumbing,
			"last_success_at": whyPlumbing, "last_failure_at": whyPlumbing, "last_error": whyPlumbing}},
	{Name: "company_changes", Description: "Changes to company.yaml made in the admin UI (credentials in them redacted)", Columns: "id actor created_at base_version patch_json acks_json summary state applied_at run_id",
		Rewrite: map[string]func(string) string{"patch_json": redactPatch}},
	plain("site_drafts", "Website changes previewed in the admin UI", "id actor created_at kind base_hash site_json state"),
	plain("site_revisions", "Published versions of the website's content", "id created_at actor kind hash site_json"),
	{Name: "api_tokens", Description: "Personal access tokens issued (not the tokens)", Columns: "id name module_id subject permissions created_by created_at expires_at revoked_at",
		Omitted: map[string]string{"token_hash": whySecret}},
	{Name: "offboarded_parties", Description: "People whose access was ended", Columns: "party_id effective_date recorded_at",
		Omitted: map[string]string{"subject_ref": "unkeyed hash of an account name, which may since have been erased"}},
	skip("sessions", whySecret), skip("login_attempts", whySecret), skip("login_tickets", whySecret), skip("ui_launch_sessions", whySecret),
	skip("user_invites", whySecret), skip("push_subscriptions", whySecret), skip("push_vapid", whySecret), skip("module_pending_secrets", whySecret),
	skip("secret_rotations", whyPlumbing), skip("subscriptions", whyPlumbing), skip("deliveries", whyPlumbing), skip("delivery_attempts", whyPlumbing),
	skip("events", "event payloads may name what has since been erased; the modules' records are authoritative"),
	skip("event_dedupe", whyPlumbing), skip("lead_links", whyPlumbing), skip("apply_runs", whyPlumbing), skip("reconcile_status", whyPlumbing),
	skip("wizard_state", whyPlumbing), skip("notifications", "transient messages; they may name what has since been erased"),
	skip("notify_deliveries", whyPlumbing), skip("email_outbox", "mail in transit, blanked once sent"),
	skip("deleted_users", "erasure bookkeeping; it names deleted accounts"), skip("schema_migrations", "database schema version"),
}

// coreParts is what of can-core's own part is read before anything of an export is written, so
// that a failure to read it is still answered with an error and not with a broken download.
type coreParts struct {
	company, site []byte
	hasCompany    bool
	warnings      []string
	db            *sql.DB
}

// readCore reads company.yaml and the published site and opens the state database. A part that
// cannot be read fails the export (D5): it is never silently missing.
func (s *Service) readCore(ctx context.Context) (p coreParts, err error) {
	if s.CompanyFile != "" {
		b, err := os.ReadFile(s.CompanyFile)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			p.warnings = append(p.warnings, "no company.yaml has been applied to this server")
		case err != nil:
			return p, fmt.Errorf("company.yaml: %w", err)
		default:
			if p.company, err = redactYAML(b); err != nil {
				return p, errors.New("company.yaml cannot be parsed, so it cannot be redacted: fix it, or leave can-core's data out (--skip core)")
			}
			p.hasCompany = true
		}
	}
	if s.Site != nil {
		b, err := s.Site(ctx)
		switch {
		case errors.Is(err, ErrNoSite):
			p.warnings = append(p.warnings, ErrNoSite.Error())
		case err != nil:
			return p, fmt.Errorf("the published website cannot be read (leave can-core's data out with --skip core): %w", err)
		default:
			p.site = b
		}
	}
	p.db, err = s.stateDB()
	return p, err
}

// writeCore writes company.yaml, the published site and can-core's tables.
func (s *Service) writeCore(ctx context.Context, a *exportfmt.Archive, p coreParts) (warnings []string, err error) {
	if p.hasCompany {
		if err := a.Bytes("company/company.yaml", p.company); err != nil {
			return nil, err
		}
	}
	if p.site != nil {
		if err := a.Bytes("site/published.tar.gz", p.site); err != nil {
			return nil, err
		}
	}
	// One read transaction: both passes over every table see the same rows.
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	_, w, err := exportfmt.Database(ctx, a, tx, coreTables, exportfmt.Options{Dir: "company"})
	return append(p.warnings, w...), err
}
