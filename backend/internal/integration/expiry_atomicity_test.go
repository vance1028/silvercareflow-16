package integration

import (
	"fmt"
	"testing"
	"time"

	"eldercare-coordination/internal/repository"
	"eldercare-coordination/internal/service"
)

func TestExpiredCareTaskCareRoundRollsBackOnAuditFailure(t *testing.T) {
	pool, ctx := openDatabase(t)
	defer pool.Close()
	staff := insertStaffMember(t, ctx, pool, "caregiver")
	now := time.Now().UTC()
	svc := service.New(repository.NewPostgres(pool))
	plan, err := svc.CreatePlan(ctx, service.RequestMeta{RequestID: "expiry"}, service.CreatePlanRequest{Code: "ATOMIC-EXPIRY", Name: "Expiry", Timezone: "UTC", StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), CreatedBy: staff, Residents: []repository.ResidentInput{{Code: "ATOMIC-SITE", RoomLabel: "A", RequiredTasks: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	var rejectedID string
	if err := pool.QueryRow(ctx, `INSERT INTO care_tasks(id,plan_id,resident_id,task_code,status,expires_at) VALUES (gen_random_uuid(),$1,$2,'ATOMIC-1','planned',$3) RETURNING id`, plan.Plan.ID, plan.ResidentIDs[0], now.Add(-time.Hour)).Scan(&rejectedID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO care_tasks(id,plan_id,resident_id,task_code,status,expires_at) VALUES (gen_random_uuid(),$1,$2,'ATOMIC-2','planned',$3)`, plan.Plan.ID, plan.ResidentIDs[0], now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	triggerSQL := fmt.Sprintf(`CREATE OR REPLACE FUNCTION reject_second_expiry_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.object_id <> %s::uuid THEN RAISE EXCEPTION 'audit rejected'; END IF; RETURN NEW; END $$; CREATE TRIGGER reject_expiry_audit BEFORE INSERT ON audit_events FOR EACH ROW WHEN (NEW.action='expire') EXECUTE FUNCTION reject_second_expiry_audit()`, quoteLiteral(rejectedID))
	if _, err := pool.Exec(ctx, triggerSQL); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DROP TRIGGER IF EXISTS reject_expiry_audit ON audit_events; DROP FUNCTION IF EXISTS reject_second_expiry_audit()`)
	if _, err := svc.MarkExpiredCareTasks(ctx, now, 10); err == nil {
		t.Fatal("reconciliation unexpectedly succeeded")
	}
	var changed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM care_tasks WHERE plan_id=$1 AND status='rejected'`, plan.Plan.ID).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if changed != 0 {
		t.Fatalf("partially updated care_tasks=%d", changed)
	}
}

func quoteLiteral(value string) string {
	return "'" + value + "'"
}
