package modbackup_test

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The person an export goes to may be the one the feedback is about: no peer or upward feedback is
// in it, nor who was asked or who answered, with or without the sealed fields.
func TestExportHoldsNoFeedback(t *testing.T) {
	i := newInstance(t, serviceDBs["can-people"])
	create(t, "can-people", i)
	db := sqlDB(t, i.db)
	sqlExec(t, db, `PRAGMA foreign_keys = OFF`)
	for _, anonymity := range []string{"anonymous", "attributed"} {
		sqlExec(t, db, `INSERT INTO review_cycles (id, name, state, questions, anonymity, min_responses, rating_max, created_by, created_at) VALUES (?,?,'open','[]',?,3,5,'hr',1)`,
			"cy-"+anonymity, anonymity, anonymity)
		sqlExec(t, db, `INSERT INTO review_participants (id, cycle_id, person_id, created_at, updated_at) VALUES (?,?,'subject',1,1)`, "rp-"+anonymity, "cy-"+anonymity)
		for _, n := range []string{"1", "2", "3"} {
			var by any
			if anonymity == "attributed" {
				by = "LEAK-attributed-" + n
			}
			sqlExec(t, db, `INSERT INTO review_requests (id, participant_id, reviewer_id, kind, status, proposed_by, created_at) VALUES (?,?,?,'upward','submitted','hr',1)`,
				"LEAK-request-"+anonymity+n, "rp-"+anonymity, "LEAK-reviewer-"+n)
			sqlExec(t, db, `INSERT INTO review_responses (id, participant_id, kind, reviewer_id, answers_sealed) VALUES (?,?,'upward',?,'LEAK-answers')`,
				"LEAK-response-"+anonymity+n, "rp-"+anonymity, by)
		}
	}
	for n, e := range [][4]string{
		{"anonymous-reviewer", "write", "review-cycle:LEAK-cycle", "feedback"},
		{"LEAK-actor", "write", "feedback-request:frq_1", "feedback"},
		{"LEAK-denied", "write", "feedback-request:frq_2", ""},
		{"hr", "read", "review:rp-kept", "feedback,manager"},
	} {
		sqlExec(t, db, `INSERT INTO audit_log (at, actor, action, resource, fields, outcome, prev, hash) VALUES (?,?,?,?,?,'ok',?,?)`,
			100+n, e[0], e[1], e[2], e[3], fmt.Sprintf("CHAIN-%d", n), fmt.Sprintf("CHAIN-%d", n+1))
	}
	check(t, db.Close())
	ring := filepath.Join(i.dir, "keyring")
	check(t, os.WriteFile(ring, []byte(keyring), 0o600))
	cfg, err := os.ReadFile(i.cfg)
	check(t, err)
	check(t, os.WriteFile(i.cfg, append(cfg, []byte("keyring_file: "+ring+"\n")...), 0o600))
	for _, flags := range [][]string{nil, {"-include-sealed"}} {
		files := export(t, "can-people", i, nil, flags...)
		for name, body := range files {
			if strings.Contains(body, "LEAK") || strings.Contains(body, "anonymous-reviewer") {
				t.Errorf("%v: %s holds feedback:\n%s", flags, name, body)
			}
		}
		// Neither the chain nor the sequence, which would give the left out entries back.
		log := files["records/audit_log.jsonl"]
		if !strings.Contains(log, "rp-kept") {
			t.Error("other audit entries are missing")
		}
		header, _, _ := strings.Cut(files["records/audit_log.csv"], "\n")
		if header != "at,actor,action,resource,fields,outcome" {
			t.Errorf("audit log columns: %s", header)
		}
		for name, body := range files {
			if strings.Contains(body, "CHAIN-") {
				t.Errorf("%s holds a chain hash", name)
			}
		}
		if strings.Contains(log, `"seq"`) {
			t.Error("the audit log holds sequence numbers")
		}
		if m := moduleManifest(t, files); len(m.Warnings) != 0 || !strings.Contains(strings.Join(m.Notes, " "), "feedback") {
			t.Errorf("manifest %+v", m)
		}
	}
}

// scratch opens a service's fresh database for rows put in by hand.
func scratch(t *testing.T, binary string) (instance, *sql.DB) {
	t.Helper()
	i := newInstance(t, serviceDBs[binary])
	create(t, binary, i)
	db := sqlDB(t, i.db)
	sqlExec(t, db, `PRAGMA foreign_keys = OFF`)
	sqlExec(t, db, `PRAGMA ignore_check_constraints = ON`)
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'trigger'`)
	check(t, err)
	var triggers []string
	for rows.Next() {
		var n string
		check(t, rows.Scan(&n))
		triggers = append(triggers, n)
	}
	check(t, rows.Close())
	for _, n := range triggers {
		sqlExec(t, db, `DROP TRIGGER `+n)
	}
	return i, db
}

// set inserts a row of a table with a primary key of text, then gives it the values of kv (column,
// value, ...).
func set(t *testing.T, db *sql.DB, table string, n int, kv ...any) {
	t.Helper()
	insertRow(t, db, table, n)
	var key string
	check(t, db.QueryRow(`SELECT name FROM pragma_table_info(?) WHERE pk = 1`, table).Scan(&key))
	id := fmt.Sprintf("x%d-%s", n, key)
	for i := 0; i < len(kv); i += 2 {
		sqlExec(t, db, `UPDATE `+table+` SET `+kv[i].(string)+` = ? WHERE `+key+` = ?`, kv[i+1], id)
		if kv[i] == key {
			id = kv[i+1].(string)
		}
	}
}

// No hash of something that is withheld or erased leaves: unkeyed, over values that can be guessed,
// it would give the value back.
func TestExportHoldsNoHashOfWhatItWithholds(t *testing.T) {
	erased := "person-" + strings.Repeat("0a", 20)
	for binary, c := range map[string]struct {
		put  func(db *sql.DB)
		gone []string
		kept string
	}{
		"can-work": {func(db *sql.DB) {
			sqlExec(t, db, `INSERT INTO audit_log (actor, action, target, detail, at) VALUES ('KEPT','person.erase',?,'{}',1)`, erased)
		}, []string{erased}, "KEPT"},
		"can-people": {func(db *sql.DB) {
			set(t, db, "review_participants", 1, "touched_by", `["ORACLE"]`, "approval_ref", "KEPT")
		}, []string{"ORACLE"}, "KEPT"},
		"can-board": {func(db *sql.DB) {
			set(t, db, "resolution_versions", 1, "content_sha256", "ORACLE-res", "created_by", "KEPT")
			set(t, db, "minutes", 2, "content_sha256", "ORACLE-min")
		}, []string{"ORACLE"}, "KEPT"},
		"can-finance": {func(db *sql.DB) {
			for n, who := range []string{"ORACLE", "KEPT"} {
				sqlExec(t, db, `INSERT INTO signing_envelopes (id, contract_id, version, sha256, title, ordered, link_days, status, sender, created_at, chain_head, scrubbed) VALUES (?,1,1,'s',?,0,1,'revoked','x',1,?,?)`,
					n+1, "envelope", who+"-head", 1-n)
				sqlExec(t, db, `INSERT INTO signing_events (envelope_id, seq, kind, signer_id, data, at, prev_hash, hash) VALUES (?,1,'sent',0,?,1,'',?)`,
					n+1, who+"-data", who+"-hash")
			}
		}, []string{"ORACLE"}, "KEPT-head"},
		"can-files": {func(db *sql.DB) {
			for n, id := range []string{"ORACLE", "KEPT"} {
				set(t, db, "files", n, "id", id+"-file", "status", []string{"purging", "active"}[n])
				set(t, db, "shares", n+2, "id", id+"-share", "file_id", id+"-file")
				set(t, db, "share_grants", n+4, "share_id", id+"-share")
			}
		}, []string{"ORACLE"}, "KEPT-share"},
	} {
		t.Run(binary, func(t *testing.T) {
			i, db := scratch(t, binary)
			c.put(db)
			check(t, db.Close())
			var all strings.Builder
			for name, body := range export(t, binary, i, nil) {
				if strings.HasPrefix(name, "records/") {
					all.WriteString(body)
				}
			}
			for _, g := range c.gone {
				if strings.Contains(all.String(), g) {
					t.Errorf("%s is in the export", g)
				}
			}
			if !strings.Contains(all.String(), c.kept) {
				t.Errorf("%s is missing: %s", c.kept, all.String())
			}
		})
	}
}
