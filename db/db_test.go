package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type schemaExecFunc func(context.Context, string, ...any) (sql.Result, error)

func (f schemaExecFunc) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return f(ctx, query, args...)
}

func TestApplySchemaRetriesOnlyDeadlocks(t *testing.T) {
	deadlockAttempts := 0
	delays := []time.Duration{}
	err := applySchemaWithRetry(t.Context(), schemaExecFunc(func(context.Context, string, ...any) (sql.Result, error) {
		deadlockAttempts++
		if deadlockAttempts < 3 {
			return nil, &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
		}
		return nil, nil
	}), func(delay time.Duration) {
		delays = append(delays, delay)
	})
	if err != nil {
		t.Fatal(err)
	}
	if deadlockAttempts != 3 {
		t.Fatalf("schema attempts=%d, want 3", deadlockAttempts)
	}
	if len(delays) != 2 || delays[0] != schemaDeadlockRetryDelays[0] || delays[1] != schemaDeadlockRetryDelays[1] {
		t.Fatalf("schema retry delays=%v", delays)
	}

	nonRetryable := errors.New("permission denied")
	nonRetryableAttempts := 0
	err = applySchemaWithRetry(t.Context(), schemaExecFunc(func(context.Context, string, ...any) (sql.Result, error) {
		nonRetryableAttempts++
		return nil, nonRetryable
	}), func(time.Duration) {
		t.Fatal("non-deadlock error must not be retried")
	})
	if !errors.Is(err, nonRetryable) || nonRetryableAttempts != 1 {
		t.Fatalf("non-retryable result: attempts=%d err=%v", nonRetryableAttempts, err)
	}
}

// testDSN returns the configured DSN, skipping the test when neither the env var
// nor a config file supplies one (DSN no longer has a built-in default).
func testDSN(t *testing.T) string {
	t.Helper()
	dsn, _, err := DSN()
	if err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	return dsn
}

// TestOpenSeed opens the live dev PG, applies schema, seeds, and verifies the
// builtin agents + their variable catalog exist. Skips if PG is unreachable.
func TestOpenSeed(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	wantAgents := len(builtinAgents)
	var agents int
	if err := d.QueryRow(`SELECT count(*) FROM agents WHERE builtin`).Scan(&agents); err != nil {
		t.Fatal(err)
	}
	if agents != wantAgents {
		t.Fatalf("want %d builtin agents, got %d", wantAgents, agents)
	}

	// planner should have at least its seeded catalog vars
	wantPlannerVars := 0
	for _, a := range builtinAgents {
		if a.key == "planner" {
			wantPlannerVars = len(a.vars)
			break
		}
	}
	var plannerVars int
	if err := d.QueryRow(`
SELECT count(*) FROM agent_prompt_vars v
JOIN agents a ON a.id = v.agent_id
WHERE a.key = 'planner'`).Scan(&plannerVars); err != nil {
		t.Fatal(err)
	}
	if plannerVars < wantPlannerVars {
		t.Fatalf("want at least %d planner vars, got %d", wantPlannerVars, plannerVars)
	}

	// re-open must be idempotent (no duplicate agents)
	d2, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if err := d2.QueryRow(`SELECT count(*) FROM agents WHERE builtin`).Scan(&agents); err != nil {
		t.Fatal(err)
	}
	if agents != wantAgents {
		t.Fatalf("after re-open want %d agents, got %d", wantAgents, agents)
	}
}

// TestBuiltinSkillVisibilityMatchesShippedSkills verifies every entry in
// builtinSkillVisibility corresponds to a real shipped skill directory with
// SKILL.md and valid builtin agent keys (runs without PostgreSQL).
func TestBuiltinSkillVisibilityMatchesShippedSkills(t *testing.T) {
	if len(builtinSkillVisibility) == 0 {
		t.Fatal("builtinSkillVisibility must not be empty")
	}
	validAgents := make(map[string]bool, len(builtinAgents))
	for _, a := range builtinAgents {
		validAgents[a.key] = true
	}
	skillsRoot := filepath.Join("..", "skills")
	for skillName, agentKeys := range builtinSkillVisibility {
		skillMD := filepath.Join(skillsRoot, skillName, "SKILL.md")
		if _, err := os.Stat(skillMD); err != nil {
			t.Errorf("builtinSkillVisibility references %q but %s is missing: %v", skillName, skillMD, err)
		}
		if len(agentKeys) == 0 {
			t.Errorf("builtinSkillVisibility[%q] has no agent keys", skillName)
		}
		for _, k := range agentKeys {
			if !validAgents[k] {
				t.Errorf("builtinSkillVisibility[%q] references unknown builtin agent %q", skillName, k)
			}
		}
	}
}

// TestSeedBuiltinSkillVisibilityRespectsUserToggleOff verifies newly built-in
// skills are seeded to their default agents and a user's toggle-off is NOT
// resurrected on subsequent startups. Skips when PostgreSQL is unavailable.
func TestSeedBuiltinSkillVisibilityRespectsUserToggleOff(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	worker, err := d.GetAgentByKey("worker")
	if err != nil || worker == nil {
		t.Fatalf("worker agent missing: %v", err)
	}
	const probeSkill = "ck-router"

	// Ensure seeded on open (even if previously toggled off before this test,
	// reset its seed flag just for this test and restore original state on cleanup).
	hadBefore := false
	if names, err := d.AgentSkillNames(worker.ID); err == nil {
		hadBefore = slices.Contains(names, probeSkill)
	}
	t.Cleanup(func() {
		_ = d.ToggleSkillVisibility(worker.ID, probeSkill, hadBefore)
		_ = d.SetSetting("builtin_skill_seed:"+probeSkill, "done")
	})

	if _, err := d.Exec(`DELETE FROM settings WHERE key=$1`, "builtin_skill_seed:"+probeSkill); err != nil {
		t.Fatal(err)
	}
	if err := d.ToggleSkillVisibility(worker.ID, probeSkill, false); err != nil {
		t.Fatal(err)
	}
	if err := d.seedBuiltinSkillVisibility(); err != nil {
		t.Fatalf("seedBuiltinSkillVisibility: %v", err)
	}
	names, err := d.AgentSkillNames(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, probeSkill) {
		t.Fatalf("expected %q to be seeded for worker, got %v", probeSkill, names)
	}

	// Simulate user disabling the skill in UI, then restarting (re-running seed).
	if err := d.ToggleSkillVisibility(worker.ID, probeSkill, false); err != nil {
		t.Fatal(err)
	}
	if err := d.seedBuiltinSkillVisibility(); err != nil {
		t.Fatalf("second seedBuiltinSkillVisibility: %v", err)
	}
	names, err = d.AgentSkillNames(worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(names, probeSkill) {
		t.Fatalf("user toggle-off of %q was resurrected on restart", probeSkill)
	}
}
