package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/stubbedev/harness/internal/crash"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/toolname"
)

// dispatchSpec is what continuing a dispatch needs: which subagent runs it,
// how its models were chosen, and whether it can be continued at all.
type dispatchSpec struct {
	// agentType is the subagent the dispatch runs: a built-in (task, fast)
	// or a discovered subagent's name.
	agentType string
	// color and model are what the runtime and the tasks strip show.
	color string
	model string
	// resumable is false for a dispatch whose child session cannot be
	// continued in place: an isolated worktree dispatch loses its tree when
	// the run ends.
	resumable bool
}

// errNotResumable is returned when a dispatch cannot be continued in place.
var errNotResumable = errors.New("cannot be resumed")

// subagentResumeNote is the prompt a resumed child reads. It is stored as
// harness context, so the transcript shows the child's work and not the
// plumbing that restarted it.
func subagentResumeNote(reason string) string {
	return fmt.Sprintf(`<system_reminder>
A previous run of yours in this session ended before it finished: %s.
The conversation above is your own: your earlier tool calls already did what
they did, and the files you changed are changed. Continue from where the work
stopped instead of starting over, and check the state of anything you are
unsure about before touching it again.
Do not mention this reminder.
</system_reminder>`, reason)
}

// ResumeSubagent continues a finished sub-agent run in its own child session.
// It is the one resume entry point: automatic resumption, the agent tool's
// resume call and the TUI all come through here.
//
// Continuing the existing session rather than dispatching a fresh one is the
// point: the child's whole conversation is persisted, so the request sent to
// the provider shares its prefix with the ones already cached for it.
//
// A resume fails rather than silently running a different agent when the
// subagent's definition no longer exists.
func (c *coordinator) ResumeSubagent(ctx context.Context, childSessionID, reason string) error {
	run, ok := c.subagentRuns.lookupByChildRecorded(childSessionID)
	if !ok {
		return fmt.Errorf("no dispatch of this workspace runs session %s", childSessionID)
	}
	return c.resumeRun(ctx, run, reason, false)
}

// ResumableRun is a session's sub-agent run that stopped without finishing
// and can be continued in its own child session.
type ResumableRun struct {
	ChildSessionID string
	Name           string
	Color          string
	Model          string
	Status         subagents.RunStatus
}

// RecoverSubagents implements Coordinator: it reads the dispatches a session's
// transcript records and keeps the interrupted ones, so a frontend starting
// after they died still shows them, and reports every run of the session that
// can be continued with the status it stopped in. A run that completed is
// never reported.
func (c *coordinator) RecoverSubagents(ctx context.Context, sessionID string) []ResumableRun {
	c.hydrateSubagentRuns(ctx, sessionID)
	var stopped []ResumableRun
	for _, run := range c.subagentRuns.runsOf(sessionID) {
		if r, ok := run.resumableRun(); ok {
			stopped = append(stopped, r)
		}
	}
	return stopped
}

// resumeRun starts a new turn in a finished child run's own session. auto
// marks a resume harness decided on rather than one the model or the user
// asked for.
func (c *coordinator) resumeRun(ctx context.Context, run *backgroundRun, reason string, auto bool) error {
	if !run.spec.resumable {
		return fmt.Errorf("%s %w: it ran in an isolated worktree, which is gone", run.agentName, errNotResumable)
	}
	child, err := c.sessions.Get(ctx, run.childSession)
	if err != nil {
		return fmt.Errorf("read the child session to resume: %w", err)
	}
	if child.ParentSessionID != run.parentSession {
		return fmt.Errorf("session %s is not a sub-agent of %s", run.childSession, run.parentSession)
	}
	build := c.buildSubagent
	if build == nil {
		build = c.buildDispatchAgent
	}
	agent, models, err := build(ctx, run.spec.agentType)
	if err != nil {
		return fmt.Errorf("rebuild the %s agent: %w", run.agentName, err)
	}
	if c.subagentRuns.isRunning(run.childSession) || !run.reactivate() {
		return fmt.Errorf("%s is already running", run.agentName)
	}
	if auto {
		run.suppressAutoResume()
	}

	// The child outlives the turn that resumed it, exactly like a fresh
	// background dispatch: the turn that restarted it may end long before
	// the work is done.
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	register := c.subagentRuns.register(run.childSession, cancelRun)
	params := subAgentParams{
		Agent:      agent,
		Models:     models,
		SessionID:  run.parentSession,
		Prompt:     subagentResumeNote(reason),
		AgentName:  run.agentName,
		AgentColor: run.spec.color,
		AgentModel: run.spec.model,
		Resume:     true,
	}
	c.launchBackgroundRun(runCtx, cancelRun, register, child, params, run)
	return nil
}

// resumeResult reports a resume to the model: what was restarted and how its
// result will arrive.
func resumeResult(runs []*backgroundRun) fantasy.ToolResponse {
	if len(runs) == 0 {
		return fantasy.NewTextResponse("")
	}
	return withBackgroundMetadata(fantasy.NewTextResponse(fmt.Sprintf(
		"Resumed %d agent(s) in their own sessions: %s. Each continues the conversation it already had; collect their results by calling the %s tool.",
		len(runs), describeRuns(runs), toolname.Wait)), runs)
}

// resumeReason says why a run is being continued, in the child's own terms.
func resumeReason(run *backgroundRun) string {
	_, status, _, _ := run.snapshot()
	switch status {
	case subagents.StatusCancelled:
		return "it was cancelled"
	case subagents.StatusFailed:
		return "the request failed"
	default:
		return "the session ended before it finished"
	}
}

// resumeSubagents is the agent tool with resume: it continues the named
// agents, or every interrupted agent of the session when no handle is named.
func (c *coordinator) resumeSubagents(ctx context.Context, parentSession string, requested []string) fantasy.ToolResponse {
	c.hydrateSubagentRuns(ctx, parentSession)
	var targets []*backgroundRun
	if ids := uniqueHandles(requested); len(ids) > 0 {
		var unknown []string
		for _, id := range ids {
			run, ok := c.subagentRuns.lookupByHandle(parentSession, id)
			if !ok {
				unknown = append(unknown, id)
				continue
			}
			targets = append(targets, run)
		}
		if len(unknown) > 0 {
			return fantasy.NewTextErrorResponse(fmt.Sprintf(
				"unknown agent handle(s): %s. Handles this session owns: %s",
				strings.Join(unknown, ", "), strings.Join(c.subagentRuns.handles(parentSession), ", ")))
		}
	} else {
		targets = c.interruptedRuns(parentSession)
		if len(targets) == 0 {
			return fantasy.NewTextErrorResponse("nothing to resume: this session has no interrupted agents")
		}
	}

	var resumed []*backgroundRun
	var failures []string
	for _, run := range targets {
		if err := c.resumeRun(ctx, run, resumeReason(run), false); err != nil {
			failures = append(failures, fmt.Sprintf("%s (%s): %v", run.agentName, run.handle, err))
			continue
		}
		resumed = append(resumed, run)
	}
	if len(resumed) == 0 {
		return fantasy.NewTextErrorResponse("nothing was resumed: " + strings.Join(failures, "; "))
	}
	response := resumeResult(resumed)
	if len(failures) > 0 {
		response.Content += "\n\nNot resumed: " + strings.Join(failures, "; ")
	}
	return response
}

// interruptedRuns lists the session's runs that can be continued, oldest
// first.
func (c *coordinator) interruptedRuns(parentSession string) []*backgroundRun {
	var runs []*backgroundRun
	for _, run := range c.subagentRuns.runsOf(parentSession) {
		if run.resumable() {
			runs = append(runs, run)
		}
	}
	return runs
}

// autoResumeInterrupted continues, off the turn's own goroutine, every
// interrupted sub-agent of a session. It runs as the session's next turn
// starts: harness always continues the conversation a child already had,
// rather than spending the user's prompt on rediscovering work already done.
//
// It never blocks the turn, and each resumed run reports itself to the
// dispatching session's inbox, so the model learns the handle and can collect
// the result with the wait tool.
func (c *coordinator) autoResumeInterrupted(ctx context.Context, parentSessionID string) {
	c.background.add()
	crash.Go("coordinator.autoResumeInterrupted", func() {
		defer c.background.done()
		c.resumeInterrupted(context.WithoutCancel(ctx), parentSessionID)
	})
}

// resumeInterrupted is autoResumeInterrupted's body, on a goroutine of its
// own.
func (c *coordinator) resumeInterrupted(ctx context.Context, parentSessionID string) {
	c.hydrateSubagentRuns(ctx, parentSessionID)
	for _, run := range c.interruptedRuns(parentSessionID) {
		if run.autoResumeSuppressed() {
			continue
		}
		reason := resumeReason(run)
		if err := c.resumeRun(ctx, run, reason, true); err != nil {
			slog.Warn("Failed to resume interrupted subagent",
				"agent", run.agentName, "child_session", run.childSession, "error", err)
			// One automatic attempt per run and process: an agent that
			// cannot be rebuilt fails the same way every turn, and the user
			// can still ask for it explicitly.
			run.suppressAutoResume()
			continue
		}
		if err := c.subagentRuns.inbox.record(parentSessionID, SubagentInboxMessage{
			AgentName:      run.agentName,
			Handle:         run.handle,
			ChildSessionID: run.childSession,
			Text: fmt.Sprintf(
				"%s was interrupted and has been resumed automatically in the same session, as handle %s. Its result arrives when you call the %s tool.",
				run.agentName, run.handle, toolname.Wait),
		}); err != nil {
			slog.Warn("Failed to announce resumed subagent", "agent", run.agentName, "error", err)
			continue
		}
		c.subagentRuns.inbox.notify(parentSessionID)
	}
}

// hydrateSubagentRuns reads the dispatches a session's transcript records and
// registers the ones that stopped without finishing, so a process that starts
// after they died can see and continue them. Only what arrived since the last
// scan is read again, so it is cheap to call on every refresh.
//
// Only the agent tool's dispatches are recoverable: the research tool builds
// its own throwaway agent and workspace, which cannot be continued.
func (c *coordinator) hydrateSubagentRuns(ctx context.Context, parentSessionID string) {
	if c.sessions == nil || c.messages == nil {
		return
	}
	msgs, err := c.transcriptSince(ctx, parentSessionID)
	if err != nil {
		slog.Warn("Failed to read a session's dispatches", "session", parentSessionID, "error", err)
		return
	}
	if len(msgs) == 0 {
		return
	}
	handles := dispatchHandles(msgs)
	for _, msg := range msgs {
		if msg.Role != message.Assistant {
			continue
		}
		for _, call := range msg.ToolCalls() {
			if call.Name != AgentToolName {
				continue
			}
			params, kind, decided := DecodeAgentCall(call)
			if !decided || kind != AgentCallDispatch {
				continue
			}
			child := session.AgentToolSessionID(msg.ID, call.ID)
			if c.subagentRuns.discovered(child) {
				continue
			}
			c.recoverDispatch(ctx, parentSessionID, child, handles[call.ID], msg, params)
		}
	}
	c.subagentRuns.setScan(parentSessionID, msgs[len(msgs)-1].ID)
}

// transcriptSince reads the parent session's messages from the last one the
// dispatch scan saw, the whole transcript on the first scan.
func (c *coordinator) transcriptSince(ctx context.Context, parentSessionID string) ([]message.Message, error) {
	since := c.subagentRuns.scanSince(parentSessionID)
	if since == "" {
		return c.messages.List(ctx, parentSessionID)
	}
	msgs, err := c.messages.ListFrom(ctx, parentSessionID, since)
	if err != nil {
		// The anchor is gone (the session was rewound past it): read the
		// transcript again from the top rather than staying blind.
		return c.messages.List(ctx, parentSessionID)
	}
	return msgs, nil
}

// recoverDispatch registers the run behind one dispatch the transcript
// records, when that run can be continued.
func (c *coordinator) recoverDispatch(ctx context.Context, parentSessionID, childSessionID, handle string, msg message.Message, params AgentDispatchParams) {
	c.subagentRuns.markDiscovered(childSessionID)
	// Isolated dispatches ran in a worktree that was discarded with the run,
	// so the conversation cannot be continued in place.
	if params.Isolation != "" {
		return
	}
	if _, err := c.sessions.Get(ctx, childSessionID); err != nil {
		// The dispatch never created a session (its build or validation
		// failed), so there is nothing to continue.
		return
	}
	if _, ok := c.subagentRuns.lookupByChildRecorded(childSessionID); ok {
		return
	}
	reason, resumable := c.childRunState(ctx, childSessionID)
	if !resumable {
		return
	}
	agentType := params.AgentType()
	spec := dispatchSpec{
		agentType: agentType,
		color:     subagents.AutoColor(agentType),
		resumable: true,
	}
	if sa := findSubagentByName(c.activeSubagentsList(), agentType); sa != nil {
		spec.color = sa.ResolvedColor()
		spec.model = sa.Model
	}
	c.subagentRuns.registerRecovered(parentSessionID, childSessionID, agentType, handle, spec)
	slog.Debug("Recovered an interrupted subagent",
		"agent", agentType, "child_session", childSessionID, "reason", reason)
	c.runtime.RegisterInterrupted(parentSessionID, childSessionID, agentType, spec.color, spec.model,
		time.Unix(msg.CreatedAt, 0))
}

// childRunState reports whether a child session stopped without finishing,
// with the reason to hand the model, and whether continuing it makes sense at
// all. A session with no messages never got going.
func (c *coordinator) childRunState(ctx context.Context, childSessionID string) (reason string, resumable bool) {
	msgs, err := c.messages.List(ctx, childSessionID)
	if err != nil {
		slog.Warn("Failed to read a child session", "session", childSessionID, "error", err)
		return "", false
	}
	if len(msgs) == 0 {
		return "", false
	}
	last := msgs[len(msgs)-1]
	if last.Role != message.Assistant {
		return "the turn that answered it never ran", true
	}
	switch last.FinishReason() {
	case message.FinishReasonEndTurn, message.FinishReasonMaxTokens:
		if strings.TrimSpace(last.Content().Text) != "" {
			return "", false
		}
		return "its final answer never arrived", true
	case message.FinishReasonError:
		return "the request failed", true
	case message.FinishReasonCanceled:
		return "it was cancelled", true
	case message.FinishReasonInterrupted:
		return "the session ended before it finished", true
	case message.FinishReasonContentFilter:
		return "", false
	default:
		return "its turn never finished", true
	}
}

// dispatchHandles maps each dispatch tool call ID the transcript answers to the
// handle of the run it started. A blocking dispatch never reported one, so it
// is absent.
func dispatchHandles(msgs []message.Message) map[string]string {
	handles := make(map[string]string)
	for _, msg := range msgs {
		if msg.Role != message.Tool {
			continue
		}
		for _, result := range msg.ToolResults() {
			handle := dispatchHandle(result.Metadata)
			if handle != "" {
				handles[result.ToolCallID] = handle
			}
		}
	}
	return handles
}

// dispatchHandle reads the first background handle out of a dispatch result's
// metadata.
func dispatchHandle(metadata string) string {
	if metadata == "" {
		return ""
	}
	var meta BackgroundJobs
	if err := json.Unmarshal([]byte(metadata), &meta); err != nil {
		return ""
	}
	for _, job := range meta.Jobs {
		if job.Handle != "" {
			return job.Handle
		}
	}
	return ""
}
