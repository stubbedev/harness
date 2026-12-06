package model

import (
	"cmp"
	"fmt"

	"charm.land/lipgloss/v2"

	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/common"
)

// needsSetup reports whether the user still has to connect a provider and
// pick a model. Until then no agent can start, so every surface that would
// otherwise claim the app is ready says what to do instead.
func (m *UI) needsSetup() bool {
	// A UI built without its shared context or workspace has no
	// configuration to judge, so it cannot be missing setup.
	if m.com == nil || m.com.Workspace == nil {
		return false
	}
	cfg := m.com.Config()
	// A config built in memory may not have its provider map yet; treat
	// that like an empty one.
	if cfg == nil || cfg.Providers == nil || !cfg.IsConfigured() {
		return true
	}
	selected := cfg.Models[config.SelectedModelTypeLarge]
	return selected.Provider == "" || selected.Model == ""
}

// setupPrompt is the one wording for the setup state: the landing call to
// action, the editor placeholder and the refused submit all read it, so the
// empty state cannot say two things at once. The key comes from the
// binding, so a rebind moves the instruction with it.
func (m *UI) setupPrompt() string {
	return "Press " + m.keyMap.Models.Help().Key + " to choose a provider and model"
}

// readyPlaceholderText is what the idle editor says: the setup call to
// action until a model is configured, the ready placeholder after.
func (m *UI) readyPlaceholderText() string {
	if m.needsSetup() {
		return m.setupPrompt()
	}
	return m.readyPlaceholder
}

// setupCallToAction replaces the model line while setup is missing: a bare
// glyph would leave a first run with no sign of what stands between it and
// a prompt.
func (m *UI) setupCallToAction(width int) string {
	t := m.com.Styles
	icon := t.ModelInfo.Icon.Render(t.Display.Marks().Model)
	return lipgloss.NewStyle().Width(width).Render(
		fmt.Sprintf("%s %s", icon, t.ModelInfo.Name.Render(m.setupPrompt())),
	)
}

// modelInfo renders the current model information including reasoning
// settings and context usage/cost.
func (m *UI) modelInfo(width int) string {
	model := m.selectedLargeModel()
	reasoningInfo := ""
	providerName := ""

	if model != nil {
		// Get provider name first
		providerConfig, ok := m.com.Config().Providers.Get(model.ModelCfg.Provider)
		if ok {
			providerName = providerConfig.Name

			// Only check reasoning if model can reason
			if model.CatalogCfg.CanReason {
				if len(model.CatalogCfg.ReasoningLevels) == 0 {
					if model.ModelCfg.Think {
						reasoningInfo = "Thinking On"
					} else {
						reasoningInfo = "Thinking Off"
					}
				} else {
					reasoningEffort := cmp.Or(model.ModelCfg.ReasoningEffort, catalog.DefaultReasoningLevel(model.CatalogCfg.ReasoningLevels))
					reasoningInfo = fmt.Sprintf("Reasoning %s", common.FormatReasoningEffort(reasoningEffort))
				}
			}
		}
	}

	var modelContext *common.ModelContextInfo
	if model != nil && m.session != nil {
		modelContext = &common.ModelContextInfo{
			ContextUsed: m.session.CompletionTokens + m.session.PromptTokens,
			Cost:        m.session.Cost,
			// The usable window, not the raw one: the meter should read
			// as a share of what the provider will actually accept.
			ModelContext:   config.UsableContextWindow(model.CatalogCfg, model.ModelCfg),
			EstimatedUsage: m.session.EstimatedUsage,
		}
	}
	var modelName string
	if model != nil {
		modelName = model.CatalogCfg.Name
	}
	return common.ModelInfo(m.com.Styles, modelName, providerName, reasoningInfo, modelContext, width)
}
