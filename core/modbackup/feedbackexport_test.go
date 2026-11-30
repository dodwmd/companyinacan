package modbackup_test

import (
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
		sqlExec(t, db, `INSERT INTO audit_log (at, actor, action, resource, fields, outcome, prev, hash) VALUES (?,?,?,?,?,'ok','p','h')`, 100+n, e[0], e[1], e[2], e[3])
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
		if !strings.Contains(files["records/audit_log.jsonl"], "rp-kept") {
			t.Error("other audit entries are missing")
		}
		if m := moduleManifest(t, files); len(m.Warnings) != 0 || !strings.Contains(strings.Join(m.Notes, " "), "feedback") {
			t.Errorf("manifest %+v", m)
		}
	}
}
