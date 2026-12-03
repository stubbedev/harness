package agent

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// requireJobShell skips tests that run commands through a background job:
// they are written for a POSIX shell, which is what term.Shell identifies
// on the platforms the suite drives commands on.
func requireJobShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("background job tests drive a POSIX shell")
	}
}

func newTestJobRegistry(t *testing.T) (*jobRegistry, string) {
	t.Helper()
	return newJobRegistry(), t.TempDir()
}

// runningCount is a session's live job count, read under the registry's
// lock the way the registry reads it.
func (r *jobRegistry) runningCount(session string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[session]
}

// waitFinished blocks until a job reaches a terminal state and returns
// its snapshot: every test that runs a command is bounded by this, so a
// job that never finishes fails the test instead of hanging it.
func waitFinished(t *testing.T, job *backgroundJob) JobInfo {
	t.Helper()
	var info JobInfo
	require.Eventually(t, func() bool {
		info = job.info()
		return info.State != JobRunning
	}, 30*time.Second, 10*time.Millisecond)
	return info
}

// A job that exits 0 is observable as finished, with everything it
// printed - stdout and stderr alike - its exit code and its log.
func TestJobExitsWithCombinedOutput(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	job, err := reg.start("s", "echo to-stdout; echo to-stderr >&2", t.TempDir(), logDir)
	require.NoError(t, err)

	info := waitFinished(t, job)
	require.Equal(t, "job-1", info.ID)
	require.Equal(t, JobExited, info.State)
	require.NotNil(t, info.ExitCode)
	require.Equal(t, 0, *info.ExitCode)
	require.Contains(t, info.Output, "to-stdout")
	require.Contains(t, info.Output, "to-stderr")
	require.NotZero(t, info.Finished)
	require.GreaterOrEqual(t, info.Elapsed, time.Duration(0))
	require.NotZero(t, info.Elapsed, "a finished job records how long it ran")

	logged, err := os.ReadFile(info.LogPath)
	require.NoError(t, err)
	require.Equal(t, info.Output, string(logged))
	info2, err := os.Stat(info.LogPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(jobLogPerm), info2.Mode().Perm())

	require.True(t, reg.collect("s", info.ID))
	require.True(t, job.isCollected())
	require.False(t, reg.collect("s", info.ID), "a finished job's result is handed out once")
}

// A failing command is a finished job too: it keeps the non-zero status
// and what it printed before it died.
func TestJobFailureKeepsExitCodeAndOutput(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	job, err := reg.start("s", "echo about-to-fail >&2; exit 3", t.TempDir(), logDir)
	require.NoError(t, err)

	info := waitFinished(t, job)
	require.Equal(t, JobFailed, info.State)
	require.NotNil(t, info.ExitCode)
	require.Equal(t, 3, *info.ExitCode)
	require.Contains(t, info.Output, "about-to-fail")
}

// The wait that collects a finished job is the only report of what the
// command printed, so the take that delivers the result carries the
// output tail; a take that delivers nothing carries none.
func TestJobTakeDeliversOutputWithTheResult(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	job, err := reg.start("s", "echo taken-output", t.TempDir(), logDir)
	require.NoError(t, err)
	waitFinished(t, job)

	info, delivered := job.take()
	require.True(t, delivered)
	require.Equal(t, "taken-output\n", info.Output)

	again, delivered := job.take()
	require.False(t, delivered)
	require.Empty(t, again.Output, "a collected result is not handed out twice")
}

// A running job has no result to deliver, and a snapshot of it carries
// no output a later collecting wait would then repeat.
func TestJobTakeOfRunningJobCarriesNoOutput(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	job, err := reg.start("s", "echo started; sleep 60", t.TempDir(), logDir)
	require.NoError(t, err)
	t.Cleanup(func() { reg.cancel("s", job.id) })
	require.Eventually(t, func() bool {
		return strings.Contains(job.info().Output, "started")
	}, 30*time.Second, 10*time.Millisecond)

	info, delivered := job.take()
	require.False(t, delivered)
	require.Empty(t, info.Output)
}

// One session cannot see another's jobs: ids are minted per session, so
// the same id names a different job in each, and an id no job of the
// session holds is unknown.
func TestJobsAreScopedToTheirSession(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	workDir := t.TempDir()
	first, err := reg.start("a", "echo from-a", workDir, logDir)
	require.NoError(t, err)
	second, err := reg.start("b", "echo from-b", workDir, logDir)
	require.NoError(t, err)

	require.Equal(t, "job-1", first.info().ID)
	require.Equal(t, "job-1", second.info().ID)
	require.NotSame(t, first, second)

	require.Same(t, first, reg.lookup("a", "job-1"))
	require.Same(t, second, reg.lookup("b", "job-1"))

	require.Nil(t, reg.lookup("a", "job-2"), "a session sees only the ids it minted")
	require.Nil(t, reg.lookup("nobody", "job-1"))

	waitFinished(t, first)
	waitFinished(t, second)
	require.False(t, reg.collect("a", "job-2"), "another session's id is not this session's result")
}

// The per-session cap is a real bound: the ninth running job is refused
// with a message the model can read, and finishing one frees a slot.
func TestJobCapRefusesTheNinth(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	workDir := t.TempDir()
	jobs := make([]*backgroundJob, 0, maxSessionJobs)
	for range maxSessionJobs {
		job, err := reg.start("s", "sleep 60", workDir, logDir)
		require.NoError(t, err)
		jobs = append(jobs, job)
	}

	_, err := reg.start("s", "sleep 60", workDir, logDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), strconv.Itoa(maxSessionJobs))
	require.Contains(t, err.Error(), "wait for one to finish")

	// The cap is per session: another session still has room.
	other, err := reg.start("other", "sleep 60", workDir, logDir)
	require.NoError(t, err)

	// Cancelling records is not enough to free a slot: only a finished
	// job does. Cancel through the registry and wait for the slots back.
	for _, job := range jobs {
		require.NoError(t, reg.cancel("s", job.info().ID))
	}
	for _, job := range jobs {
		require.Equal(t, JobCancelled, waitFinished(t, job).State)
	}
	_, err = reg.start("s", "echo again", workDir, logDir)
	require.NoError(t, err)

	reg.cancelSession("s")
	reg.cancelSession("other")
	require.Equal(t, JobCancelled, waitFinished(t, other).State)
}

// The in-memory tail is bounded; the log on disk keeps everything.
func TestJobOutputTailIsTruncatedButLogIsNot(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	job, err := reg.start("s", "head -c 200000 /dev/zero | tr '\\0' x", t.TempDir(), logDir)
	require.NoError(t, err)

	info := waitFinished(t, job)
	require.Len(t, info.Output, jobOutputTailBytes)
	require.Equal(t, strings.Repeat("x", jobOutputTailBytes), info.Output)

	logged, err := os.ReadFile(info.LogPath)
	require.NoError(t, err)
	require.Len(t, logged, 200000, "the log keeps what the tail dropped")
}

// jobTail keeps the last bytes written, in order, whatever the shape of
// the writes; its buffer never grows past the cap.
func TestJobTailKeepsTheLastBytes(t *testing.T) {
	t.Parallel()

	var tail jobTail
	total := jobOutputTailBytes*2 + 123
	written := make([]byte, total)
	for i := range written {
		written[i] = byte('a' + i%26)
	}
	// Varying write sizes, including ones that straddle the ring's wrap,
	// exercise both copy branches.
	for off := 0; off < total; {
		step := min(1+off%1000, total-off)
		tail.append(written[off : off+step])
		off += step
	}
	require.Len(t, tail.String(), jobOutputTailBytes)
	require.Equal(t, string(written[total-jobOutputTailBytes:]), tail.String())
	require.LessOrEqual(t, len(tail.buf), jobOutputTailBytes)

	// A single write larger than the whole tail keeps only its end.
	var big jobTail
	big.append(written)
	require.Equal(t, string(written[total-jobOutputTailBytes:]), big.String())
}

// requireWoken fails the test unless wake closes within a generous bound.
func requireWoken(t *testing.T, wake <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-wake:
	case <-time.After(30 * time.Second):
		require.Fail(t, msg)
	}
}

// requireNotWoken fails the test if wake has already closed.
func requireNotWoken(t *testing.T, wake <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-wake:
		require.Fail(t, msg)
	default:
	}
}

// A job's registration and its finish each wake everyone waiting on its
// session, once, on the close-and-replace channel a later wait will
// select on. The job runs until cancelled, so each wakeup is pinned to
// the event that caused it.
func TestJobRegistrationAndFinishWakeTheSession(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)

	registered := reg.signalChan("s")
	job, err := reg.start("s", "sleep 60", t.TempDir(), logDir)
	require.NoError(t, err)
	requireWoken(t, registered, "registering a job did not wake the session")

	finished := reg.signalChan("s")
	requireNotWoken(t, finished, "the channel fired before the job finished")

	require.NoError(t, reg.cancel("s", job.id))
	requireWoken(t, finished, "the finish of a job did not wake the session")
	require.Equal(t, JobCancelled, waitFinished(t, job).State)

	requireNotWoken(t, reg.signalChan("s"), "the channel fired without another event")
}

// A wait can name a job before the start beside it registers the id:
// await parks on the registry's signal and returns the job once it is
// registered.
func TestJobAwaitReturnsAJobRegisteredAfterIt(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	awaited := make(chan *backgroundJob, 1)
	go func() { awaited <- reg.await(ctx, "s", "job-1") }()
	require.Never(t, func() bool { return len(awaited) > 0 }, 100*time.Millisecond, 5*time.Millisecond,
		"an unminted job id is held, not failed")

	job, err := reg.start("s", "sleep 60", t.TempDir(), logDir)
	require.NoError(t, err)
	t.Cleanup(func() { reg.cancelSession("s") })

	select {
	case got := <-awaited:
		require.Same(t, job, got)
	case <-ctx.Done():
		require.Fail(t, "await did not return the job registered after it")
	}
	require.NoError(t, ctx.Err(), "the job was found on its registration, not on the deadline")
}

// Only an id above every one the session minted is worth waiting for:
// anything else resolves, or fails, without waiting, and a pending id
// gives up when its context ends.
func TestJobAwaitWaitsOnlyForUnmintedJobIDs(t *testing.T) {
	t.Parallel()

	reg := newJobRegistry()
	minted, err := reg.reserve("s", "echo minted", t.TempDir(), func() {})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	require.Same(t, minted, reg.await(ctx, "s", minted.id))
	for _, id := range []string{"timer-1", "bg-1", "job-0", "job-01", "job-+2", "job-x"} {
		require.Nil(t, reg.await(ctx, "s", id), id)
	}
	require.NoError(t, ctx.Err(), "ids that cannot be pending fail without waiting")

	done, stop := context.WithCancel(t.Context())
	stop()
	require.Nil(t, reg.await(done, "s", "job-2"), "a pending id gives up with its context")
}

// A job whose start fails after its id was minted is failed and dropped,
// and the session is woken: a wait holding the record sees it end, and a
// wait parked on the id finds it minted and gone instead of holding on.
func TestJobDropFailsTheRecordAndWakesTheSession(t *testing.T) {
	t.Parallel()

	reg := newJobRegistry()
	job, err := reg.reserve("s", "echo never", t.TempDir(), func() {})
	require.NoError(t, err)

	wake := reg.signalChan("s")
	reg.drop(job, errors.New("no log"))
	requireWoken(t, wake, "dropping a job did not wake the session")

	require.Equal(t, JobFailed, job.info().State)
	require.Nil(t, reg.lookup("s", job.id))
	require.Zero(t, reg.runningCount("s"))
	got, pending := reg.resolve("s", job.id)
	require.Nil(t, got)
	require.False(t, pending, "a minted id is never pending again")
}

func TestMintedIDSeqRoundTripsMintedID(t *testing.T) {
	t.Parallel()

	for _, seq := range []int{1, 9, 10, 12345} {
		got, ok := mintedIDSeq(jobIDPrefix, mintedID(jobIDPrefix, seq))
		require.True(t, ok)
		require.Equal(t, seq, got)
	}
	for _, id := range []string{"", "job-", "job-0", "job--1", "job-007", "job- 1", "Job-1", "timer-1"} {
		_, ok := mintedIDSeq(jobIDPrefix, id)
		require.False(t, ok, id)
	}
}

// Cancelling a session cancels the jobs it is still running and forgets
// them: a cancelled turn leaves no job behind to wait on or collect.
func TestJobSessionCancelCancelsRunningJobs(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	workDir := t.TempDir()
	job, err := reg.start("s", "sleep 60", workDir, logDir)
	require.NoError(t, err)
	done, err := reg.start("s", "echo finished", workDir, logDir)
	require.NoError(t, err)
	waitFinished(t, done)

	wake := reg.signalChan("s")
	reg.cancelSession("s")

	select {
	case <-wake:
	case <-time.After(30 * time.Second):
		require.Fail(t, "cancelling a session did not wake its waiters")
	}
	require.Equal(t, JobCancelled, job.info().State)
	require.Zero(t, reg.lookup("s", job.info().ID), "a finished session's records are gone")
	require.Zero(t, reg.runningCount("s"))
}

// An explicit cancel stops a running job and keeps its record, so the
// cancelled result is still collectable; a finished or unknown job cannot
// be cancelled at all.
func TestJobExplicitCancelKeepsTheRecord(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	workDir := t.TempDir()
	job, err := reg.start("explicit", "sleep 60", workDir, logDir)
	require.NoError(t, err)

	require.NoError(t, reg.cancel("explicit", job.info().ID))
	info := waitFinished(t, job)
	require.Equal(t, JobCancelled, info.State)
	require.Nil(t, info.ExitCode)
	require.Same(t, job, reg.lookup("explicit", info.ID))
	require.True(t, reg.collect("explicit", info.ID))

	require.Error(t, reg.cancel("explicit", info.ID), "a finished job has nothing left to cancel")
	require.ErrorContains(t, reg.cancel("explicit", "job-99"), "unknown background job")
}

// A job with nothing to run or no shell to run it in is refused before
// anything is started.
func TestJobStartRefusesEmptyCommand(t *testing.T) {
	t.Parallel()

	reg, logDir := newTestJobRegistry(t)
	_, err := reg.start("s", "   ", t.TempDir(), logDir)
	require.ErrorContains(t, err, "needs a command")
	require.Zero(t, reg.runningCount("s"), "a refused start takes no slot")
}

// TestRunningJobsReportsEveryJobOldestFirst pins the strip's feed: a
// session's jobs in mint order, terminal ones included so a viewer can
// reap a row, and without the output a status viewer never reads.
func TestRunningJobsReportsEveryJobOldestFirst(t *testing.T) {
	t.Parallel()
	requireJobShell(t)

	reg, logDir := newTestJobRegistry(t)
	dir := t.TempDir()
	first, err := reg.start("s", "echo one", dir, logDir)
	require.NoError(t, err)
	waitFinished(t, first)
	_, err = reg.start("s", "echo two", dir, logDir)
	require.NoError(t, err)

	c := &coordinator{jobs: reg}
	infos := c.RunningJobs("s")
	require.Len(t, infos, 2)
	require.Equal(t, "job-1", infos[0].ID)
	require.Equal(t, JobExited, infos[0].State)
	require.Empty(t, infos[0].Output, "a feed entry carries no output")
	require.Equal(t, "job-2", infos[1].ID)
	require.Equal(t, JobRunning, infos[1].State)
	require.Equal(t, "echo two", infos[1].Command)

	require.Empty(t, c.RunningJobs("other"), "another session's jobs stay its own")
}
