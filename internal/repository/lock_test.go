package repository

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/backend/mem"
	"github.com/restic/restic/internal/backend/retry"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/restic"
	rtest "github.com/restic/restic/internal/test"
)

type backendWrapper func(r backend.Backend) (backend.Backend, error)

func openLockTestRepo(t *testing.T, wrapper backendWrapper) (*Repository, backend.Backend) {
	be := backend.Backend(mem.New())
	// initialize repo
	TestRepositoryWithBackend(t, be, 0, Options{})

	// reopen repository to allow injecting a backend wrapper
	if wrapper != nil {
		var err error
		be, err = wrapper(be)
		rtest.OK(t, err)
	}

	return TestOpenBackend(t, be), be
}

func checkedLockRepo(ctx context.Context, t *testing.T, repo *Repository, lockerInst *locker, retryLock time.Duration) (func(), context.Context) {
	unlock, wrappedCtx, err := lockerInst.Lock(ctx, repo, false, retryLock, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
	rtest.OK(t, err)
	rtest.OK(t, wrappedCtx.Err())
	return unlock, wrappedCtx
}

func TestLock(t *testing.T) {
	t.Parallel()
	repo, _ := openLockTestRepo(t, nil)

	unlock, wrappedCtx := checkedLockRepo(context.Background(), t, repo, lockerInst, 0)
	unlock()
	if wrappedCtx.Err() == nil {
		t.Fatal("unlock did not cancel context")
	}
}

func TestLockCancel(t *testing.T) {
	t.Parallel()
	repo, _ := openLockTestRepo(t, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lock, wrappedCtx := checkedLockRepo(ctx, t, repo, lockerInst, 0)
	cancel()
	if wrappedCtx.Err() == nil {
		t.Fatal("canceled parent context did not cancel context")
	}

	// Unlock should not crash
	lock()
}

func TestLockConflict(t *testing.T) {
	t.Parallel()
	repo, be := openLockTestRepo(t, nil)
	repo2 := TestOpenBackend(t, be)

	unlock, _, err := LockRepo(context.Background(), repo, true, 0, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
	rtest.OK(t, err)
	defer unlock()
	_, _, err = LockRepo(context.Background(), repo2, false, 0, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
	if err == nil {
		t.Fatal("second lock should have failed")
	}
	rtest.Assert(t, IsAlreadyLocked(err), "unexpected error %v", err)
}

type failLockRemoveBackend struct {
	backend.Backend
	removeAttempts int
	failOnce       bool
}

func (b *failLockRemoveBackend) Remove(ctx context.Context, h backend.Handle) error {
	if h.Type == backend.LockFile {
		b.removeAttempts++
		if !b.failOnce {
			return fmt.Errorf("lock removal denied")
		}
		if b.removeAttempts == 1 {
			return fmt.Errorf("temporary lock removal failure")
		}
	}
	return b.Backend.Remove(ctx, h)
}

func TestLockCleanupReporting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		fail      bool
		transient bool
	}{
		{name: "success"},
		{name: "failure", fail: true},
		{name: "retry succeeds", transient: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failingBackend *failLockRemoveBackend
			repo, _ := openLockTestRepo(t, func(be backend.Backend) (backend.Backend, error) {
				if tc.fail || tc.transient {
					failingBackend = &failLockRemoveBackend{Backend: be, failOnce: tc.transient}
					if tc.transient {
						return retry.New(failingBackend, 5*time.Second, nil, nil), nil
					}
					return failingBackend, nil
				}
				return be, nil
			})
			var cleanupErrors []error
			unlock, _, err := LockRepo(context.Background(), repo, false, 0, func(string) {}, func(string, ...any) {}, func(err error) {
				cleanupErrors = append(cleanupErrors, err)
			})
			rtest.OK(t, err)
			unlock()
			unlock()

			var lockCount int
			rtest.OK(t, repo.List(context.Background(), restic.LockFile, func(restic.ID, int64) error {
				lockCount++
				return nil
			}))
			if tc.fail {
				if len(cleanupErrors) != 1 || !strings.Contains(cleanupErrors[0].Error(), "lock removal denied") {
					t.Fatalf("expected one cleanup error, got %v", cleanupErrors)
				}
				if lockCount != 1 {
					t.Fatalf("expected one remaining lock, got %d", lockCount)
				}
			} else if len(cleanupErrors) != 0 || lockCount != 0 {
				t.Fatalf("expected successful cleanup, got errors %v and %d locks", cleanupErrors, lockCount)
			}
			if tc.transient && failingBackend.removeAttempts != 2 {
				t.Fatalf("expected two lock removal attempts, got %d", failingBackend.removeAttempts)
			}
		})
	}
}

type writeOnceBackend struct {
	backend.Backend
	written bool
}

func (b *writeOnceBackend) Save(ctx context.Context, h backend.Handle, rd backend.RewindReader) error {
	if b.written {
		return fmt.Errorf("fail after first write")
	}
	b.written = true
	return b.Backend.Save(ctx, h, rd)
}

func TestLockFailedRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo, _ := openLockTestRepo(t, func(r backend.Backend) (backend.Backend, error) {
			return &writeOnceBackend{Backend: r}, nil
		})

		// reduce locking intervals to be suitable for testing
		li := &locker{
			retrySleepStart:       lockerInst.retrySleepStart,
			retrySleepMax:         lockerInst.retrySleepMax,
			refreshInterval:       20 * time.Millisecond,
			refreshabilityTimeout: 100 * time.Millisecond,
		}
		unlock, wrappedCtx := checkedLockRepo(context.Background(), t, repo, li, 0)

		time.Sleep(time.Second)
		synctest.Wait()
		if wrappedCtx.Err() == nil {
			t.Fatal("failed lock refresh did not cause context cancellation")
		}
		// Unlock should not crash
		unlock()
	})
}

type loggingBackend struct {
	backend.Backend
	t *testing.T
}

func (b *loggingBackend) Save(ctx context.Context, h backend.Handle, rd backend.RewindReader) error {
	b.t.Logf("save %v @ %v", h, time.Now())
	err := b.Backend.Save(ctx, h, rd)
	b.t.Logf("save finished %v @ %v", h, time.Now())
	return err
}

func TestLockSuccessfulRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo, _ := openLockTestRepo(t, func(r backend.Backend) (backend.Backend, error) {
			return &loggingBackend{
				Backend: r,
				t:       t,
			}, nil
		})

		t.Logf("test for successful lock refresh %v", time.Now())
		// reduce locking intervals to be suitable for testing
		li := &locker{
			retrySleepStart:       lockerInst.retrySleepStart,
			retrySleepMax:         lockerInst.retrySleepMax,
			refreshInterval:       60 * time.Millisecond,
			refreshabilityTimeout: 500 * time.Millisecond,
		}
		unlock, wrappedCtx := checkedLockRepo(context.Background(), t, repo, li, 0)

		time.Sleep(2 * li.refreshabilityTimeout)
		synctest.Wait()
		if wrappedCtx.Err() != nil {
			// don't call t.Fatal to allow the lock to be properly cleaned up
			t.Error("lock refresh failed", time.Now())

			// Dump full stacktrace
			buf := make([]byte, 1024*1024)
			n := runtime.Stack(buf, true)
			buf = buf[:n]
			t.Log(string(buf))
		}
		// Unlock should not crash
		unlock()
	})
}

type slowBackend struct {
	backend.Backend
	m     sync.Mutex
	sleep time.Duration
	saves int
}

func (b *slowBackend) Save(ctx context.Context, h backend.Handle, rd backend.RewindReader) error {
	b.m.Lock()
	sleep := b.sleep
	b.m.Unlock()
	time.Sleep(sleep)
	err := b.Backend.Save(ctx, h, rd)
	if err == nil && h.Type == backend.LockFile {
		b.m.Lock()
		b.saves++
		b.m.Unlock()
	}
	return err
}

func (b *slowBackend) lockSaves() int {
	b.m.Lock()
	defer b.m.Unlock()
	return b.saves
}

type stallRemoveBackend struct {
	backend.Backend
	m             sync.Mutex
	lastSavedLock backend.Handle
	stalled       bool
	removeStarted chan struct{}
	releaseRemove chan struct{}
}

func (b *stallRemoveBackend) Save(ctx context.Context, h backend.Handle, rd backend.RewindReader) error {
	err := b.Backend.Save(ctx, h, rd)
	if err == nil && h.Type == backend.LockFile {
		b.m.Lock()
		b.lastSavedLock = h
		b.m.Unlock()
	}
	return err
}

func (b *stallRemoveBackend) Remove(ctx context.Context, h backend.Handle) error {
	if h.Type == backend.LockFile {
		b.m.Lock()
		shouldStall := !b.stalled
		b.stalled = true
		b.m.Unlock()
		if shouldStall {
			close(b.removeStarted)
			select {
			case <-b.releaseRemove:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return b.Backend.Remove(ctx, h)
}

func TestLockSuccessfulStaleRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var sb *slowBackend
		repo, _ := openLockTestRepo(t, func(r backend.Backend) (backend.Backend, error) {
			sb = &slowBackend{Backend: r}
			return sb, nil
		})

		t.Logf("test for successful lock refresh %v", time.Now())
		// reduce locking intervals to be suitable for testing
		li := &locker{
			retrySleepStart:       lockerInst.retrySleepStart,
			retrySleepMax:         lockerInst.retrySleepMax,
			refreshInterval:       10 * time.Millisecond,
			refreshabilityTimeout: 50 * time.Millisecond,
		}

		unlock, wrappedCtx := checkedLockRepo(context.Background(), t, repo, li, 0)
		// delay lock refreshing long enough that the lock would expire
		sb.m.Lock()
		sb.sleep = li.refreshabilityTimeout + li.refreshInterval
		sb.m.Unlock()

		time.Sleep(li.refreshabilityTimeout)
		synctest.Wait()
		if wrappedCtx.Err() != nil {
			// don't call t.Fatal to allow the lock to be properly cleaned up
			t.Error("lock refresh failed", time.Now())
		}
		// reset slow backend
		sb.m.Lock()
		sb.sleep = 0
		sb.m.Unlock()
		debug.Log("normal lock period has expired")

		time.Sleep(3 * li.refreshabilityTimeout)
		synctest.Wait()
		if wrappedCtx.Err() != nil {
			// don't call t.Fatal to allow the lock to be properly cleaned up
			t.Error("lock refresh failed", time.Now())
		}

		// Unlock should not crash
		unlock()
	})
}

func TestLockRefreshNoDeadlock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var sb *slowBackend
		repo, _ := openLockTestRepo(t, func(r backend.Backend) (backend.Backend, error) {
			sb = &slowBackend{Backend: r}
			return sb, nil
		})

		li := &locker{
			retrySleepStart:       lockerInst.retrySleepStart,
			retrySleepMax:         lockerInst.retrySleepMax,
			refreshInterval:       500 * time.Millisecond,
			refreshabilityTimeout: 2 * time.Second,
		}

		unlock, wrappedCtx := checkedLockRepo(context.Background(), t, repo, li, 0)
		defer unlock()

		// Delay the next normal refresh Save past refreshabilityTimeout so
		// monitorLockRefresh requests a forced refresh while Save is in flight.
		sb.m.Lock()
		sb.sleep = 2500 * time.Millisecond
		sb.m.Unlock()

		time.Sleep(li.refreshabilityTimeout)
		synctest.Wait()

		sb.m.Lock()
		sb.sleep = 0
		sb.m.Unlock()

		// Advance past slow-refresh completion (+1000ms) and two normal refresh ticks,
		// while staying strictly before a second refreshabilityTimeout (+3000ms).
		time.Sleep(2200 * time.Millisecond)
		synctest.Wait()

		rtest.OK(t, wrappedCtx.Err())
		saves := sb.lockSaves()
		rtest.Assert(t, saves >= 4,
			"expected at least 4 lock saves (initial + slow refresh + forced stale refresh + resumed normal refresh), got %d", saves)
	})
}

func TestLockStaleRefreshAfterSlowRemoveDetected(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var rawBe backend.Backend
		var sb *stallRemoveBackend
		repo, _ := openLockTestRepo(t, func(r backend.Backend) (backend.Backend, error) {
			rawBe = r
			sb = &stallRemoveBackend{
				Backend:       r,
				removeStarted: make(chan struct{}),
				releaseRemove: make(chan struct{}),
			}
			return sb, nil
		})

		li := &locker{
			retrySleepStart:       lockerInst.retrySleepStart,
			retrySleepMax:         lockerInst.retrySleepMax,
			refreshInterval:       500 * time.Millisecond,
			refreshabilityTimeout: 2 * time.Second,
		}

		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(sb.releaseRemove)
			})
		}

		unlock, wrappedCtx := checkedLockRepo(context.Background(), t, repo, li, 0)
		defer unlock()
		defer release()

		// Wait until the first normal refresh reaches adoptReplacementLock's Remove call.
		<-sb.removeStarted

		// Stall Remove past refreshabilityTimeout so monitorLockRefresh requests a forced stale-lock refresh.
		time.Sleep(li.refreshabilityTimeout + li.refreshInterval)
		synctest.Wait()

		// Simulate another client removing the stale replacement lock directly from the backend.
		sb.m.Lock()
		replacement := sb.lastSavedLock
		sb.m.Unlock()
		rtest.OK(t, rawBe.Remove(context.Background(), replacement))

		// Let adoptReplacementLock's Remove succeed so lock.refresh() returns nil.
		release()

		// monitorLockRefresh is already waiting to send on forceRefresh, so
		// tryRefreshStaleLock must run immediately and cancel wrappedCtx because
		// the replacement lock no longer exists.
		synctest.Wait()

		rtest.Assert(t, wrappedCtx.Err() != nil,
			"expected context to be canceled after replacement lock was removed during slow refresh")
	})
}

func TestLockWaitTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo, _ := openLockTestRepo(t, nil)

		elock, _, err := LockRepo(context.TODO(), repo, true, 0, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
		rtest.OK(t, err)
		defer elock()

		retryLock := 200 * time.Millisecond

		start := time.Now()
		_, _, err = LockRepo(context.TODO(), repo, false, retryLock, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
		duration := time.Since(start)

		rtest.Assert(t, err != nil,
			"create normal lock with exclusively locked repo didn't return an error")
		rtest.Assert(t, strings.Contains(err.Error(), "repository is already locked exclusively"),
			"create normal lock with exclusively locked repo didn't return the correct error")
		rtest.Assert(t, duration == retryLock,
			"create normal lock with exclusively locked repo didn't wait for the specified timeout: waited %v, want %v", duration, retryLock)
	})
}

func TestLockWaitCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo, _ := openLockTestRepo(t, nil)

		elock, _, err := LockRepo(context.TODO(), repo, true, 0, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
		rtest.OK(t, err)
		defer elock()

		retryLock := 200 * time.Millisecond
		cancelAfter := 40 * time.Millisecond

		start := time.Now()
		ctx, cancel := context.WithCancel(context.TODO())
		time.AfterFunc(cancelAfter, cancel)

		_, _, err = LockRepo(ctx, repo, false, retryLock, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
		duration := time.Since(start)

		rtest.Assert(t, err != nil,
			"create normal lock with exclusively locked repo didn't return an error")
		rtest.Assert(t, strings.Contains(err.Error(), "context canceled"),
			"create normal lock with exclusively locked repo didn't return the correct error")
		rtest.Assert(t, duration == cancelAfter,
			"create normal lock with exclusively locked repo didn't return in time, duration %v", duration)
	})
}

func TestLockWaitSuccess(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		repo, _ := openLockTestRepo(t, nil)

		elock, _, err := LockRepo(context.TODO(), repo, true, 0, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
		rtest.OK(t, err)

		retryLock := 200 * time.Millisecond
		unlockAfter := 40 * time.Millisecond

		time.AfterFunc(unlockAfter, func() {
			elock()
		})

		unlock, _, err := LockRepo(context.TODO(), repo, false, retryLock, func(msg string) {}, func(format string, args ...any) {}, func(error) {})
		rtest.OK(t, err)
		unlock()
	})
}

func createFakeLock(repo *Repository, t time.Time, pid int) (restic.ID, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return restic.ID{}, err
	}

	newLock := &Lock{Time: t, PID: pid, Hostname: hostname}
	return restic.SaveJSONUnpacked(context.TODO(), &internalRepository{repo}, restic.LockFile, newLock)
}

func lockExists(repo restic.Lister, t testing.TB, lockID restic.ID) bool {
	var exists bool
	rtest.OK(t, repo.List(context.TODO(), restic.LockFile, func(id restic.ID, size int64) error {
		if id == lockID {
			exists = true
		}
		return nil
	}))

	return exists
}

func removeLock(repo *Repository, id restic.ID) error {
	return (&internalRepository{repo}).RemoveUnpacked(context.TODO(), restic.LockFile, id)
}

func TestLockWithStaleLock(t *testing.T) {
	repo := TestRepository(t)

	id1, err := createFakeLock(repo, time.Now().Add(-time.Hour), os.Getpid())
	rtest.OK(t, err)

	id2, err := createFakeLock(repo, time.Now().Add(-time.Minute), os.Getpid())
	rtest.OK(t, err)

	id3, err := createFakeLock(repo, time.Now().Add(-time.Minute), os.Getpid()+500000)
	rtest.OK(t, err)

	processed, err := RemoveStaleLocks(context.TODO(), repo)
	rtest.OK(t, err)

	rtest.Assert(t, lockExists(repo, t, id1) == false,
		"stale lock still exists after RemoveStaleLocks was called")
	rtest.Assert(t, lockExists(repo, t, id2) == true,
		"non-stale lock was removed by RemoveStaleLocks")
	rtest.Assert(t, lockExists(repo, t, id3) == false,
		"stale lock still exists after RemoveStaleLocks was called")
	rtest.Assert(t, processed == 2,
		"number of locks removed does not match: expected %d, got %d",
		2, processed)

	rtest.OK(t, removeLock(repo, id2))
}

func TestRemoveAllLocks(t *testing.T) {
	repo := TestRepository(t)

	id1, err := createFakeLock(repo, time.Now().Add(-time.Hour), os.Getpid())
	rtest.OK(t, err)

	id2, err := createFakeLock(repo, time.Now().Add(-time.Minute), os.Getpid())
	rtest.OK(t, err)

	id3, err := createFakeLock(repo, time.Now().Add(-time.Minute), os.Getpid()+500000)
	rtest.OK(t, err)

	processed, err := RemoveAllLocks(context.TODO(), repo)
	rtest.OK(t, err)

	rtest.Assert(t, lockExists(repo, t, id1) == false,
		"lock still exists after RemoveAllLocks was called")
	rtest.Assert(t, lockExists(repo, t, id2) == false,
		"lock still exists after RemoveAllLocks was called")
	rtest.Assert(t, lockExists(repo, t, id3) == false,
		"lock still exists after RemoveAllLocks was called")
	rtest.Assert(t, processed == 3,
		"number of locks removed does not match: expected %d, got %d",
		3, processed)
}
