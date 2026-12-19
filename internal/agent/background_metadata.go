package agent

import (
	"charm.land/fantasy"
	"github.com/stubbedev/harness/internal/subagents"
)

type BackgroundJob struct {
	Handle    string              `json:"handle"`
	SessionID string              `json:"session_id"`
	Agent     string              `json:"agent"`
	Status    subagents.RunStatus `json:"status"`
	Worktree  *WorktreeResult     `json:"worktree,omitempty"`
}

type BackgroundJobs struct {
	Jobs []BackgroundJob `json:"jobs"`
}

func newBackgroundJob(run *backgroundRun, status subagents.RunStatus) BackgroundJob {
	run.mu.Lock()
	worktree := run.worktree
	run.mu.Unlock()
	return BackgroundJob{Handle: run.handle, SessionID: run.childSession, Agent: run.agentName, Status: status, Worktree: worktree}
}

func reportedStatus(run *backgroundRun) subagents.RunStatus {
	finished, status, _, _ := run.snapshot()
	if !finished {
		return subagents.StatusRunning
	}
	return status
}

func withBackgroundMetadata(response fantasy.ToolResponse, runs []*backgroundRun) fantasy.ToolResponse {
	jobs := make([]BackgroundJob, 0, len(runs))
	for _, run := range runs {
		jobs = append(jobs, newBackgroundJob(run, reportedStatus(run)))
	}
	return withJobsMetadata(response, jobs)
}

func withJobsMetadata(response fantasy.ToolResponse, jobs []BackgroundJob) fantasy.ToolResponse {
	if len(jobs) == 0 {
		return response
	}
	return fantasy.WithResponseMetadata(response, BackgroundJobs{Jobs: jobs})
}
