// Package styles define styling and theming for the project.
package styles

import (
	"fmt"
	"image/color"
	"slices"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/glamour/v2/ansi"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/stubbedev/harness/internal/ui/diffview"
)

const (
	CheckIcon   string = "✓"
	SpinnerIcon string = "⋯"
	ModelIcon   string = "◇"

	ArrowRightIcon string = "→"

	// CodespanPaddingMarkup is how the padding around inline code spans in
	// markdown is written: a concealed [CodespanPadding]. Concealed, it
	// still shows the code's background, so it looks exactly like the
	// blank padding it replaced, but a selection copy can tell it from a
	// no-break space in the message text and turns only it back into the
	// original backtick (see list.HighlightContent). The conceal is
	// switched off with its own reset (SGR 28), which leaves the code's
	// colors alone.
	CodespanPaddingMarkup string = "\x1b[8m" + CodespanPadding + "\x1b[28m"

	// CodespanPadding is the cell content of the codespan padding, written
	// as [CodespanPaddingMarkup].
	//
	// It is a no-break space: being non-breaking, it keeps word wrap from
	// tearing a codespan between its padding and its text. This fork keeps
	// it a plain no-break space without the text-presentation variation
	// selector upstream appends: several terminals render the bare U+FE0E
	// as a visible glyph instead of composing it into the blank, which
	// litters every inline code span with tofu.
	CodespanPadding string = "\u00a0"

	ToolSuccess string = "✓"

	// ToolFailure and ToolCancelled mark a failed or canceled call in
	// a one-liner, where the color alone would be the only cue.
	ToolFailure   string = "✗"
	ToolCancelled string = "⊘"

	// QueuedIcon marks a prompt queued behind the running turn:
	// nf-md-clock_outline. It is private-use area, rendered one cell
	// wide by nerd fonts (uax29 treats PUA as neutral, so width math
	// keeps working); terminals without a nerd font show tofu there.
	QueuedIcon string = "\U000f051b"

	// AgentIcon marks a subagent row in the background tasks strip:
	// nf-md-robot. Private-use area, one cell wide by nerd fonts; see
	// QueuedIcon for the width and tofu story.
	AgentIcon string = "\U000f06a9"

	// MainAgentIcon marks the main session's row in the background
	// tasks strip: nf-md-home. Private-use area, one cell wide by
	// nerd fonts; see QueuedIcon for the width and tofu story.
	MainAgentIcon string = "\U000f007c"

	// JobIcon marks a background shell job's row in the background
	// tasks strip: nf-md-console. Private-use area, one cell wide by
	// nerd fonts; see QueuedIcon for the width and tofu story.
	JobIcon string = "\U000f018d"

	RadioOn  string = "◉"
	RadioOff string = "○"

	SubagentIcon string = "●"

	ScrollbarThumb string = "┃"
	ScrollbarTrack string = "│"

	LSPErrorIcon   string = "E"
	LSPWarningIcon string = "W"
	LSPInfoIcon    string = "I"
	LSPHintIcon    string = "H"
)

const (
	defaultMargin     = 2
	defaultListIndent = 2
)

type Styles struct {
	// Display is the glyph, animation and colour vocabulary every
	// surface built from these styles draws with. It is installed once
	// from options.tui through [Styles.SetDisplay]; its zero value is
	// the default display, so styles built by a test still draw the
	// Nerd Font vocabulary.
	Display Display

	// ANSI holds the 16 standard ANSI colors (0-7 normal, 8-15 bright)
	// used to remap legible colors onto raw terminal output, such as the
	// output of bang-mode shell commands. Terminal programs emit the
	// basic 16-color SGR codes (red, green, blue, …) and leave the actual
	// colors up to the terminal; without this palette they fall through
	// to the user's terminal defaults, which are often illegible on
	// Harness's background. Defining them here keeps output readable and
	// on-brand regardless of terminal configuration.
	ANSI [16]color.Color

	// SubagentPalette holds the eight distinct hues used to identify
	// subagents in the running panel, Library, and breadcrumbs, indexed by
	// [SubagentColorNames]. Themes set these from their own palette; see
	// [Styles.SubagentDot].
	SubagentPalette [8]color.Color

	// Header
	Header struct {
		Percentage lipgloss.Style // Style for context percentage
		WorkingDir lipgloss.Style // Style for current working directory
		Separator  lipgloss.Style // Style for separator dots (•)
		Wrapper    lipgloss.Style // Outer container for the entire header row
		GitBranch  lipgloss.Style // Style for the git branch glyph and name
		GitStatus  lipgloss.Style // Style for git working-tree counts
		GitRemote  lipgloss.Style // Style for git ahead/behind markers
		Goal       lipgloss.Style // Style for the active session goal marker
	}

	CompactDetails struct {
		Version lipgloss.Style
	}

	// Tool calls
	ToolCallSuccess lipgloss.Style

	// Text selection
	TextSelection lipgloss.Style

	// Markdown & Chroma
	Markdown      ansi.StyleConfig
	QuietMarkdown ansi.StyleConfig

	// Inputs
	TextInput textinput.Styles

	// Help
	Help help.Styles

	// Diff
	Diff diffview.Style

	// Editor
	Editor struct {
		Textarea textarea.Styles

		// Frame lines drawn above and below the editor content.
		Frame lipgloss.Style

		// Normal mode prompt (default "::: ").
		PromptNormalFocused lipgloss.Style
		PromptNormalBlurred lipgloss.Style

		// Bang mode prompt (" ! " icon + ":::" dots, Turtle color).
		PromptBangIconFocused lipgloss.Style
		PromptBangIconBlurred lipgloss.Style
		PromptBangDotsFocused lipgloss.Style
		PromptBangDotsBlurred lipgloss.Style

		// Question form glyph ("?") in the title row's gutter.
		PromptQuestionIconFocused lipgloss.Style
		PromptQuestionIconBlurred lipgloss.Style

		// Question form styling.
		QuestionTitle      lipgloss.Style // Question text.
		QuestionWarn       lipgloss.Style // Unanswered questions on the review step.
		QuestionSelected   lipgloss.Style // Active choice text (Dolly).
		QuestionUnselected lipgloss.Style // Inactive header text (Sash).
		QuestionBody       lipgloss.Style // Description/body text.
		QuestionNote       lipgloss.Style // Saved note text (dimmer than body).
		QuestionCursorBar  lipgloss.Style // Active cursor indicator bar.
		QuestionCheckOn    lipgloss.Style // Checked multi-choice indicator.
		QuestionCheckOff   lipgloss.Style // Unchecked multi-choice indicator.

		// Draft images: ImageChip colours a "[Image #1]" token in the
		// textarea (foreground and background only, applied to the cells
		// the textarea drew); the strip above the editor labels each image
		// with ImageLabel, ends it with the ImageRemove glyph, and shows
		// it as an ImageStripChip when the terminal cannot draw it.
		ImageChip      lipgloss.Style
		ImageLabel     lipgloss.Style
		ImageRemove    lipgloss.Style
		ImageStripChip lipgloss.Style
	}

	// Radio
	Radio struct {
		On            lipgloss.Style // Selected marker (filled glyph).
		Off           lipgloss.Style // Unselected marker (hollow glyph).
		Label         lipgloss.Style // Text next to an unselected radio button.
		LabelSelected lipgloss.Style // Text next to the selected radio button.
	}

	// Background
	Background color.Color

	// Logo
	Logo struct {
		TitleColorA  color.Color
		TitleColorB  color.Color
		VersionColor color.Color
		GradCanvas   lipgloss.Style // Blank canvas for gradient painting
	}

	// Working indicator gradient (spinners/shimmers on assistant "thinking",
	// tool-call pending, CLI generating, startup).
	WorkingGradFromColor color.Color
	WorkingGradToColor   color.Color
	WorkingLabelColor    color.Color // Label text color next to the indicator
	WorkingTimerColor    color.Color // Elapsed timer suffix color

	// Section Title
	Section struct {
		Title lipgloss.Style
		Line  lipgloss.Style
	}

	// LSP
	LSP struct {
		ErrorDiagnostic   lipgloss.Style
		WarningDiagnostic lipgloss.Style
		HintDiagnostic    lipgloss.Style
		InfoDiagnostic    lipgloss.Style
	}

	// Sidebar
	Sidebar struct {
		WorkingDir lipgloss.Style // Working directory path (home.Short)
	}

	// ModelInfo (model name, provider, reasoning, token/cost summary)
	ModelInfo struct {
		Icon             lipgloss.Style // Model icon (◇)
		Name             lipgloss.Style // Model name text
		Provider         lipgloss.Style // "via <provider>" text
		ProviderFallback lipgloss.Style // Provider on its own second line
		Reasoning        lipgloss.Style // Reasoning effort text
		TokenCount       lipgloss.Style // "(42K)" token count
		TokenPercentage  lipgloss.Style // "42%" percent of context window
		Cost             lipgloss.Style // "$0.42" cost readout
	}

	// Resource styles the LSP/MCP/skills sidebar lists: their heading,
	// each row's status icon, name, status text, and truncation hints.
	Resource struct {
		Heading         lipgloss.Style // Section header ("LSPs", "MCPs", "Skills")
		Name            lipgloss.Style // Resource name (e.g. "gopls")
		StatusText      lipgloss.Style // Row status description (e.g. "starting...")
		OfflineIcon     lipgloss.Style // Offline/unstarted/stopped status icon
		DisabledIcon    lipgloss.Style // Disabled status icon
		BusyIcon        lipgloss.Style // Busy/starting status icon
		ErrorIcon       lipgloss.Style // Error status icon
		OnlineIcon      lipgloss.Style // Online/ready status icon
		NeedsAuthIcon   lipgloss.Style // Needs authentication status icon
		AdditionalText  lipgloss.Style // "None" and "…and N more" text
		CapabilityCount lipgloss.Style // "N tools" / "N prompts" / "N resources"
		RowTitleBase    lipgloss.Style // Base style applied over row titles in common.Status
		RowDescBase     lipgloss.Style // Base style applied over row descriptions in common.Status
		DefaultTitleFg  color.Color    // Default title color when opt is zero
		DefaultDescFg   color.Color    // Default description color when opt is zero
	}

	// Files
	Files struct {
		Path           lipgloss.Style
		Additions      lipgloss.Style
		Deletions      lipgloss.Style
		SectionTitle   lipgloss.Style // "Modified Files" heading
		EmptyMessage   lipgloss.Style // "None" placeholder when no files
		TruncationHint lipgloss.Style // "…and N more" message
	}

	// Chat
	// Messages - chat message item styles
	Messages struct {
		UserBlurred      lipgloss.Style
		UserFocused      lipgloss.Style
		AssistantBlurred lipgloss.Style
		AssistantFocused lipgloss.Style
		AssistantHovered lipgloss.Style
		// UserHovered marks a user message whose images a click opens.
		UserHovered  lipgloss.Style
		NoContent    lipgloss.Style
		ErrorTag     lipgloss.Style
		ErrorTitle   lipgloss.Style
		ErrorDetails lipgloss.Style
		// AttachmentTag renders a non-text attachment's transcript tag
		// ([Image #1]); PasteRule the rule inside a truncated text
		// attachment.
		AttachmentTag   lipgloss.Style
		PasteRule       lipgloss.Style
		ToolCallFocused lipgloss.Style
		ToolCallHovered lipgloss.Style
		ToolCallCompact lipgloss.Style
		ToolCallBlurred lipgloss.Style

		// Shell (bang mode) item styles.
		ShellBarFocused    lipgloss.Style // Left vertical bar when focused.
		ShellBarBlurred    lipgloss.Style // Left vertical bar when blurred.
		ShellPrompt        lipgloss.Style // "$" prompt symbol (focused).
		ShellPromptBlurred lipgloss.Style // "$" prompt symbol (blurred).
		ShellCommand       lipgloss.Style // Command text (syntax-highlighted).
		ShellOutput        lipgloss.Style // Plain output text.
		ShellExitCode      lipgloss.Style // Non-zero exit code indicator.
		ShellTruncation    lipgloss.Style // "N more lines" hint.
		SectionHeader      lipgloss.Style

		// Thinking section styles
		ThinkingBox            lipgloss.Style // Background for thinking content
		ThinkingTruncationHint lipgloss.Style // "… (N lines hidden)" hint
		ThinkingFooterTitle    lipgloss.Style // "Thought for" text
		ThinkingFooterDuration lipgloss.Style // Duration value
		AssistantInfoIcon      lipgloss.Style
		AssistantInfoModel     lipgloss.Style
		AssistantInfoProvider  lipgloss.Style
		AssistantInfoDuration  lipgloss.Style
		AssistantCanceled      lipgloss.Style // Italic "Canceled" footer
	}

	// Tool - styles for tool call rendering
	Tool struct {
		IconSuccess lipgloss.Style

		// Tool name styles, colored by call status. Ordinary states
		// (running, done) share the understated grey so tool calls recede
		// behind the chat messages; only failure states keep a color.
		NamePending   lipgloss.Style // Running or awaiting permission (grey)
		NameNormal    lipgloss.Style // Done/success, top-level tool name (grey)
		NameNested    lipgloss.Style // Done/success, nested child tool name (grey)
		NameError     lipgloss.Style // Failed (red)
		NamePartial   lipgloss.Style // Group run with some failures (yellow)
		NameCancelled lipgloss.Style // Canceled (muted)

		// Selected variants of the ordinary name styles: the entry the
		// cursor is on, or a call expanded to its full view, says its
		// status in color again. Failure states keep the styles above.
		NamePendingSelected lipgloss.Style // Running or awaiting permission (green)
		NameNormalSelected  lipgloss.Style // Done/success, top-level tool name (blue)
		NameNestedSelected  lipgloss.Style // Done/success, nested child tool name (blue)

		// Parameter list styles
		ParamMain lipgloss.Style

		// Diff stat styles: the "+A -R" change counts a one-liner
		// shows for a call that changed a file.
		DiffAdded   lipgloss.Style
		DiffRemoved lipgloss.Style

		// Content rendering styles
		ContentLine           lipgloss.Style // Individual content line with background and width
		ContentTruncation     lipgloss.Style // Truncation message "… (N lines)"
		ContentCodeLine       lipgloss.Style // Code line with background and width
		ContentCodeTruncation lipgloss.Style // Code truncation message with bgBase
		ContentCodeBg         color.Color    // Background color for syntax highlighting
		Body                  lipgloss.Style // Body content padding (PaddingLeft(2))

		ContentLineNumber lipgloss.Style // Line numbers in code

		// State message styles
		StateWaiting   lipgloss.Style // "Waiting for tool response..."
		StateCancelled lipgloss.Style // "Canceled."

		// Error styles
		ErrorTag     lipgloss.Style // ERROR tag
		ErrorMessage lipgloss.Style // Error message text

		// Warning styles (used for permission denied)
		WarnTag     lipgloss.Style // WARN tag
		WarnMessage lipgloss.Style // Warning message text

		// Diff styles
		DiffTruncation lipgloss.Style // Diff truncation message with padding

		// Multi-edit note styles
		NoteTag     lipgloss.Style // NOTE tag (yellow background)
		NoteMessage lipgloss.Style // Note message text

		TodoCompletedIcon lipgloss.Style // Completed marker (question forms)
		TodoStatusNote    lipgloss.Style // " · completed N" / " · starting task" trailing note

		// MCP tools
		MCPName     lipgloss.Style // The mcp name
		MCPToolName lipgloss.Style // The mcp tool name
		MCPArrow    lipgloss.Style // The mcp arrow icon

		// Images and external resources
		ResourceLoadedText      lipgloss.Style
		ResourceLoadedIndicator lipgloss.Style
		ResourceName            lipgloss.Style
		ResourceSize            lipgloss.Style
		MediaType               lipgloss.Style

		// Hooks
		HookLabel        lipgloss.Style // "Hook" label
		HookName         lipgloss.Style // Hook command name
		HookMatcher      lipgloss.Style // Matcher regex pattern
		HookArrow        lipgloss.Style // Arrow indicator
		HookOK           lipgloss.Style // "OK" status
		HookDenied       lipgloss.Style // "Denied" status
		HookDeniedLabel  lipgloss.Style // "Hook" label when denied
		HookDeniedReason lipgloss.Style // Denied reason text
		HookRewrote      lipgloss.Style // "Rewrote Input" indicator

		// Subagents
		AgentIcon lipgloss.Style // Strip row icon, accent-colored so agent rows pop

		ResultItemName lipgloss.Style // Item name (left column in result lists)
	}

	// Dialog styles
	Dialog struct {
		Title              lipgloss.Style
		TitleGradFromColor color.Color // Default dialog title ╱╱╱ gradient start
		TitleGradToColor   color.Color // Default dialog title ╱╱╱ gradient end
		// View is the main content area style.
		View lipgloss.Style
		// ViewBottom is the bottom-anchored variant of View: a top border
		// only, no side or bottom borders, so a full-width panel's last
		// content row sits on the bottommost screen line.
		ViewBottom    lipgloss.Style
		SecondaryText lipgloss.Style
		// Rule is the horizontal separator drawn between the input row
		// and the dialog content.
		Rule lipgloss.Style

		NormalItem   lipgloss.Style
		SelectedItem lipgloss.Style
		InputPrompt  lipgloss.Style
		// InputBottom is the input row style for the bottom-anchored panel:
		// like InputPrompt but without the bottom margin, so the input is
		// the panel's last line.
		InputBottom lipgloss.Style

		List lipgloss.Style

		// Spinner is the loading spinner every dialog shows. The APIKey
		// and OAuth fields below alias it until their call sites move
		// here; style them from it, never independently.
		Spinner lipgloss.Style

		// Pre-rendered scrollbar glyphs for scrollable content.
		ScrollbarThumb string
		ScrollbarTrack string

		// Arguments
		Arguments struct {
			Content                  lipgloss.Style
			Description              lipgloss.Style
			InputLabelBlurred        lipgloss.Style
			InputLabelFocused        lipgloss.Style
			InputRequiredMarkBlurred lipgloss.Style
			InputRequiredMarkFocused lipgloss.Style
		}

		// ListItem styles the info-text rendered alongside list items (commands,
		// models, reasoning options). Sessions have their own overrides below.
		ListItem struct {
			InfoBlurred lipgloss.Style
			InfoFocused lipgloss.Style
		}

		APIKey struct {
			// Spinner aliases Dialog.Spinner; kept for its call site
			// until it reads the shared token.
			Spinner lipgloss.Style
		}

		OAuth struct {
			// Spinner aliases Dialog.Spinner; kept for its call sites
			// until they read the shared token.
			Spinner      lipgloss.Style
			Instructions lipgloss.Style // Emphasized instruction text
			UserCode     lipgloss.Style // Prominent user code display
			Success      lipgloss.Style // Positive status text (e.g. "Authentication successful!")
			Link         lipgloss.Style // Underlined verification URL
			Enter        lipgloss.Style // "enter" keyword highlight in instructions
			ErrorText    lipgloss.Style // Error message when authentication fails
			StatusText   lipgloss.Style // Narrative status text ("Initializing...", "Verifying...", etc.)
			UserCodeBg   color.Color    // Background color of the centered user-code box
		}

		Sessions struct {
			// styles for when we are in delete mode
			DeletingView                   lipgloss.Style
			DeletingItemFocused            lipgloss.Style
			DeletingItemBlurred            lipgloss.Style
			DeletingTitle                  lipgloss.Style
			DeletingMessage                lipgloss.Style
			DeletingTitleGradientFromColor color.Color
			DeletingTitleGradientToColor   color.Color

			// styles for when we are in update mode
			RenamingView                   lipgloss.Style
			RenamingingItemFocused         lipgloss.Style
			RenamingItemBlurred            lipgloss.Style
			RenamingingTitle               lipgloss.Style
			RenamingingMessage             lipgloss.Style
			RenamingTitleGradientFromColor color.Color
			RenamingTitleGradientToColor   color.Color
			RenamingPlaceholder            lipgloss.Style
		}
	}

	// Status bar and help
	Status struct {
		Help lipgloss.Style

		ErrorIndicator   lipgloss.Style
		WarnIndicator    lipgloss.Style
		InfoIndicator    lipgloss.Style
		UpdateIndicator  lipgloss.Style
		SuccessIndicator lipgloss.Style

		ErrorMessage   lipgloss.Style
		WarnMessage    lipgloss.Style
		InfoMessage    lipgloss.Style
		UpdateMessage  lipgloss.Style
		SuccessMessage lipgloss.Style
	}
}

// ChromaTheme converts the current markdown chroma styles to a chroma
// StyleEntries map.
func (s *Styles) ChromaTheme() chroma.StyleEntries {
	return CodeBlockChromaEntries(s.Markdown.CodeBlock)
}

// CodeBlockChromaEntries converts a markdown code block style to the
// chroma entries its code is highlighted with. A style without chroma
// rules highlights nothing: every token takes the block's own text
// style, which is how such a block rendered before it had a lexer.
func CodeBlockChromaEntries(rules ansi.StyleCodeBlock) chroma.StyleEntries {
	if rules.Chroma == nil {
		return chroma.StyleEntries{chroma.Text: chromaStyle(rules.StylePrimitive)}
	}
	return chroma.StyleEntries{
		chroma.Text:                chromaStyle(rules.Chroma.Text),
		chroma.Error:               chromaStyle(rules.Chroma.Error),
		chroma.Comment:             chromaStyle(rules.Chroma.Comment),
		chroma.CommentPreproc:      chromaStyle(rules.Chroma.CommentPreproc),
		chroma.Keyword:             chromaStyle(rules.Chroma.Keyword),
		chroma.KeywordReserved:     chromaStyle(rules.Chroma.KeywordReserved),
		chroma.KeywordNamespace:    chromaStyle(rules.Chroma.KeywordNamespace),
		chroma.KeywordType:         chromaStyle(rules.Chroma.KeywordType),
		chroma.Operator:            chromaStyle(rules.Chroma.Operator),
		chroma.Punctuation:         chromaStyle(rules.Chroma.Punctuation),
		chroma.Name:                chromaStyle(rules.Chroma.Name),
		chroma.NameBuiltin:         chromaStyle(rules.Chroma.NameBuiltin),
		chroma.NameTag:             chromaStyle(rules.Chroma.NameTag),
		chroma.NameAttribute:       chromaStyle(rules.Chroma.NameAttribute),
		chroma.NameClass:           chromaStyle(rules.Chroma.NameClass),
		chroma.NameConstant:        chromaStyle(rules.Chroma.NameConstant),
		chroma.NameDecorator:       chromaStyle(rules.Chroma.NameDecorator),
		chroma.NameException:       chromaStyle(rules.Chroma.NameException),
		chroma.NameFunction:        chromaStyle(rules.Chroma.NameFunction),
		chroma.NameOther:           chromaStyle(rules.Chroma.NameOther),
		chroma.Literal:             chromaStyle(rules.Chroma.Literal),
		chroma.LiteralNumber:       chromaStyle(rules.Chroma.LiteralNumber),
		chroma.LiteralDate:         chromaStyle(rules.Chroma.LiteralDate),
		chroma.LiteralString:       chromaStyle(rules.Chroma.LiteralString),
		chroma.LiteralStringEscape: chromaStyle(rules.Chroma.LiteralStringEscape),
		chroma.GenericDeleted:      chromaStyle(rules.Chroma.GenericDeleted),
		chroma.GenericEmph:         chromaStyle(rules.Chroma.GenericEmph),
		chroma.GenericInserted:     chromaStyle(rules.Chroma.GenericInserted),
		chroma.GenericStrong:       chromaStyle(rules.Chroma.GenericStrong),
		chroma.GenericSubheading:   chromaStyle(rules.Chroma.GenericSubheading),
		chroma.Background:          chromaStyle(rules.Chroma.Background),
	}
}

// SubagentColorNames are the palette color names accepted in a subagent's
// `color:` frontmatter, in [Styles.SubagentPalette] order.
var SubagentColorNames = [8]string{"red", "orange", "yellow", "green", "cyan", "blue", "purple", "pink"}

// SubagentDot returns a colored "●" marker for the named subagent palette
// color; see [SubagentColorNames]. Unrecognized names return an unstyled dot.
func (s *Styles) SubagentDot(name string) string {
	idx := slices.Index(SubagentColorNames[:], name)
	if idx < 0 {
		return s.Display.Marks().Subagent
	}
	return lipgloss.NewStyle().Foreground(s.SubagentPalette[idx]).SetString(s.Display.Marks().Subagent).String()
}

// SetDisplay installs the display vocabulary: the glyphs styles carry
// themselves - a status dot, a radio, a tool's success mark, an arrow -
// are re-bound from it, so a terminal that cannot draw the theme's marks
// draws the fallback from the same value. Glyphs a renderer draws inline
// are read from [Styles.Display] by those renderers; setting it is the
// one place the display reaches a surface.
func (s *Styles) SetDisplay(d Display) {
	s.Display = d
	m := d.Marks()
	s.ToolCallSuccess = s.ToolCallSuccess.SetString(m.Success)
	s.Tool.IconSuccess = s.Tool.IconSuccess.SetString(m.Success)
	s.Tool.MCPArrow = s.Tool.MCPArrow.SetString(m.ArrowRight)
	s.Radio.On = s.Radio.On.SetString(m.RadioOn)
	s.Radio.Off = s.Radio.Off.SetString(m.RadioOff)
	s.Editor.QuestionCheckOn = s.Editor.QuestionCheckOn.SetString(m.RadioOn)
	s.Editor.QuestionCheckOff = s.Editor.QuestionCheckOff.SetString(m.RadioOff)
	s.Resource.OfflineIcon = s.Resource.OfflineIcon.SetString(m.Dot)
	s.Resource.BusyIcon = s.Resource.BusyIcon.SetString(m.Dot)
	s.Resource.ErrorIcon = s.Resource.ErrorIcon.SetString(m.Dot)
	s.Resource.OnlineIcon = s.Resource.OnlineIcon.SetString(m.Dot)
	s.Resource.NeedsAuthIcon = s.Resource.NeedsAuthIcon.SetString(m.Dot)
	s.Resource.DisabledIcon = s.Resource.DisabledIcon.SetString(m.Dot)

	// The row bars are borders, so they carry their glyph in a border
	// side rather than a string; a focused row stays the heavier bar.
	focused := lipgloss.Border{Left: m.RowBar}
	quiet := lipgloss.Border{Left: m.RowBarQuiet}
	s.Messages.UserFocused = s.Messages.UserFocused.BorderStyle(focused)
	s.Messages.UserBlurred = s.Messages.UserBlurred.BorderStyle(quiet)
	s.Messages.AssistantFocused = s.Messages.AssistantFocused.BorderStyle(focused)
	s.Messages.AssistantHovered = s.Messages.AssistantHovered.BorderStyle(quiet)
	s.Messages.UserHovered = s.Messages.UserHovered.BorderStyle(quiet)
	s.Messages.ToolCallFocused = s.Messages.ToolCallFocused.BorderStyle(focused)
	s.Messages.ToolCallHovered = s.Messages.ToolCallHovered.BorderStyle(quiet)
}

// hex returns a pointer to the "#rrggbb" representation of c. It's used to
// satisfy glamour's string-pointer API when configuring markdown colors
// from the theme palette.
func hex(c color.Color) *string {
	r, g, b, _ := c.RGBA()
	s := fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
	return &s
}

func chromaStyle(style ansi.StylePrimitive) string {
	var s strings.Builder

	if style.Color != nil {
		s.WriteString(*style.Color)
	}
	if style.BackgroundColor != nil {
		if s.Len() > 0 {
			s.WriteString(" ")
		}
		s.WriteString("bg:")
		s.WriteString(*style.BackgroundColor)
	}
	if style.Italic != nil && *style.Italic {
		if s.Len() > 0 {
			s.WriteString(" ")
		}
		s.WriteString("italic")
	}
	if style.Bold != nil && *style.Bold {
		if s.Len() > 0 {
			s.WriteString(" ")
		}
		s.WriteString("bold")
	}
	if style.Underline != nil && *style.Underline {
		if s.Len() > 0 {
			s.WriteString(" ")
		}
		s.WriteString("underline")
	}

	return s.String()
}
