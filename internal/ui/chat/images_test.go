package chat

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/charmbracelet/x/exp/golden"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/common/imagetest"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func viewImageItem(t *testing.T) ToolMessageItem {
	t.Helper()
	input, err := json.Marshal(tools.ViewParams{FilePath: "shot.png"})
	require.NoError(t, err)
	return NewToolMessageItem(groupStyles(), "msg",
		message.ToolCall{ID: "v1", Name: tools.ViewToolName, Input: string(input), Finished: true},
		&message.ToolResult{
			ToolCallID: "v1",
			Name:       tools.ViewToolName,
			Data:       base64.StdEncoding.EncodeToString(imagetest.PNG(t, 160, 80)),
			MIMEType:   "image/png",
		},
		false,
	)
}

func userImageItem(t *testing.T) MessageItem {
	t.Helper()
	sty := styles.CharmtonePantera()
	return NewUserMessageItem(&sty, &message.Message{
		ID:   "user-1",
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: "what is this"},
			message.BinaryContent{Path: "paste_1.png", MIMEType: "image/png", Data: imagetest.PNG(t, 160, 80)},
		},
	})
}

type imageItem interface {
	ImageHolder
	RawRender(width int) string
}

func TestImageRenders(t *testing.T) {
	t.Parallel()

	items := map[string]func(t *testing.T) imageItem{
		"view_tool": func(t *testing.T) imageItem { return viewImageItem(t).(imageItem) },
		"user":      func(t *testing.T) imageItem { return userImageItem(t).(imageItem) },
	}
	stores := map[string]func() *common.ImageStore{
		"fallback": func() *common.ImageStore { return nil },
		"no_graphics": func() *common.ImageStore {
			return common.NewImageStore(0)
		},
		"kitty": imagetest.KittyStore,
	}
	for itemName, newItem := range items {
		for storeName, newStore := range stores {
			t.Run(itemName+"_"+storeName, func(t *testing.T) {
				t.Parallel()
				item := newItem(t)
				store := newStore()
				item.SetImageStore(store)
				imagetest.Decode(t, item)
				if store.Enabled() {
					imagetest.Settle(t, store)
					item.SetImageStore(store)
				}
				golden.RequireEqual(t, []byte(item.RawRender(80)))
			})
		}
	}
}

func TestImagesDecodeOffTheRenderPath(t *testing.T) {
	t.Parallel()

	for name, newItem := range map[string]func(t *testing.T) imageItem{
		"view_tool": func(t *testing.T) imageItem { return viewImageItem(t).(imageItem) },
		"user":      func(t *testing.T) imageItem { return userImageItem(t).(imageItem) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			item := newItem(t)
			store := imagetest.KittyStore()
			item.SetImageStore(store)
			before := item.RawRender(80)
			require.Empty(t, item.InlineImages(), "nothing is decoded until the decode command ran")
			require.Len(t, item.PendingImages(), 1)

			imagetest.Decode(t, item)
			require.Len(t, item.InlineImages(), 1)
			require.Empty(t, item.PendingImages())
			require.NotEqual(t, before, item.RawRender(80), "the decoded image re-renders the item")
		})
	}
}

func TestUndecodableImageKeepsAltText(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewUserMessageItem(&sty, &message.Message{
		ID:   "user-1",
		Role: message.User,
		Parts: []message.ContentPart{
			message.BinaryContent{Path: "paste_1.png", MIMEType: "image/png", Data: []byte("not a png")},
		},
	}).(imageItem)
	imagetest.Decode(t, item)
	require.Empty(t, item.InlineImages())
	require.Empty(t, item.PendingImages(), "a failed decode is not retried")
	require.Contains(t, item.RawRender(80), "[Image #1]")
}
