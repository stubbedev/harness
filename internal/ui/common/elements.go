package common

import (
	"cmp"
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/ui/styles"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// FormatReasoningEffort formats a reasoning effort level for display.
func FormatReasoningEffort(effort string) string {
	if effort == "" {
		return ""
	}
	if effort == "xhigh" {
		return "X-High"
	}
	return cases.Title(language.English).String(effort)
}

// FormatSubagentTokenCount returns the compact "N tok" summary for a
// prompt/completion token pair ("840 tok", "12.3k tok", "1.2M tok"),
// empty when both are zero. Single source for the task strip and the
// sidebar panel.
func FormatSubagentTokenCount(prompt, completion int64) string {
	tokens := prompt + completion
	if tokens <= 0 {
		return ""
	}
	return FormatTokens(tokens)
}

// SubagentStatusSuffix renders a non-running subagent status in the
// shared parenthesized form. Live statuses render empty: the task strip
// shows a spinner for them and the list views simply omit them.
func SubagentStatusSuffix(t *styles.Styles, status subagents.RunStatus) string {
	if status == "" || status == subagents.StatusRunning {
		return ""
	}
	return t.Resource.AdditionalText.Render("(" + string(status) + ")")
}

// ModelContextInfo contains token usage and cost information for a model.
type ModelContextInfo struct {
	ContextUsed    int64
	ModelContext   int64
	Cost           float64
	EstimatedUsage bool
}

// ModelInfo renders model information including name, provider, reasoning
// settings, and optional context usage/cost.
func ModelInfo(t *styles.Styles, modelName, providerName, reasoningInfo string, context *ModelContextInfo, width int) string {
	modelIcon := t.ModelInfo.Icon.Render(t.Display.Marks().Model)
	modelName = t.ModelInfo.Name.Render(modelName)

	// Build first line with model name and optionally provider on the same line
	var firstLine string
	if providerName != "" {
		providerInfo := t.ModelInfo.Provider.Render(fmt.Sprintf("via %s", providerName))
		modelWithProvider := fmt.Sprintf("%s %s %s", modelIcon, modelName, providerInfo)

		// Check if it fits on one line
		if lipgloss.Width(modelWithProvider) <= width {
			firstLine = modelWithProvider
		} else {
			// If it doesn't fit, put provider on next line
			firstLine = fmt.Sprintf("%s %s", modelIcon, modelName)
		}
	} else {
		firstLine = fmt.Sprintf("%s %s", modelIcon, modelName)
	}

	parts := []string{firstLine}

	// If provider didn't fit on first line, add it as second line
	if providerName != "" && !strings.Contains(firstLine, "via") {
		providerInfo := fmt.Sprintf("via %s", providerName)
		parts = append(parts, t.ModelInfo.ProviderFallback.Render(providerInfo))
	}

	if reasoningInfo != "" {
		parts = append(parts, t.ModelInfo.Reasoning.Render(reasoningInfo))
	}

	if context != nil {
		formattedInfo := formatTokensAndCost(t, context.ContextUsed, context.ModelContext, context.Cost, context.EstimatedUsage)
		parts = append(parts, lipgloss.NewStyle().PaddingLeft(2).Render(formattedInfo))
	}

	return lipgloss.NewStyle().Width(width).Render(
		lipgloss.JoinVertical(lipgloss.Left, parts...),
	)
}

// formatTokensAndCost formats token usage and cost with appropriate units
// (K/M) and percentage of context window.
func formatTokensAndCost(t *styles.Styles, tokens, contextWindow int64, cost float64, estimated bool) string {
	formattedTokens := FormatCount(tokens)

	var percentage float64
	if contextWindow > 0 {
		percentage = (float64(tokens) / float64(contextWindow)) * 100
	}

	formattedCost := t.ModelInfo.Cost.Render(fmt.Sprintf("$%.2f", cost))

	formattedTokens = t.ModelInfo.TokenCount.Render(fmt.Sprintf("(%s)", formattedTokens))
	percentageText := fmt.Sprintf("%d%%", int(percentage))
	if estimated {
		percentageText = "~" + percentageText
	}
	formattedPercentage := t.ModelInfo.TokenPercentage.Render(percentageText)
	formattedTokens = fmt.Sprintf("%s %s", formattedPercentage, formattedTokens)
	if percentage > 80 {
		formattedTokens = fmt.Sprintf("%s %s", styles.LSPWarningIcon, formattedTokens)
	}

	return fmt.Sprintf("%s %s", formattedTokens, formattedCost)
}

// StatusOpts defines options for rendering a status line with icon, title,
// description, and optional extra content.
type StatusOpts struct {
	Icon             string // if empty no icon will be shown
	Title            string
	TitleColor       color.Color
	Description      string
	DescriptionColor color.Color
	ExtraContent     string // additional content to append after the description
}

// Status renders a status line with icon, title, description, and extra
// content. The description is truncated if it exceeds the available width.
func Status(t *styles.Styles, opts StatusOpts, width int) string {
	icon := opts.Icon
	title := opts.Title
	description := opts.Description

	titleColor := cmp.Or(opts.TitleColor, t.Resource.DefaultTitleFg)
	descriptionColor := cmp.Or(opts.DescriptionColor, t.Resource.DefaultDescFg)

	title = t.Resource.RowTitleBase.Foreground(titleColor).Render(title)

	if description != "" {
		extraContentWidth := lipgloss.Width(opts.ExtraContent)
		if extraContentWidth > 0 {
			extraContentWidth += 1
		}
		description = ansi.Truncate(description, width-lipgloss.Width(icon)-lipgloss.Width(title)-2-extraContentWidth, t.Display.Marks().Truncation)
		description = t.Resource.RowDescBase.Foreground(descriptionColor).Render(description)
	}

	var content []string
	if icon != "" {
		content = append(content, icon)
	}
	content = append(content, title)
	if description != "" {
		content = append(content, description)
	}
	if opts.ExtraContent != "" {
		content = append(content, opts.ExtraContent)
	}

	return strings.Join(content, " ")
}

// Section renders a section header with a title; the remaining width is
// empty space. Right-aligned info keeps its position and is truncated
// rather than dropped when it cannot fit.
func Section(t *styles.Styles, text string, width int, info ...string) string {
	text = t.Section.Title.Render(text)
	if width > 0 {
		text = ansi.Truncate(text, width, t.Display.Marks().Truncation)
	}
	infoText := strings.TrimSpace(strings.Join(info, " "))
	if infoText == "" {
		return text
	}

	available := width - lipgloss.Width(text) - 2
	if available <= 0 {
		return text
	}
	if lipgloss.Width(infoText) > available {
		infoText = ansi.Truncate(infoText, available, t.Display.Marks().Truncation)
	}
	gap := max(width-lipgloss.Width(text)-lipgloss.Width(infoText)-1, 1)
	return text + strings.Repeat(" ", gap) + " " + infoText
}

// DialogTitle renders a dialog title in the given foreground gradient,
// padded with empty space to the full width. When the title alone exceeds
// the available width it is truncated with an ellipsis so it never wraps.
// The input's own styling is stripped and the title style's frame dropped
// before the gradient: the ramp is applied one grapheme at a time, so any
// style around the text would be repeated on every cluster.
func DialogTitle(t *styles.Styles, title string, width int, fromColor, toColor color.Color) string {
	base := t.Dialog.Title.Padding(0)
	title = styles.ApplyForegroundGrad(base, ansi.Strip(title), fromColor, toColor)
	if width > 0 && lipgloss.Width(title) > width {
		return ansi.Truncate(title, width, t.Display.Marks().Truncation)
	}
	return PadToWidth(title, width)
}
