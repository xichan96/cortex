package xcron

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// pendingErrStore injects a failure into Scheduler.Start's initial load.
type pendingErrStore struct {
	*MemoryJobStore
	err error
}

func (s *pendingErrStore) GetPendingJobs(context.Context) ([]*Job, error) {
	return nil, s.err
}

// resetCountStore records ResetStuckJobs calls for runStuckCheck.
type resetCountStore struct {
	*MemoryJobStore
	mu    sync.Mutex
	calls int
	err   error
}

func (s *resetCountStore) ResetStuckJobs(context.Context, time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.err
}

func (s *resetCountStore) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// getErrStore fails the job lookup the wrapper performs before executing.
type getErrStore struct {
	*MemoryJobStore
	err error
}

func (s *getErrStore) Get(context.Context, string) (*Job, error) {
	return nil, s.err
}

// nilGetStore returns (nil, nil), which the wrapper must tolerate.
type nilGetStore struct{ *MemoryJobStore }

func (s *nilGetStore) Get(context.Context, string) (*Job, error) { return nil, nil }

// updateErrStore makes every status write fail.
type updateErrStore struct {
	*MemoryJobStore
	mu    sync.Mutex
	calls int
}

func (s *updateErrStore) UpdateStatus(context.Context, string, JobStatus, *time.Time, time.Time, time.Duration, string) error {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return errors.New("update failed")
}

type fakeMetrics struct {
	mu        sync.Mutex
	started   []string
	completed []string
	failed    []string
}

func (m *fakeMetrics) JobStarted(jobID, _ string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.started = append(m.started, jobID)
}

func (m *fakeMetrics) JobCompleted(jobID, _ string, _ time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.completed = append(m.completed, jobID)
}

func (m *fakeMetrics) JobFailed(jobID, _ string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failed = append(m.failed, jobID)
}

func (m *fakeMetrics) counts() (int, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.started), len(m.completed), len(m.failed)
}

type denyLocker struct {
	err    error
	locked bool
}

func (l *denyLocker) Lock(context.Context, string, time.Duration) (bool, error) {
	return l.locked, l.err
}

func (l *denyLocker) Unlock(context.Context, string) error { return nil }

func waitForJobStatus(t *testing.T, store *MemoryJobStore, id string, want JobStatus, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		job, err := store.Get(context.Background(), id)
		if err == nil && job.Status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	job, _ := store.Get(context.Background(), id)
	t.Fatalf("job %s status = %v, want %v", id, job, want)
}

func TestSchedulerSetters(t *testing.T) {
	s := NewScheduler(NewMemoryJobStore())
	if s.stuckCheckInterval != 10*time.Minute || s.stuckTimeout != 2*time.Hour {
		t.Fatalf("defaults = %v/%v", s.stuckCheckInterval, s.stuckTimeout)
	}

	s.SetStuckCheck(0, 0)
	if s.stuckCheckInterval != 10*time.Minute || s.stuckTimeout != 2*time.Hour {
		t.Fatalf("zero values must not override defaults: %v/%v", s.stuckCheckInterval, s.stuckTimeout)
	}
	s.SetStuckCheck(2*time.Minute, 0)
	if s.stuckCheckInterval != 2*time.Minute || s.stuckTimeout != 2*time.Hour {
		t.Fatalf("interval = %v timeout = %v", s.stuckCheckInterval, s.stuckTimeout)
	}
	s.SetStuckCheck(0, time.Hour)
	if s.stuckCheckInterval != 2*time.Minute || s.stuckTimeout != time.Hour {
		t.Fatalf("interval = %v timeout = %v", s.stuckCheckInterval, s.stuckTimeout)
	}

	rec := &fakeMetrics{}
	s.SetMetricsRecorder(rec)
	if s.metrics != rec {
		t.Fatal("metrics recorder not stored")
	}

	s.SetMaxConcurrent(0)
	if s.sem != nil {
		t.Fatal("SetMaxConcurrent(0) should disable the semaphore")
	}
	s.SetMaxConcurrent(3)
	if cap(s.sem) != 3 || len(s.sem) != 3 {
		t.Fatalf("semaphore cap = %d len = %d, want 3/3", cap(s.sem), len(s.sem))
	}
}

func TestSchedulerListJobsWithOptions(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	base := time.Unix(4000, 0)
	for _, job := range []*Job{
		{ID: "a", Status: JobStatusPending, Type: JobTypeOneShot, SessionID: "s1", CreatedAt: base.Add(2 * time.Second)},
		{ID: "b", Status: JobStatusRunning, Type: JobTypePeriodic, SessionID: "s1", CreatedAt: base.Add(time.Second)},
		{ID: "c", Status: JobStatusPending, Type: JobTypePeriodic, SessionID: "s2", CreatedAt: base},
	} {
		if err := store.Save(ctx, job); err != nil {
			t.Fatal(err)
		}
	}

	s := NewScheduler(store)
	jobs, count, err := s.ListJobsWithOptions(ctx, ListOptions{Status: []JobStatus{JobStatusPending}, Limit: 10})
	if err != nil {
		t.Fatalf("ListJobsWithOptions: %v", err)
	}
	if count != 2 || !equalIDs(jobs, "a", "c") {
		t.Fatalf("count = %d ids = %v, want 2 [a c]", count, jobIDs(jobs))
	}
}

func TestSchedulerStartStoreError(t *testing.T) {
	store := &pendingErrStore{MemoryJobStore: NewMemoryJobStore(), err: errors.New("boom")}
	s := NewScheduler(store)
	s.Start() // must return without starting the cron runner
	s.Stop()
}

func TestSchedulerRunStuckCheck(t *testing.T) {
	store := &resetCountStore{MemoryJobStore: NewMemoryJobStore(), err: errors.New("reset failed")}
	s := NewScheduler(store)
	s.SetStuckCheck(5*time.Millisecond, time.Minute)

	done := make(chan struct{})
	go func() {
		s.runStuckCheck()
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for store.callCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(s.stopCh)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runStuckCheck did not stop")
	}
	if store.callCount() < 2 {
		t.Fatalf("ResetStuckJobs calls = %d, want >= 2", store.callCount())
	}
}

func TestSchedulerMetricsSuccess(t *testing.T) {
	store := NewMemoryJobStore()
	s := NewScheduler(store)
	rec := &fakeMetrics{}
	s.SetMetricsRecorder(rec)

	executed := make(chan struct{})
	s.RegisterHandler(TaskTypeGreet, func(context.Context, *Job) error {
		close(executed)
		return nil
	})

	id, err := s.AddJob(context.Background(), "metrics-ok", JobTypeOneShot, "-1ms", TaskTypeGreet, nil, "", 0)
	if err != nil {
		t.Fatalf("AddJob: %v", err)
	}
	select {
	case <-executed:
	case <-time.After(2 * time.Second):
		t.Fatal("handler was not executed")
	}
	waitForJobStatus(t, store, id, JobStatusCompleted, 2*time.Second)

	started, completed, failed := rec.counts()
	if started != 1 || completed != 1 || failed != 0 {
		t.Fatalf("metrics = started:%d completed:%d failed:%d, want 1/1/0", started, completed, failed)
	}
}

func TestSchedulerMetricsFailure(t *testing.T) {
	store := NewMemoryJobStore()
	s := NewScheduler(store)
	rec := &fakeMetrics{}
	s.SetMetricsRecorder(rec)

	executed := make(chan struct{})
	s.RegisterHandler(TaskTypeGreet, func(context.Context, *Job) error {
		close(executed)
		return errors.New("boom")
	})

	id, err := s.AddJob(context.Background(), "metrics-fail", JobTypeOneShot, "-1ms", TaskTypeGreet, nil, "", 0)
	if err != nil {
		t.Fatalf("AddJob: %v", err)
	}
	select {
	case <-executed:
	case <-time.After(2 * time.Second):
		t.Fatal("handler was not executed")
	}
	waitForJobStatus(t, store, id, JobStatusFailed, 2*time.Second)

	started, completed, failed := rec.counts()
	if started != 1 || completed != 0 || failed != 1 {
		t.Fatalf("metrics = started:%d completed:%d failed:%d, want 1/0/1", started, completed, failed)
	}
}

func TestSchedulerMetricsNoHandler(t *testing.T) {
	store := NewMemoryJobStore()
	s := NewScheduler(store)
	rec := &fakeMetrics{}
	s.SetMetricsRecorder(rec)

	id, err := s.AddJob(context.Background(), "metrics-no-handler", JobTypeOneShot, "-1ms", TaskType("missing"), nil, "", 0)
	if err != nil {
		t.Fatalf("AddJob: %v", err)
	}
	waitForJobStatus(t, store, id, JobStatusFailed, 2*time.Second)

	started, completed, failed := rec.counts()
	if started != 1 || completed != 0 || failed != 1 {
		t.Fatalf("metrics = started:%d completed:%d failed:%d, want 1/0/1", started, completed, failed)
	}
}

func TestExecuteWithRetry(t *testing.T) {
	s := NewScheduler(NewMemoryJobStore())
	ctx := context.Background()

	job := &Job{ID: "retry", MaxRetries: 1}
	attempts := 0
	err := s.executeWithRetry(ctx, func(context.Context, *Job) error {
		attempts++
		if attempts == 1 {
			return errors.New("first attempt fails")
		}
		return nil
	}, job)
	if err != nil {
		t.Fatalf("executeWithRetry: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}

	failJob := &Job{ID: "retry-fail", MaxRetries: 0}
	attempts = 0
	err = s.executeWithRetry(ctx, func(context.Context, *Job) error {
		attempts++
		return errors.New("always fails")
	}, failJob)
	if err == nil {
		t.Fatal("executeWithRetry should return the last error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestHandleFailure(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	job := &Job{ID: "fail", Status: JobStatusRunning}
	if err := store.Save(ctx, job); err != nil {
		t.Fatal(err)
	}

	s := NewScheduler(store)
	var callbackJob *Job
	var callbackErr error
	s.SetFailureHandler(func(j *Job, err error) {
		callbackJob = j
		callbackErr = err
	})

	s.handleFailure(ctx, job, errors.New("boom"), 2*time.Second)

	stored, err := store.Get(ctx, "fail")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != JobStatusFailed {
		t.Errorf("Status = %q, want failed", stored.Status)
	}
	if stored.LastError != "boom" {
		t.Errorf("LastError = %q, want boom", stored.LastError)
	}
	if stored.LastDuration != 2*time.Second {
		t.Errorf("LastDuration = %v, want 2s", stored.LastDuration)
	}
	if callbackJob == nil || callbackJob.ID != "fail" || callbackErr == nil {
		t.Errorf("failure callback = %v, %v", callbackJob, callbackErr)
	}

	// A store error must be logged, not panic.
	bad := &updateErrStore{MemoryJobStore: NewMemoryJobStore()}
	NewScheduler(bad).handleFailure(ctx, job, errors.New("boom"), 0)
	if bad.calls != 1 {
		t.Errorf("UpdateStatus calls = %d, want 1", bad.calls)
	}
}

func TestCreateJobWrapperEarlyReturns(t *testing.T) {
	ctx := context.Background()
	job := &Job{ID: "w", Type: JobTypeOneShot, Status: JobStatusPending}

	t.Run("store get error", func(t *testing.T) {
		store := &getErrStore{MemoryJobStore: NewMemoryJobStore(), err: errors.New("get failed")}
		NewScheduler(store).createJobWrapper(job)()
	})

	t.Run("store returns nil job", func(t *testing.T) {
		store := &nilGetStore{MemoryJobStore: NewMemoryJobStore()}
		NewScheduler(store).createJobWrapper(job)()
	})

	t.Run("terminal job is unscheduled", func(t *testing.T) {
		store := NewMemoryJobStore()
		if err := store.Save(ctx, &Job{ID: "w", Status: JobStatusStopped}); err != nil {
			t.Fatal(err)
		}
		s := NewScheduler(store)
		s.entries["w"] = 0
		s.createJobWrapper(job)()
		if _, ok := s.entries["w"]; ok {
			t.Fatal("terminal job was not removed from scheduler entries")
		}
	})

	t.Run("lock denied", func(t *testing.T) {
		store := NewMemoryJobStore()
		if err := store.Save(ctx, &Job{ID: "w", Status: JobStatusPending}); err != nil {
			t.Fatal(err)
		}
		s := NewScheduler(store)
		s.SetLocker(&denyLocker{locked: false})
		s.createJobWrapper(job)()
		stored, _ := store.Get(ctx, "w")
		if stored.Status != JobStatusPending {
			t.Fatalf("Status = %q, want pending (job must be skipped)", stored.Status)
		}
	})

	t.Run("lock error", func(t *testing.T) {
		store := NewMemoryJobStore()
		if err := store.Save(ctx, &Job{ID: "w", Status: JobStatusPending}); err != nil {
			t.Fatal(err)
		}
		s := NewScheduler(store)
		s.SetLocker(&denyLocker{err: errors.New("lock failed")})
		s.createJobWrapper(job)()
		stored, _ := store.Get(ctx, "w")
		if stored.Status != JobStatusPending {
			t.Fatalf("Status = %q, want pending (job must be skipped)", stored.Status)
		}
	})

	t.Run("status update errors do not stop execution", func(t *testing.T) {
		store := &updateErrStore{MemoryJobStore: NewMemoryJobStore()}
		if err := store.MemoryJobStore.Save(ctx, &Job{ID: "w", Status: JobStatusPending, TaskType: TaskTypeGreet}); err != nil {
			t.Fatal(err)
		}
		s := NewScheduler(store)
		executed := make(chan struct{})
		s.RegisterHandler(TaskTypeGreet, func(context.Context, *Job) error {
			close(executed)
			return nil
		})
		s.createJobWrapper(&Job{ID: "w", Type: JobTypeOneShot, TaskType: TaskTypeGreet})()
		select {
		case <-executed:
		case <-time.After(time.Second):
			t.Fatal("handler did not run despite status update errors")
		}
		if store.calls < 2 {
			t.Fatalf("UpdateStatus calls = %d, want at least running + final", store.calls)
		}
	})
}

func TestGormJobStoreListWithOptionsFilters(t *testing.T) {
	ctx := context.Background()
	db := setupTestDB(t)
	store := NewGormJobStore(db)
	base := time.Now().Add(-time.Hour).Truncate(time.Millisecond)

	jobs := []*Job{
		{ID: "g1", Status: JobStatusPending, Type: JobTypeOneShot, SessionID: "s1", CreatedAt: base.Add(4 * time.Second), NextRunAt: base.Add(3 * time.Second)},
		{ID: "g2", Status: JobStatusRunning, Type: JobTypePeriodic, SessionID: "s1", CreatedAt: base.Add(3 * time.Second), NextRunAt: base.Add(time.Second)},
		{ID: "g3", Status: JobStatusCompleted, Type: JobTypeCron, SessionID: "s2", CreatedAt: base.Add(2 * time.Second), NextRunAt: base.Add(2 * time.Second)},
		{ID: "g4", Status: JobStatusPending, Type: JobTypePeriodic, SessionID: "s2", CreatedAt: base.Add(time.Second), NextRunAt: base},
	}
	for _, job := range jobs {
		if err := store.Save(ctx, job); err != nil {
			t.Fatalf("Save(%s): %v", job.ID, err)
		}
	}

	tests := []struct {
		name      string
		opts      ListOptions
		want      []string
		wantCount int64
	}{
		{"status filter", ListOptions{Status: []JobStatus{JobStatusPending}}, []string{"g1", "g4"}, 2},
		{"type filter", ListOptions{Type: []JobType{JobTypePeriodic}}, []string{"g2", "g4"}, 2},
		{"session filter", ListOptions{SessionID: "s1"}, []string{"g1", "g2"}, 2},
		{"combined filters", ListOptions{Status: []JobStatus{JobStatusPending}, Type: []JobType{JobTypePeriodic}, SessionID: "s2"}, []string{"g4"}, 1},
		{"order next_run_at", ListOptions{OrderBy: "next_run_at"}, []string{"g4", "g2", "g3", "g1"}, 4},
		{"default order", ListOptions{}, []string{"g1", "g2", "g3", "g4"}, 4},
		{"pagination", ListOptions{Offset: 1, Limit: 2}, []string{"g2", "g3"}, 4},
		{"default limit", ListOptions{Limit: 0}, []string{"g1", "g2", "g3", "g4"}, 4},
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
		})
	}
}
