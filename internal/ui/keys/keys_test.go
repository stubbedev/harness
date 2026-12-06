package keys

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"

	"github.com/stretchr/testify/require"
)

// TestDefaultKeyMap_BackgroundTasksBinding verifies the strip binding:
// ctrl+b must not collide with readline keys in the editor.
func TestDefaultKeyMap_BackgroundTasksBinding(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()

	require.True(t, km.Chat.BackgroundTasks.Enabled(), "BackgroundTasks binding should be enabled")
	require.Contains(t, km.Chat.BackgroundTasks.Keys(), "ctrl+b")
}

// TestPageDownDoesNotClaimSpace pins the split meaning of space: it
// expands the focused transcript item, so page-down must not advertise a
// key it can never receive.
func TestPageDownDoesNotClaimSpace(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	require.NotContains(t, km.Chat.PageDown.Keys(), " ")
	require.Contains(t, km.Chat.Expand.Keys(), "space")
}

// TestEscWordingIsCanonical pins the esc wording to one word per meaning:
// a surface either closes, goes back or cancels, and no binding invents a
// fourth spelling ("exit") for one of those. The three shared words come
// from the keys package's own constants, so dialog help can render them
// rather than repeating the string.
func TestEscWordingIsCanonical(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	canonical := map[string]bool{
		escClose:  true,
		escBack:   true,
		escCancel: true,
		// Distinct actions that also read esc, worded once each.
		"clear selection":     true,
		"leave history":       true,
		"press twice to stop": true,
	}
	for _, b := range allBindings(km) {
		if !slices.Contains(b.Keys(), "esc") {
			continue
		}
		require.True(t, canonical[b.Help().Desc],
			"esc binding described %q has no canonical esc wording", b.Help().Desc)
	}
}

// TestHelpGroupsCoverEveryBinding pins the help-group invariant: every
// rebindable action has a place in exactly one help group, so no key is
// routed without ever being hinted, and none is listed twice.
func TestHelpGroupsCoverEveryBinding(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	actions := km.keybindActions()

	seen := make(map[string]string, len(actions))
	for _, group := range km.HelpGroups() {
		require.NotEmpty(t, group.Title, "a help group has no title")
		for _, action := range group.Actions {
			if other, dup := seen[action]; dup {
				t.Errorf("action %q is in both %q and %q", action, other, group.Title)
			}
			require.Contains(t, actions, action, "help group %q names unknown action %q", group.Title, action)
			seen[action] = group.Title
		}
	}

	for _, action := range slices.Sorted(maps.Keys(actions)) {
		if _, ok := seen[action]; !ok {
			t.Errorf("action %q has no help group, so it is bound but never hinted", action)
		}
	}
}

// allBindings returns every binding in the keymap, in field order.
func allBindings(km KeyMap) []key.Binding {
	var out []key.Binding
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		typ := v.Type()
		for i := range typ.NumField() {
			field := v.Field(i)
			switch {
			case field.Type() == reflect.TypeFor[key.Binding]():
				out = append(out, field.Interface().(key.Binding))
			case field.Kind() == reflect.Struct:
				walk(field)
			}
		}
	}
	walk(reflect.ValueOf(km))
	return out
}

func TestKeyMapApplyKeybinds(t *testing.T) {
	t.Parallel()

	t.Run("rebinds listed actions and merges over the defaults", func(t *testing.T) {
		t.Parallel()

		km := DefaultKeyMap()
		km.ApplyKeybinds(map[string][]string{
			"quit":           {"ctrl+q"},
			"editor.newline": {"shift+enter", "ctrl+j"},
		})

		require.Equal(t, []string{"ctrl+q"}, km.Quit.Keys())
		require.Equal(t, []string{"shift+enter", "ctrl+j"}, km.Editor.Newline.Keys())

		// Unlisted actions keep their defaults.
		def := DefaultKeyMap()
		require.Equal(t, def.Editor.SendMessage.Keys(), km.Editor.SendMessage.Keys())
		require.Equal(t, def.Chat.Copy.Keys(), km.Chat.Copy.Keys())
	})

	t.Run("keeps the help description and follows the new keys", func(t *testing.T) {
		t.Parallel()

		km := DefaultKeyMap()
		km.ApplyKeybinds(map[string][]string{
			"quit": {"ctrl+q", "ctrl+Q"},
		})

		help := km.Quit.Help()
		require.Equal(t, "quit", help.Desc)
		require.Equal(t, "ctrl+q/ctrl+Q", help.Key)
	})

	t.Run("keeps every binding annotated through a rebind", func(t *testing.T) {
		t.Parallel()

		km := DefaultKeyMap()
		km.ApplyKeybinds(map[string][]string{
			"chat.end_follow": {"alt+end"},
		})

		require.Equal(t, []string{"alt+end"}, km.Chat.EndFollow.Keys())
		help := km.Chat.EndFollow.Help()
		require.Equal(t, "end follow", help.Desc)
		require.Equal(t, "alt+end", help.Key)
	})

	t.Run("warns and ignores unknown actions and empty key lists", func(t *testing.T) {
		t.Parallel()

		km := DefaultKeyMap()
		km.ApplyKeybinds(map[string][]string{
			"editor.does_not_exist": {"ctrl+q"},
			"quit":                  {},
		})

		require.Equal(t, DefaultKeyMap().Quit.Keys(), km.Quit.Keys())
	})

	t.Run("covers every action with a non-empty default", func(t *testing.T) {
		t.Parallel()

		// Every bindable action must point at a real binding, and a
		// rebind through the table must change it.
		km := DefaultKeyMap()
		for action, binding := range km.keybindActions() {
			require.NotEmpty(t, binding.Keys(), "action %s has an empty default binding", action)

			*binding = rebind(*binding, []string{"f13"})
			require.Equal(t, []string{"f13"}, binding.Keys(), "action %s did not rebind", action)
		}
	})
}

// TestDefaultKeyMap_HasNoUnannotatedBindings pins the help invariant: every
// rebindable action carries both a key label and a description, so a hint can
// be rendered for any action without a fallback, and a rebind can never
// produce a help-less binding.
func TestDefaultKeyMap_HasNoUnannotatedBindings(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	for action, binding := range km.keybindActions() {
		help := binding.Help()
		require.NotEmpty(t, help.Key, "action %s has no help key label", action)
		require.NotEmpty(t, help.Desc, "action %s has no help description", action)
	}
}

// TestDefaultKeyMap_HasNoAltBindings pins the portability rule: Alt
// chords are unreliable across terminal setups, so the defaults never
// use them. Users can still bind them via options.tui.keybinds.
func TestDefaultKeyMap_HasNoAltBindings(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	var walk func(v reflect.Value, path string)
	walk = func(v reflect.Value, path string) {
		typ := v.Type()
		for i := range typ.NumField() {
			field := v.Field(i)
			full := typ.Field(i).Name
			if path != "" {
				full = path + "." + full
			}
			switch {
			case field.Type() == reflect.TypeFor[key.Binding]():
				for _, k := range field.Interface().(key.Binding).Keys() {
					require.False(t, strings.HasPrefix(k, "alt+"),
						"KeyMap.%s defaults to %q; Alt chords are not portable", full, k)
				}
			case field.Kind() == reflect.Struct:
				walk(field, full)
			}
		}
	}
	walk(reflect.ValueOf(&km).Elem(), "")
}

// bindingFields walks the keymap and returns every key.Binding field it
// holds, by address, named for the path that reaches it.
func bindingFields(t *testing.T, km *KeyMap) map[uintptr]string {
	t.Helper()

	found := make(map[uintptr]string)
	var walk func(v reflect.Value, path string)
	walk = func(v reflect.Value, path string) {
		typ := v.Type()
		for i := range typ.NumField() {
			field := v.Field(i)
			name := typ.Field(i).Name
			full := name
			if path != "" {
				full = path + "." + name
			}
			switch {
			case field.Type() == reflect.TypeFor[key.Binding]():
				found[field.Addr().Pointer()] = full
			case field.Kind() == reflect.Struct:
				walk(field, full)
			}
		}
	}
	walk(reflect.ValueOf(km).Elem(), "")
	return found
}

// TestEveryBindingHasAnActionName pins the chokepoint: a binding added to
// the keymap must also be named in keybindActions, or it silently becomes
// the one key in the TUI a user cannot rebind.
func TestEveryBindingHasAnActionName(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	fields := bindingFields(t, &km)

	named := make(map[uintptr]string, len(fields))
	for action, binding := range km.keybindActions() {
		addr := reflect.ValueOf(binding).Pointer()
		if other, dup := named[addr]; dup {
			t.Errorf("actions %q and %q both rebind the same binding", other, action)
		}
		named[addr] = action
	}

	for addr, path := range fields {
		if _, ok := named[addr]; !ok {
			t.Errorf("KeyMap.%s has no name in keybindActions, so options.tui.keybinds cannot rebind it", path)
		}
	}
	require.Len(t, named, len(fields), "every action name must point at a binding in the keymap")
}

// TestActionNamesMatchTheRegistry pins that the names published to the
// config schema are exactly the ones overrides are applied against.
func TestActionNamesMatchTheRegistry(t *testing.T) {
	t.Parallel()

	km := DefaultKeyMap()
	require.Equal(t, slices.Sorted(maps.Keys(km.keybindActions())), ActionNames())
}

// TestInstallIsWhatActiveServes pins the second chokepoint: components
// that cannot reach the config read their keys from Active, so Install has
// to be what they see.
func TestInstallIsWhatActiveServes(t *testing.T) {
	// Not parallel: this installs the process keymap.
	t.Cleanup(func() { active.Store(nil) })

	require.Equal(t, DefaultKeyMap().Dialog.Select.Keys(), Active().Dialog.Select.Keys())

	Install(map[string][]string{"dialog.select": {"ctrl+space"}})
	require.Equal(t, []string{"ctrl+space"}, Active().Dialog.Select.Keys())
}

// TestWithout pins how a binding sheds the keys another surface consumes:
// the surviving keys still fire, and the label survives only while it
// names one of them.
func TestWithout(t *testing.T) {
	t.Parallel()

	b := key.NewBinding(key.WithKeys("ctrl+m", "ctrl+l"), key.WithHelp("ctrl+l", "models"))
	nav := key.NewBinding(key.WithKeys("down", "ctrl+n"), key.WithHelp("↓", "next"))

	t.Run("keeps every key and the label when nothing collides", func(t *testing.T) {
		t.Parallel()

		got := Without(b, nav)
		require.Equal(t, []string{"ctrl+m", "ctrl+l"}, got.Keys())
		require.Equal(t, b.Help(), got.Help())
	})

	t.Run("keeps the label while its key survives", func(t *testing.T) {
		t.Parallel()

		got := Without(b, key.NewBinding(key.WithKeys("ctrl+m")))
		require.Equal(t, []string{"ctrl+l"}, got.Keys())
		require.Equal(t, "ctrl+l", got.Help().Key)
		require.Equal(t, "models", got.Help().Desc)
	})

	t.Run("drops the label when its key is consumed", func(t *testing.T) {
		t.Parallel()

		got := Without(b, key.NewBinding(key.WithKeys("ctrl+l")))
		require.Equal(t, []string{"ctrl+m"}, got.Keys())
		require.Empty(t, got.Help().Key)
	})

	t.Run("fires on nothing when every key is consumed", func(t *testing.T) {
		t.Parallel()

		got := Without(DefaultKeyMap().Chat.NewSession, nav)
		require.Empty(t, got.Keys())
		require.Empty(t, got.Help().Key)
	})
}
