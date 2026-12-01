package sqlite

import (
	"context"
	"testing"
	"time"
)

func TestPhase2ReleaseAndCooldown(t *testing.T) {
	ctx := context.Background()
	db := newTempSQLite(t).DB()
	lease := time.Minute
	cooldown := time.Hour

	ok, err := TryClaimPhase2(ctx, db, "h1", lease, cooldown)
	if err != nil || !ok {
		t.Fatalf("initial claim = %v, %v", ok, err)
	}

	// Only the holder can release the lock.
	if err := ReleasePhase2(ctx, db, "intruder"); err != nil {
		t.Fatalf("ReleasePhase2(intruder): %v", err)
	}
	if ok, _ := TryClaimPhase2(ctx, db, "h2", lease, cooldown); ok {
		t.Fatal("claim succeeded after a foreign release")
	}

	if err := ReleasePhase2(ctx, db, "h1"); err != nil {
		t.Fatalf("ReleasePhase2: %v", err)
	}
	ok, err = TryClaimPhase2(ctx, db, "h2", lease, cooldown)
	if err != nil || !ok {
		t.Fatalf("claim after release = %v, %v", ok, err)
	}

	// Only the holder can mark the cooldown.
	if err := MarkPhase2Cooldown(ctx, db, "intruder", cooldown); err != nil {
		t.Fatalf("MarkPhase2Cooldown(intruder): %v", err)
	}
	if err := ReleasePhase2(ctx, db, "h2"); err != nil {
		t.Fatalf("ReleasePhase2(h2): %v", err)
	}
	ok, err = TryClaimPhase2(ctx, db, "h3", lease, cooldown)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("foreign cooldown mark should not block the next claim")
	}

	if err := MarkPhase2Cooldown(ctx, db, "h3", cooldown); err != nil {
		t.Fatalf("MarkPhase2Cooldown: %v", err)
	}
	if err := ReleasePhase2(ctx, db, "h3"); err != nil {
		t.Fatalf("ReleasePhase2(h3): %v", err)
	}
	// The holder marked an active cooldown, so the lock cannot be reclaimed.
	if ok, _ := TryClaimPhase2(ctx, db, "h4", lease, cooldown); ok {
		t.Fatal("claim succeeded during an active cooldown")
	}
}

func TestPruneUnusedPreferences(t *testing.T) {
	ctx := context.Background()
	db := newTempSQLite(t).DB()

	old := time.Now().Add(-40 * 24 * time.Hour)
	fresh := time.Now().Add(-1 * time.Hour)
	for _, row := range []struct {
		id string
		ts time.Time
	}{
		{"old-pref", old},
		{"fresh-pref", fresh},
	} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO preferences (id, user_id, category, key, value, priority, metadata, created_at, updated_at)
			 VALUES (?, 'u', 'c', ?, 'v', 5, '', ?, ?)`,
			row.id, row.id, row.ts, row.ts); err != nil {
			t.Fatal(err)
		}
	}

	if err := PruneUnused(ctx, db, 30); err != nil {
		t.Fatalf("PruneUnused: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM preferences WHERE id = 'old-pref'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale preference not pruned (n=%d, err=%v)", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM preferences WHERE id = 'fresh-pref'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("fresh preference wrongly pruned (n=%d, err=%v)", n, err)
	}
}

func TestIngestMetaDefaults(t *testing.T) {
	ctx := context.Background()
	db := newTempSQLite(t).DB()

	// Unknown session returns a zero cursor.
	if n, err := IngestGetCursor(ctx, db, "unknown"); err != nil || n != 0 {
		t.Fatalf("IngestGetCursor(unknown) = %d, %v", n, err)
	}
	if err := IngestSetCursor(ctx, db, "s", 3); err != nil {
		t.Fatalf("IngestSetCursor: %v", err)
	}
	if n, err := IngestGetCursor(ctx, db, "s"); err != nil || n != 3 {
		t.Fatalf("IngestGetCursor = %d, %v", n, err)
	}

	// An empty rule name is stored as "default".
	if err := IngestIncStat(ctx, db, "s", ""); err != nil {
		t.Fatalf("IngestIncStat: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT count FROM memory_ingest_stats WHERE session_id = 's' AND rule_name = 'default'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("default stat = %d, %v", count, err)
	}
}
