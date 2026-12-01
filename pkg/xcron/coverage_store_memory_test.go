package xcron

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func memTestJob(id string, createdAt time.Time) *Job {
	return &Job{
		ID:        id,
		Name:      id,
		Type:      JobTypeOneShot,
		Status:    JobStatusPending,
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
		NextRunAt: createdAt,
	}
}

func jobIDs(jobs []*Job) []string {
	ids := make([]string, 0, len(jobs))
	for _, job := range jobs {
		ids = append(ids, job.ID)
	}
	return ids
}

func equalIDs(got []*Job, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for i, job := range got {
		if job.ID != want[i] {
			return false
		}
	}
	return true
}

func TestMemoryJobStoreSaveGetCopySemantics(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	if store == nil {
		t.Fatal("NewMemoryJobStore returned nil")
	}

	job := memTestJob("j1", time.Unix(100, 0))
	job.Name = "original"
	if err := store.Save(ctx, job); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Mutating the caller's job must not change the stored copy.
	job.Name = "mutated-after-save"

	got, err := store.Get(ctx, "j1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Name != "original" {
		t.Errorf("stored Name = %q, want original", got.Name)
	}

	// Mutating the returned copy must not change the store either.
	got.Name = "mutated-return"
	again, err := store.Get(ctx, "j1")
	if err != nil {
		t.Fatalf("Get again: %v", err)
	}
	if again.Name != "original" {
		t.Errorf("second Get Name = %q, want original", again.Name)
	}

	if _, err := store.Get(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "job not found") {
		t.Fatalf("Get(missing) error = %v, want job not found", err)
	}
}

func TestMemoryJobStoreDelete(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	if err := store.Save(ctx, memTestJob("j1", time.Unix(1, 0))); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "j1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(ctx, "j1"); err == nil {
		t.Fatal("job still present after Delete")
	}
	if err := store.Delete(ctx, "j1"); err == nil || !strings.Contains(err.Error(), "job not found") {
		t.Fatalf("Delete missing error = %v, want job not found", err)
	}
}

func TestMemoryJobStoreListOrderingAndPagination(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	base := time.Unix(1000, 0)
	const total = 55
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("j%02d", i)
		if err := store.Save(ctx, memTestJob(id, base.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name       string
		offset     int
		limit      int
		wantCount  int64
		wantLen    int
		wantFirst  string
		wantLastID string
	}{
		{"first page", 0, 10, total, 10, "j54", "j45"},
		{"second page", 5, 10, total, 10, "j49", "j40"},
		{"default limit", 0, 0, total, 50, "j54", "j05"},
		{"limit larger than remaining", 0, 100, total, total, "j54", "j00"},
		{"offset beyond end", 100, 10, total, 0, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jobs, count, err := store.List(ctx, tt.offset, tt.limit)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if count != tt.wantCount {
				t.Errorf("count = %d, want %d", count, tt.wantCount)
			}
			if len(jobs) != tt.wantLen {
				t.Fatalf("len = %d, want %d", len(jobs), tt.wantLen)
			}
			if jobs == nil {
				t.Fatal("List returned a nil slice")
			}
			if tt.wantLen > 0 {
				if jobs[0].ID != tt.wantFirst {
					t.Errorf("first = %q, want %q", jobs[0].ID, tt.wantFirst)
				}
				if jobs[len(jobs)-1].ID != tt.wantLastID {
					t.Errorf("last = %q, want %q", jobs[len(jobs)-1].ID, tt.wantLastID)
				}
			}
		})
	}
}

func TestMemoryJobStoreListWithOptions(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	base := time.Unix(2000, 0)
	jobs := []*Job{
		{ID: "j1", Status: JobStatusPending, Type: JobTypeOneShot, SessionID: "s1", CreatedAt: base.Add(4 * time.Second), NextRunAt: base.Add(3 * time.Second)},
		{ID: "j2", Status: JobStatusRunning, Type: JobTypePeriodic, SessionID: "s1", CreatedAt: base.Add(3 * time.Second), NextRunAt: base.Add(1 * time.Second)},
		{ID: "j3", Status: JobStatusCompleted, Type: JobTypeCron, SessionID: "s2", CreatedAt: base.Add(2 * time.Second), NextRunAt: base.Add(2 * time.Second)},
		{ID: "j4", Status: JobStatusPending, Type: JobTypePeriodic, SessionID: "s2", CreatedAt: base.Add(1 * time.Second), NextRunAt: base.Add(0)},
	}
	for _, job := range jobs {
		if err := store.Save(ctx, job); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name      string
		opts      ListOptions
		want      []string
		wantCount int64
	}{
		{"filter status", ListOptions{Status: []JobStatus{JobStatusPending, JobStatusRunning}}, []string{"j1", "j2", "j4"}, 3},
		{"filter type", ListOptions{Type: []JobType{JobTypePeriodic}}, []string{"j2", "j4"}, 2},
		{"filter session", ListOptions{SessionID: "s2"}, []string{"j3", "j4"}, 2},
		{"combined filters", ListOptions{Status: []JobStatus{JobStatusPending}, Type: []JobType{JobTypePeriodic}, SessionID: "s2"}, []string{"j4"}, 1},
		{"order next_run_at", ListOptions{OrderBy: "next_run_at"}, []string{"j4", "j2", "j3", "j1"}, 4},
		{"default order created desc", ListOptions{}, []string{"j1", "j2", "j3", "j4"}, 4},
		{"pagination", ListOptions{Offset: 1, Limit: 2}, []string{"j2", "j3"}, 4},
		{"default limit", ListOptions{Limit: 0}, []string{"j1", "j2", "j3", "j4"}, 4},
		{"offset beyond end", ListOptions{Offset: 99}, []string{}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, count, err := store.ListWithOptions(ctx, tt.opts)
			if err != nil {
				t.Fatalf("ListWithOptions: %v", err)
			}
			if count != tt.wantCount {
				t.Errorf("count = %d, want %d", count, tt.wantCount)
			}
			if !equalIDs(got, tt.want...) {
				t.Errorf("ids = %v, want %v", jobIDs(got), tt.want)
			}
			if got == nil {
				t.Fatal("ListWithOptions returned a nil slice")
			}
		})
	}

	// Returned jobs are copies.
	filtered, _, err := store.ListWithOptions(ctx, ListOptions{SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	filtered[0].Name = "changed"
	stored, err := store.Get(ctx, filtered[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name == "changed" {
		t.Fatal("mutating a listed job leaked into the store")
	}
}

func TestMemoryJobStoreGetPendingJobs(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	jobs := []*Job{
		{ID: "pending", Status: JobStatusPending},
		{ID: "running", Status: JobStatusRunning},
		{ID: "completed", Status: JobStatusCompleted},
		{ID: "stopped", Status: JobStatusStopped},
		{ID: "failed", Status: JobStatusFailed},
		{ID: "unknown", Status: JobStatus("weird")},
	}
	for _, job := range jobs {
		if err := store.Save(ctx, job); err != nil {
			t.Fatal(err)
		}
	}

	pending, err := store.GetPendingJobs(ctx)
	if err != nil {
		t.Fatalf("GetPendingJobs: %v", err)
	}
	found := map[string]bool{}
	for _, job := range pending {
		found[job.ID] = true
	}
	for _, want := range []string{"pending", "running", "unknown"} {
		if !found[want] {
			t.Errorf("pending jobs missing %q: %v", want, jobIDs(pending))
		}
	}
	for _, notWant := range []string{"completed", "stopped", "failed"} {
		if found[notWant] {
			t.Errorf("pending jobs unexpectedly include %q", notWant)
		}
	}

	// Returned jobs are copies.
	for _, job := range pending {
		if job.ID == "pending" {
			job.Name = "changed"
		}
	}
	stored, err := store.Get(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name == "changed" {
		t.Fatal("mutating a pending job leaked into the store")
	}
}

func TestMemoryJobStoreUpdateStatus(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	oldUpdated := time.Now().Add(-time.Hour)
	job := memTestJob("j1", time.Unix(3000, 0))
	job.UpdatedAt = oldUpdated
	if err := store.Save(ctx, job); err != nil {
		t.Fatal(err)
	}

	if err := store.UpdateStatus(ctx, "missing", JobStatusRunning, nil, time.Time{}, 0, ""); err == nil ||
		!strings.Contains(err.Error(), "job not found") {
		t.Fatalf("UpdateStatus(missing) error = %v, want job not found", err)
	}

	lastRun := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	nextRun := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	if err := store.UpdateStatus(ctx, "j1", JobStatusRunning, &lastRun, nextRun, 2*time.Second, "boom"); err != nil {
		t.Fatalf("UpdateStatus running: %v", err)
	}
	got, err := store.Get(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != JobStatusRunning {
		t.Errorf("Status = %q, want running", got.Status)
	}
	if !got.NextRunAt.Equal(nextRun) {
		t.Errorf("NextRunAt = %v, want %v", got.NextRunAt, nextRun)
	}
	if got.LastRunAt == nil || !got.LastRunAt.Equal(lastRun) {
		t.Errorf("LastRunAt = %v, want %v", got.LastRunAt, lastRun)
	}
	if got.LastDuration != 2*time.Second {
		t.Errorf("LastDuration = %v, want 2s", got.LastDuration)
	}
	if got.LastError != "boom" {
		t.Errorf("LastError = %q, want boom", got.LastError)
	}
	if got.RunningAt == nil {
		t.Error("RunningAt = nil, want set for running job")
	}
	if !got.UpdatedAt.After(oldUpdated) {
		t.Errorf("UpdatedAt = %v, want after %v", got.UpdatedAt, oldUpdated)
	}

	// Zero-valued optional arguments leave the previous stats intact.
	if err := store.UpdateStatus(ctx, "j1", JobStatusCompleted, nil, time.Time{}, 0, ""); err != nil {
		t.Fatalf("UpdateStatus completed: %v", err)
	}
	got, err = store.Get(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != JobStatusCompleted {
		t.Errorf("Status = %q, want completed", got.Status)
	}
	if got.RunningAt != nil {
		t.Errorf("RunningAt = %v, want nil for a non-running job", got.RunningAt)
	}
	if got.LastRunAt == nil || !got.LastRunAt.Equal(lastRun) {
		t.Errorf("LastRunAt = %v, want preserved %v", got.LastRunAt, lastRun)
	}
	if got.LastDuration != 2*time.Second {
		t.Errorf("LastDuration = %v, want preserved 2s", got.LastDuration)
	}
	if got.LastError != "boom" {
		t.Errorf("LastError = %q, want preserved boom", got.LastError)
	}
	if !got.NextRunAt.IsZero() {
		t.Errorf("NextRunAt = %v, want zero", got.NextRunAt)
	}
}

func TestMemoryJobStoreResetStuckJobs(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	old := time.Now().Add(-3 * time.Hour)
	recent := time.Now().Add(-time.Minute)
	jobs := []*Job{
		{ID: "stale", Status: JobStatusRunning, RunningAt: &old, UpdatedAt: old},
		{ID: "fresh", Status: JobStatusRunning, RunningAt: &recent},
		{ID: "nil-running-at", Status: JobStatusRunning},
		{ID: "pending", Status: JobStatusPending, RunningAt: &old},
	}
	for _, job := range jobs {
		if err := store.Save(ctx, job); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.ResetStuckJobs(ctx, 2*time.Hour); err != nil {
		t.Fatalf("ResetStuckJobs: %v", err)
	}

	stale, err := store.Get(ctx, "stale")
	if err != nil {
		t.Fatal(err)
	}
	if stale.Status != JobStatusFailed || stale.RunningAt != nil {
		t.Errorf("stale = status %q runningAt %v, want failed/nil", stale.Status, stale.RunningAt)
	}
	if !strings.Contains(stale.LastError, "stuck") {
		t.Errorf("stale LastError = %q, want stuck message", stale.LastError)
	}
	if !stale.UpdatedAt.After(old) {
		t.Errorf("stale UpdatedAt = %v, want after %v", stale.UpdatedAt, old)
	}

	fresh, _ := store.Get(ctx, "fresh")
	if fresh.Status != JobStatusRunning || fresh.RunningAt == nil {
		t.Errorf("fresh = status %q runningAt %v, want untouched", fresh.Status, fresh.RunningAt)
	}

	nilRunningAt, _ := store.Get(ctx, "nil-running-at")
	if nilRunningAt.Status != JobStatusRunning {
		t.Errorf("nil-running-at status = %q, want untouched running", nilRunningAt.Status)
	}

	pending, _ := store.Get(ctx, "pending")
	if pending.Status != JobStatusPending || pending.RunningAt == nil {
		t.Errorf("pending = status %q runningAt %v, want untouched", pending.Status, pending.RunningAt)
	}

	// A zero timeout treats any already-started running job as stuck.
	if err := store.ResetStuckJobs(ctx, 0); err != nil {
		t.Fatalf("ResetStuckJobs(0): %v", err)
	}
	fresh, _ = store.Get(ctx, "fresh")
	if fresh.Status != JobStatusFailed {
		t.Errorf("fresh after zero-timeout reset = %q, want failed", fresh.Status)
	}
}

func TestMemoryJobStoreConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	const workers = 25

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("c%02d", i)
			job := memTestJob(id, time.Unix(int64(i), 0))
			if err := store.Save(ctx, job); err != nil {
				t.Errorf("Save(%s): %v", id, err)
				return
			}
			got, err := store.Get(ctx, id)
			if err != nil {
				t.Errorf("Get(%s): %v", id, err)
				return
			}
			got.Name = "mutated"

			if _, _, err := store.List(ctx, 0, 10); err != nil {
				t.Errorf("List: %v", err)
			}
			if _, _, err := store.ListWithOptions(ctx, ListOptions{
				Status: []JobStatus{JobStatusPending},
				Limit:  10,
			}); err != nil {
				t.Errorf("ListWithOptions: %v", err)
			}
			if _, err := store.GetPendingJobs(ctx); err != nil {
				t.Errorf("GetPendingJobs: %v", err)
			}
			if err := store.UpdateStatus(ctx, id, JobStatusRunning, nil, time.Now(), time.Millisecond, ""); err != nil {
				t.Errorf("UpdateStatus(%s): %v", id, err)
			}
			if err := store.ResetStuckJobs(ctx, time.Hour); err != nil {
				t.Errorf("ResetStuckJobs: %v", err)
			}
			if err := store.Delete(ctx, id); err != nil {
				t.Errorf("Delete(%s): %v", id, err)
			}
		}(i)
	}
	wg.Wait()

	jobs, count, err := store.List(ctx, 0, workers+1)
	if err != nil {
		t.Fatalf("final List: %v", err)
	}
	if count != 0 || len(jobs) != 0 {
		t.Fatalf("final store count = %d jobs = %d, want empty", count, len(jobs))
	}
}
