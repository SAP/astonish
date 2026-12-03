package scheduler

import (
	"context"
	"fmt"
	"io"
	"log"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
)

// TestSchedulerStartAutomaticTick owns the automatic dispatch contract separately
// from the HTTP/SQLite acceptance journey. Only the clock is virtual: Start runs
// its unchanged 30-second ticker, selects persisted due rows, and invokes Executor.
// The bubble deliberately contains no filesystem, SQL, or network dependencies.
func TestSchedulerStartAutomaticTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		due := start.Add(-time.Minute)
		future := start.Add(45 * time.Second)
		jobs := &automaticTickJobs{jobs: make(map[string]*Job)}
		for _, id := range []string{"due", "future", "disabled", "unscheduled", "backoff"} {
			j := &Job{ID: id, Name: id, Enabled: true, Mode: ModeBotTrigger,
				Schedule: JobSchedule{Cron: "* * * * *", Timezone: "UTC"}, NextRun: &due,
				Payload: JobPayload{BotID: "00000000-0000-0000-0000-000000000001", BotVersion: 1, BotTriggerID: "00000000-0000-0000-0000-000000000002"}}
			switch id {
			case "future":
				j.NextRun = &future
			case "disabled":
				j.Enabled = false
			case "unscheduled":
				// Invalid cron keeps this row without a next occurrence on refresh.
				j.Schedule.Cron = "invalid"
				j.NextRun = nil
			case "backoff":
				j.ConsecutiveFailures = 3
				j.LastRun = &start
			}
			if err := jobs.Add(j); err != nil {
				t.Fatal(err)
			}
		}
		type dispatch struct {
			request BotTriggerRequest
			at      time.Time
		}
		dispatched := make(chan dispatch, 10)
		executor := &Executor{BotTrigger: func(_ context.Context, req BotTriggerRequest) (BotAdmission, error) {
			dispatched <- dispatch{req, time.Now()}
			// Simulate acknowledgement in memory, not durable admission; SQLite
			// atomicity and worker execution remain in TestBotRuntimeHTTPAcceptance.
			j := jobs.Get(req.JobID)
			next := start.Add(time.Hour)
			j.NextRun = &next
			if err := jobs.Update(j); err != nil {
				return BotAdmission{}, err
			}
			return BotAdmission{Status: BotAdmissionAdmitted, RunID: uuid.MustParse("00000000-0000-0000-0000-000000000003"), Acknowledgement: BotScheduleAcknowledged}, nil
		}}
		s := New(jobs, executor.Execute, nil, log.New(io.Discard, "", 0))
		s.Start(context.Background())
		defer s.Stop()
		synctest.Wait() // Ensure the loop has installed its production ticker.
		assertEmpty := func() {
			t.Helper()
			synctest.Wait()
			select {
			case got := <-dispatched:
				t.Fatalf("unexpected dispatch: %+v", got)
			default:
			}
		}
		assertDispatch := func(id string, occurrence time.Time, elapsed time.Duration) {
			t.Helper()
			synctest.Wait()
			select {
			case got := <-dispatched:
				if got.request.JobID != id || !got.request.OccurrenceAt.Equal(occurrence) || !got.at.Equal(start.Add(elapsed)) {
					t.Fatalf("dispatch = %+v; want %s occurrence %s at +%s", got, id, occurrence, elapsed)
				}
			default:
				t.Fatalf("Start did not automatically dispatch %s at +%s", id, elapsed)
			}
			assertEmpty()
		}
		assertEmpty() // Start must not dispatch immediately.
		time.Sleep(30*time.Second - time.Nanosecond)
		assertEmpty()
		time.Sleep(time.Nanosecond)
		assertDispatch("due", due, 30*time.Second)
		time.Sleep(30*time.Second - time.Nanosecond)
		assertEmpty() // Future row is now due, but selection waits for tick two.
		time.Sleep(time.Nanosecond)
		assertDispatch("future", future, 60*time.Second)
		s.Stop()
		time.Sleep(30 * time.Second)
		assertEmpty() // Cancellation must stop the automatic loop.
	})
}

// automaticTickJobs copies rows like the persisted stores, but never performs I/O.
type automaticTickJobs struct {
	mu   sync.Mutex
	jobs map[string]*Job
}

func (s *automaticTickJobs) List() []*Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	var jobs []*Job
	for _, j := range s.jobs {
		copy := *j
		jobs = append(jobs, &copy)
	}
	return jobs
}

func (s *automaticTickJobs) Get(id string) *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[id]; j != nil {
		copy := *j
		return &copy
	}
	return nil
}

func (s *automaticTickJobs) GetByName(name string) *Job {
	for _, j := range s.List() {
		if j.Name == name {
			return j
		}
	}
	return nil
}

func (s *automaticTickJobs) Add(j *Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *j
	s.jobs[j.ID] = &copy
	return nil
}

func (s *automaticTickJobs) Update(j *Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobs[j.ID] == nil {
		return fmt.Errorf("job %s not found", j.ID)
	}
	copy := *j
	s.jobs[j.ID] = &copy
	return nil
}

func (s *automaticTickJobs) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobs, id)
	return nil
}
