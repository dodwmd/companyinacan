package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Outbound webhooks (specs/081-outbound-webhooks).

// OutboundPrefix starts the module_id of a delivery to an outbound webhook.
const OutboundPrefix = "webhook:"

// Outbound webhook states and the reasons one is disabled.
const (
	WebhookEnabled  = "enabled"
	WebhookDisabled = "disabled"

	ReasonOperator = "operator" // someone switched it off
	ReasonFailures = "failures" // it failed too often
	ReasonSecret   = "secret"   // its signing secret cannot be opened
	ReasonRestore  = "restore"  // the server was restored from a backup
)

// OutboundWebhook is one subscription.
type OutboundWebhook struct {
	ID, Name, URL         string
	Events                []string
	SecretSealed          string
	State, DisabledReason string
	Failures, Dropped     int
	RetryAfter            time.Time
	LastSuccess           time.Time
	LastFailure           time.Time
	LastError, CreatedBy  string
	CreatedAt             time.Time
}

const outboundColumns = `id,name,url,events,secret_sealed,state,disabled_reason,failures,retry_after,dropped,last_success_at,last_failure_at,last_error,created_by,created_at`

func optionalTime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

func scanOutbound(row interface{ Scan(...any) error }) (OutboundWebhook, error) {
	var w OutboundWebhook
	var events string
	var retry, ok, failed, created int64
	err := row.Scan(&w.ID, &w.Name, &w.URL, &events, &w.SecretSealed, &w.State, &w.DisabledReason, &w.Failures, &retry, &w.Dropped, &ok, &failed, &w.LastError, &w.CreatedBy, &created)
	w.Events = strings.Split(events, ",")
	w.RetryAfter, w.LastSuccess, w.LastFailure, w.CreatedAt = optionalTime(retry), optionalTime(ok), optionalTime(failed), time.Unix(created, 0)
	return w, notFound(err)
}

// OutboundWebhooks lists the subscriptions, oldest first.
func (db *DB) OutboundWebhooks(ctx context.Context) ([]OutboundWebhook, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+outboundColumns+` FROM outbound_webhooks ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutboundWebhook
	for rows.Next() {
		w, err := scanOutbound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// OutboundWebhook returns one subscription.
func (db *DB) OutboundWebhook(ctx context.Context, id string) (OutboundWebhook, error) {
	return scanOutbound(db.QueryRowContext(ctx, `SELECT `+outboundColumns+` FROM outbound_webhooks WHERE id=?`, id))
}

// InsertOutboundWebhookTx stores a new enabled subscription; false means there are already limit.
func InsertOutboundWebhookTx(ctx context.Context, tx *sql.Tx, w OutboundWebhook, limit int) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO outbound_webhooks(id,name,url,events,secret_sealed,state,created_by,created_at)
		SELECT ?,?,?,?,?,?,?,? WHERE (SELECT COUNT(*) FROM outbound_webhooks) < ?`,
		w.ID, w.Name, w.URL, strings.Join(w.Events, ","), w.SecretSealed, WebhookEnabled, w.CreatedBy, w.CreatedAt.Unix(), limit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetOutboundSecretTx replaces the sealed signing secret.
func SetOutboundSecretTx(ctx context.Context, tx *sql.Tx, id, sealed string) error {
	return oneRow(tx.ExecContext(ctx, `UPDATE outbound_webhooks SET secret_sealed=? WHERE id=?`, sealed, id))
}

// EnableOutboundTx switches a subscription on with a clean failure count.
func EnableOutboundTx(ctx context.Context, tx *sql.Tx, id string) error {
	return oneRow(tx.ExecContext(ctx, `UPDATE outbound_webhooks SET state=?, disabled_reason='', failures=0, retry_after=0, dropped=0 WHERE id=?`, WebhookEnabled, id))
}

// DisableOutboundTx switches a subscription off and gives up its waiting deliveries, which stay in
// the delivery log as dead and can be requeued.
func DisableOutboundTx(ctx context.Context, tx *sql.Tx, id, reason string) error {
	if err := oneRow(tx.ExecContext(ctx, `UPDATE outbound_webhooks SET state=?, disabled_reason=? WHERE id=?`, WebhookDisabled, reason, id)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE deliveries SET status=? WHERE module_id=? AND status=?`, StatusDead, OutboundPrefix+id, StatusPending)
	return err
}

// DeleteOutboundTx removes a subscription and its delivery log.
func DeleteOutboundTx(ctx context.Context, tx *sql.Tx, id string) error {
	if err := oneRow(tx.ExecContext(ctx, `DELETE FROM outbound_webhooks WHERE id=?`, id)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM deliveries WHERE module_id=?`, OutboundPrefix+id)
	return err
}

// OutboundSucceeded ends a subscription's run of failures.
func (db *DB) OutboundSucceeded(ctx context.Context, id string, at time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE outbound_webhooks SET failures=0, retry_after=0, last_success_at=?, last_error='' WHERE id=?`, at.Unix(), id)
	return err
}

// OutboundFailed counts a failed attempt, holds the subscription back for the time wait returns
// for the new count, and returns that count.
func (db *DB) OutboundFailed(ctx context.Context, id string, at time.Time, problem string, wait func(int) time.Duration) (int, error) {
	var n int
	err := db.InTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `UPDATE outbound_webhooks SET failures=failures+1, last_failure_at=?, last_error=? WHERE id=? RETURNING failures`,
			at.Unix(), problem, id).Scan(&n); err != nil {
			return notFound(err)
		}
		_, err := tx.ExecContext(ctx, `UPDATE outbound_webhooks SET retry_after=? WHERE id=?`, at.Add(wait(n)).Unix(), id)
		return err
	})
	return n, err
}

// OutboundDropped counts an event that was not queued because the queue was full.
func (db *DB) OutboundDropped(ctx context.Context, id string) error {
	_, err := db.ExecContext(ctx, `UPDATE outbound_webhooks SET dropped=dropped+1 WHERE id=?`, id)
	return err
}

// OutboundPending counts the waiting deliveries of a subscription.
func (db *DB) OutboundPending(ctx context.Context, id string) (n int, err error) {
	err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deliveries WHERE module_id=? AND status=?`, OutboundPrefix+id, StatusPending).Scan(&n)
	return n, err
}

// DueOutbound names the enabled subscriptions that have a delivery due, longest waiting first.
func (db *DB) DueOutbound(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT w.id FROM outbound_webhooks w JOIN deliveries d ON d.module_id=?||w.id
		WHERE w.state=? AND w.retry_after<=? AND d.status=? AND d.next_attempt_at<=?
		GROUP BY w.id ORDER BY MIN(d.next_attempt_at), w.id`, OutboundPrefix, WebhookEnabled, now.Unix(), StatusPending, now.Unix())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// DueOutboundDeliveries returns the due deliveries of one subscription, oldest first.
func (db *DB) DueOutboundDeliveries(ctx context.Context, id string, now time.Time, limit int) ([]Delivery, error) {
	rows, err := db.QueryContext(ctx, `SELECT d.id,d.module_id,d.url,d.status,d.attempts,d.next_attempt_at,e.id,e.type,e.time,e.source,e.data_json
		FROM deliveries d JOIN events e ON e.id=d.event_id
		WHERE d.module_id=? AND d.status=? AND d.next_attempt_at<=? ORDER BY d.next_attempt_at, d.id LIMIT ?`, OutboundPrefix+id, StatusPending, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		var next, et int64
		if err := rows.Scan(&d.ID, &d.ModuleID, &d.URL, &d.Status, &d.Attempts, &next, &d.Event.ID, &d.Event.Type, &et, &d.Event.Source, &d.Event.DataJSON); err != nil {
			return nil, err
		}
		d.NextAttemptAt, d.Event.Time = time.Unix(next, 0), time.Unix(et, 0)
		out = append(out, d)
	}
	return out, rows.Err()
}

// PruneOutboundDeliveries removes the delivery log of outbound webhooks for events older than
// before, whatever its state. The events themselves stay for PruneEvents.
func (db *DB) PruneOutboundDeliveries(ctx context.Context, before time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM deliveries WHERE module_id LIKE 'webhook:%' AND event_id IN (SELECT id FROM events WHERE time < ?)`, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
