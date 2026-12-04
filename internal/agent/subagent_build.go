package agent

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/stubbedev/harness/internal/agent/prompt"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/skills"
	"github.com/stubbedev/harness/internal/subagents"
)

// builtinLazyAgent builds the memoized builder for a built-in subagent type,
// or returns nil for a type that is not built in. It is the one place that
// knows which prompt and configuration a built-in dispatch runs, so a fresh
// dispatch and a resume of one build the same agent.
func (c *coordinator) builtinLazyAgent(agentType string) (*lazyAgent, error) {
	cfg, ok := c.cfg.Config().Agents[agentType]
	if !ok {
		return nil, fmt.Errorf("%s agent not configured", agentType)
	}
	workdir := prompt.WithWorkingDir(c.cfg.WorkingDir())
	switch agentType {
	case config.AgentTask:
		pr, err := taskPrompt(workdir)
		if err != nil {
			return nil, err
		}
		return &lazyAgent{coord: c, prompt: pr, cfg: cfg}, nil
	case config.AgentFast:
		pr, err := fastPrompt(workdir)
		if err != nil {
			return nil, err
		}
		// The fast agent is the task agent on the small model: the `small`
		// alias routes buildAgent to the globally selected small model, the
		// same one the coordinator already builds for summarization.
		return &lazyAgent{coord: c, prompt: pr, cfg: cfg, model: subagentModel{Model: subagents.ModelAliasSmall}}, nil
	default:
		return nil, nil
	}
}

// buildDispatchAgent builds the agent a dispatch of agentType runs, with the
// model selection it was built with. It is the resume path: a fresh dispatch
// memoizes its built-in agents instead.
func (c *coordinator) buildDispatchAgent(ctx context.Context, agentType string) (SessionAgent, subagentModel, error) {
	lazy, err := c.builtinLazyAgent(agentType)
	if err != nil {
		return nil, subagentModel{}, err
	}
	if lazy != nil {
		agent, err := lazy.get(ctx)
		return agent, lazy.model, err
	}
	sa := findSubagentByName(c.activeSubagentsList(), agentType)
	if sa == nil {
		return nil, subagentModel{}, fmt.Errorf("unknown subagent type %q: its definition no longer exists", agentType)
	}
	return c.buildNamedSubagent(ctx, sa, c.cfg.WorkingDir(), nil)
}

// buildNamedSubagent builds the agent a discovered subagent runs. workspace is
// nil for a dispatch in the working tree.
func (c *coordinator) buildNamedSubagent(ctx context.Context, sa *subagents.Subagent, workingDir string, workspace *agentWorkspace) (SessionAgent, subagentModel, error) {
	coderCfg, ok := c.cfg.Config().Agents[config.AgentCoder]
	if !ok {
		return nil, subagentModel{}, errors.New("coder agent not configured")
	}
	activeSkills := c.activeSkillsList()
	subPr, err := subagentPrompt(
		sa,
		activeSkills,
		prompt.WithWorkingDir(workingDir),
		// Reuse the skills the coordinator already holds instead of letting
		// prompt.Build re-walk every configured skills path. The dispatcher
		// tool is Parallel, so N concurrent dispatches would otherwise each
		// pay a full recursive walk before their first token.
		prompt.WithAvailableSkillsXML(skills.ToPromptXML(activeSkills)),
	)
	if err != nil {
		return nil, subagentModel{}, fmt.Errorf("build subagent prompt %q: %w", sa.Name, err)
	}
	// Build on a local group and wait before returning: the agent must not
	// start promptless/toolless, and a build failure must land in the caller
	// as a tool error rather than in the coordinator-wide readyWg, whose
	// sticky error would fail every subsequent turn.
	var buildWg errgroup.Group
	models := subagentModel{Effort: sa.Effort, Model: sa.Model, Provider: sa.Provider}
	agent, err := c.buildAgent(ctx, subPr, sa.ToConfigAgent(coderCfg), true, models, &buildWg, workspace)
	if err == nil {
		err = buildWg.Wait()
	}
	if err != nil {
		return nil, subagentModel{}, fmt.Errorf("build subagent %q: %w", sa.Name, err)
	}
	return agent, models, nil
}
