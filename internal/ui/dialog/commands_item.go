package dialog

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// CommandItem wraps a uicmd.Command to implement the ListItem interface.
type CommandItem struct {
	*list.Versioned
	id    string
	title string
	// filterTitle is the searchable form of the title when it differs
	// from it, e.g. a skill's name with its source prefix stripped. It
	// must be a suffix of the title: match indexes are shifted into the
	// title for highlighting.
	filterTitle string
	// shortcut is the binding that selects the command straight from the
	// palette; its help key is the row's hint.
	shortcut    key.Binding
	description string
	action      Action
	aliases     []string
	t           *styles.Styles
	m           fuzzy.Match
	cache       map[int]string
	focused     bool
	hideInfo    bool
	// slashNames are the names the command is invoked by from the editor
	// ("/compact"), the preferred one first.
	slashNames []string
	tag        string
}

var (
	_ ListItem   = &CommandItem{Versioned: list.NewVersioned()}
	_ PickerItem = &CommandItem{Versioned: list.NewVersioned()}
)

// NewCommandItem creates a new CommandItem.
func NewCommandItem(t *styles.Styles, id, title string, action Action) *CommandItem {
	return &CommandItem{
		Versioned: list.NewVersioned(),
		id:        id,
		t:         t,
		title:     title,
		action:    action,
	}
}

// WithShortcut returns the CommandItem selected by every key of the
// binding, hinted with the binding's help key.
func (c *CommandItem) WithShortcut(b key.Binding) *CommandItem {
	c.shortcut = b
	c.cache = nil
	if c.Versioned != nil {
		c.Bump()
	}
	return c
}

// Finished implements list.Item. Command items are render-stable
// outside of explicit SetFocused / SetMatch.
func (c *CommandItem) Finished() bool {
	return true
}

// WithAliases returns the CommandItem with the given aliases for filtering.
func (c *CommandItem) WithAliases(aliases ...string) *CommandItem {
	c.aliases = aliases
	return c
}

// WithDescription returns the CommandItem with a description displayed below
// the title.
func (c *CommandItem) WithDescription(desc string) *CommandItem {
	c.description = desc
	return c
}

// WithFilterTitle sets the text fuzzy matching sees as the item's
// name. It must be a suffix of the title: matches are highlighted on
// the title by shifting the indexes past the hidden prefix.
func (c *CommandItem) WithFilterTitle(filterTitle string) *CommandItem {
	c.filterTitle = filterTitle
	return c
}

func (c *CommandItem) WithTag(tag string) *CommandItem {
	c.tag = tag
	return c
}

// Filter implements ListItem.
func (c *CommandItem) Filter() string {
	primary, rest := c.FilterFields()
	switch {
	case rest == "":
		return primary
	case primary == "":
		return rest
	default:
		return primary + " " + rest
	}
}

// FilterFields implements list.TieredFilterItem: the title, aliases and
// slash names are the name tier; the description only matches, it never
// outranks a name match.
func (c *CommandItem) FilterFields() (primary, rest string) {
	return strings.Join(c.searchNames(), " "), c.description
}

func (c *CommandItem) searchNames() []string {
	name := c.title
	if c.filterTitle != "" {
		name = c.filterTitle
	}
	names := []string{name}
	for _, n := range slices.Concat(c.aliases, c.SlashNames()) {
		if c.filterTitle != "" && n == c.title {
			continue
		}
		if !slices.ContainsFunc(names, func(m string) bool { return strings.EqualFold(m, n) }) {
			names = append(names, n)
		}
	}
	return names
}

// ID implements ListItem.
func (c *CommandItem) ID() string {
	return c.id
}

// Title returns the item's display title, so dialogs that map a
// selection back to a name resolve it through the selected item
// rather than a positional index (which filtering reorders).
func (c *CommandItem) Title() string {
	return c.title
}

// Value implements PickerItem; the payload the palette resolves a
// selection to is the command's action.
func (c *CommandItem) Value() any { return c.action }

// Label implements PickerItem; the title is the row's main text.
func (c *CommandItem) Label() string { return c.title }

// RightLabel implements PickerItem; the info text is the row's
// right-aligned info column.
func (c *CommandItem) RightLabel() string { return c.InfoText() }

// SetFocused implements ListItem.
func (c *CommandItem) SetFocused(focused bool) {
	if c.focused == focused {
		return
	}
	c.cache = nil
	c.focused = focused
	if c.Versioned != nil {
		c.Bump()
	}
}

// SetMatch implements ListItem.
func (c *CommandItem) SetMatch(m fuzzy.Match) {
	if sameFuzzyMatch(c.m, m) {
		return
	}
	c.cache = nil
	c.m = m
	if c.Versioned != nil {
		c.Bump()
	}
}

// Action returns the action associated with the command item.
func (c *CommandItem) Action() Action {
	return c.action
}

// Shortcut returns the binding that selects the command from the palette.
func (c *CommandItem) Shortcut() key.Binding {
	return c.shortcut
}

// InfoText implements infoColumnItem; the tag and the command shortcut
// are its info.
func (c *CommandItem) InfoText() string {
	parts := make([]string, 0, 2)
	for _, part := range []string{c.tag, c.shortcut.Help().Key} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " "+c.t.Display.Marks().Separator+" ")
}

// SetHideInfo controls whether the shortcut hint column is shown. The
// dialog hides it uniformly when it would crowd the command names.
func (c *CommandItem) SetHideInfo(v bool) {
	if c.hideInfo == v {
		return
	}
	c.cache = nil
	c.hideInfo = v
	if c.Versioned != nil {
		c.Bump()
	}
}

// Render implements ListItem.
func (c *CommandItem) Render(width int) string {
	styles := pickerItemStyles(c.t)
	shortcut := c.InfoText()
	if c.hideInfo {
		shortcut = ""
	}
	match := c.matchForTitle()
	rendered := renderItem(styles, c.title, shortcut, c.focused, width, c.cache, &match)
	if c.description != "" {
		descStyle := c.t.Dialog.SecondaryText
		if c.focused {
			descStyle = c.t.Dialog.SelectedItem
		}
		contentWidth := max(0, width-descStyle.GetHorizontalFrameSize())
		description := ansi.Truncate(strings.TrimSpace(c.description), contentWidth, c.t.Display.Marks().Truncation)
		descVisWidth := lipgloss.Width(description)
		gap := strings.Repeat(" ", max(0, contentWidth-descVisWidth))
		if description == "" {
			description = " "
		}
		rendered = lipgloss.JoinVertical(lipgloss.Left, rendered, descStyle.Render(description+gap))
	}
	return rendered
}

// matchForTitle returns the item's match with its indexes shifted into
// the title, for items whose filter text is a suffix of it. The fuzzy
// indexes are offsets into the filter text, but the highlighter maps
// them onto the rendered title.
func (c *CommandItem) matchForTitle() fuzzy.Match {
	if c.filterTitle == "" || len(c.m.MatchedIndexes) == 0 {
		return c.m
	}
	offset := len(c.title) - len(c.filterTitle)
	indexes := make([]int, len(c.m.MatchedIndexes))
	for i, idx := range c.m.MatchedIndexes {
		indexes[i] = idx + offset
	}
	m := c.m
	m.MatchedIndexes = indexes
	return m
}

// WithSlashNames sets the names the command is invoked by from the
// editor, the preferred one first.
func (c *CommandItem) WithSlashNames(names ...string) *CommandItem {
	c.slashNames = names
	return c
}

// SlashNames returns the names the command is invoked by from the
// editor, the preferred one first: the ones it was given, or for a
// built-in the ones its ID and aliases spell.
func (c *CommandItem) SlashNames() []string {
	if len(c.slashNames) > 0 {
		return c.slashNames
	}
	return builtinSlashNames(c.id, c.aliases)
}

// SlashName returns the preferred name the command is invoked by.
func (c *CommandItem) SlashName() string {
	return c.SlashNames()[0]
}

// ArgumentHint returns the usage hint shown after the command's name,
// read from its action's ArgSpec; empty for a command that asks for
// nothing.
func (c *CommandItem) ArgumentHint() string {
	spec, _ := argSpecOf(c.action)
	return spec.HintText()
}

// SelectAction is what picking the command yields: a command that asks
// for arguments is put in the editor to be finished there, anything
// else, including a command whose arguments are all optional, runs.
func (c *CommandItem) SelectAction() Action {
	if a, ok := c.action.(ArgAction); ok && a.ArgSpec().AsksForArgs() {
		return ActionInsertInvocation{Name: c.SlashName(), Action: a}
	}
	return ActionInvoke{Action: c.action, Name: c.SlashName()}
}

// Description returns the text shown under the command.
func (c *CommandItem) Description() string { return c.description }
