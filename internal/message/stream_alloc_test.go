package message

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAppendContentAllocations pins the allocation shape that pointer
// storage exists for: streaming a response pays for the first part and
// for the amortized growth of its builder, not one boxed struct per
// delta. The old value storage boxed a fresh copy into the []ContentPart
// interface on every single delta.
func TestAppendContentAllocations(t *testing.T) {
	const deltas = 10000
	for _, appendOne := range []struct {
		name string
		fn   func(*Message, string)
	}{
		{"text", (*Message).AppendContent},
		{"reasoning", (*Message).AppendReasoningContent},
	} {
		t.Run(appendOne.name, func(t *testing.T) {
			allocs := testing.AllocsPerRun(20, func() {
				msg := &Message{Role: Assistant}
				for range deltas {
					appendOne.fn(msg, "abcd")
				}
			})
			require.Less(t, allocs, 200.0,
				"%d deltas allocated %.0f times; a boxed struct per delta would be %d", deltas, allocs, deltas)
		})
	}
}

// TestStreamedPartsRoundTripIdentically pins that streaming text and
// reasoning into pointers leaves the persisted encoding untouched: the
// marshalled bytes equal those of the same parts held as values, and a
// round trip returns the same strings.
func TestStreamedPartsRoundTripIdentically(t *testing.T) {
	t.Parallel()

	msg := &Message{Role: Assistant}
	msg.AppendReasoningContent("thinking <&> \u2028")
	msg.AppendContent("answer \"quoted\"")
	msg.AddToolCall(ToolCall{ID: "c1", Name: "write", Input: `{"a":1}`})

	reconstructed := []ContentPart{msg.ReasoningContent(), msg.Content()}
	for _, call := range msg.ToolCalls() {
		reconstructed = append(reconstructed, call)
	}

	want, err := marshalParts(reconstructed)
	require.NoError(t, err)
	got, err := marshalParts(msg.Parts)
	require.NoError(t, err)
	require.Equal(t, string(want), string(got),
		"pointer-held streamed parts must marshal exactly like values")

	round, err := unmarshalParts(got)
	require.NoError(t, err)
	back := &Message{Parts: round}
	require.Equal(t, "thinking <&> \u2028", back.ReasoningContent().Thinking)
	require.Equal(t, "answer \"quoted\"", back.Content().Text)
	require.Len(t, back.ToolCalls(), 1)
}

// TestPartsEncoderMatchesMarshalParts pins that the per-flush encoder
// produces byte-for-byte what marshalParts does, including across the
// reused, unchanged parts of a stream.
func TestPartsEncoderMatchesMarshalParts(t *testing.T) {
	t.Parallel()

	enc := &partsEncoder{}
	for _, parts := range [][]ContentPart{
		nil,
		{},
		PartTypes(),
		{
			TextContent{Text: "a <&> \"q\" \u2028\uFFFD"},
			ReasoningContent{Thinking: "t", Signature: "s", StartedAt: 1, FinishedAt: 2},
			ToolCall{ID: "1", Name: "n", Input: `{}`},
			BinaryContent{MIMEType: "image/png", Data: []byte{1, 2, 3}},
			Finish{Reason: FinishReasonEndTurn, Time: 5},
		},
	} {
		want, err := marshalParts(parts)
		require.NoError(t, err)
		got, err := enc.marshal(parts)
		require.NoError(t, err)
		require.Equal(t, string(want), string(got))
	}

	// A growing stream: the encoder reuses the unchanged parts but its
	// output must still equal a full marshal at every flush.
	msg := &Message{Role: Assistant, Parts: []ContentPart{
		ReasoningContent{Thinking: "settled"},
		TextContent{Text: "x"},
		ToolCall{ID: "1", Name: "write"},
	}}
	for range 100 {
		msg.AppendContent("y")
		msg.AppendToolCallInput("1", "z")
		want, err := marshalParts(msg.Parts)
		require.NoError(t, err)
		got, err := enc.marshal(msg.Parts)
		require.NoError(t, err)
		require.Equal(t, string(want), string(got))
	}
}
