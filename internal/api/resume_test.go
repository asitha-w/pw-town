package api

import (
	"context"
	"testing"
)

// Asking again on a Case whose investigation failed resumes that investigation; on one whose
// investigation was cancelled, it ends it and starts a new one.
func TestReinvestigateResumesFailed(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	for _, q := range []string{
		`insert into town.cases (id, key, title, source) values ('cs-fail', 'shop/fail', 't', 'overseer'), ('cs-cncl', 'shop/cncl', 't', 'overseer')`,
		`insert into town.investigations (id, case_id, started_by, goal) values ('ikfail1', 'cs-fail', 'overseer', 'g'), ('ikcncl1', 'cs-cncl', 'overseer', 'g')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, application_version, queue_name, executor_id) values
			('ikfail1', 'ERROR', 'investigation', 'town-8', 'core', 'core'), ('ikcncl1', 'CANCELLED', 'investigation', 'town-8', 'core', 'core')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for caseID, same := range map[string]bool{"cs-fail": true, "cs-cncl": false} {
		var out map[string]string
		if err := post(ctx, l.session, "/v1/cases/"+caseID+"/reinvestigate", map[string]string{}, &out); err != nil {
			t.Fatal(err)
		}
		old := map[string]string{"cs-fail": "ikfail1", "cs-cncl": "ikcncl1"}[caseID]
		if (out["investigation"] == old) != same {
			t.Errorf("%s: investigation %s, the old one was %s", caseID, out["investigation"], old)
		}
	}
	var outcome string
	db.QueryRow(ctx, `select coalesce(outcome, '') from town.investigations where id = 'ikcncl1'`).Scan(&outcome)
	if outcome != "stopped" {
		t.Errorf("the cancelled investigation is %q, want stopped", outcome)
	}
}
