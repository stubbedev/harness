package message

import (
	"strings"
	"testing"
)

// flushShape is one long stream as the debounced writer sees it: a
// message that already holds a large, settled reasoning and text part,
// and a tool call whose input keeps arriving one delta per flush.
type flushShape struct {
	name    string
	flushes int
	delta   int
}

var flushShapes = []flushShape{
	{"8KB", 2000, 4},
	{"32KB", 8000, 4},
}

func flushMessage() *Message {
	return &Message{Role: Assistant, Parts: []ContentPart{
		ReasoningContent{Thinking: strings.Repeat("consider", 4096), Signature: "sig", StartedAt: 1, FinishedAt: 2},
		TextContent{Text: strings.Repeat("answer ", 1024)},
		ToolCall{ID: "c1", Name: "write"},
	}}
}

// BenchmarkFlushEncode measures the encoding one debounced flush pays
// while a tool-call input streams. marshalParts re-encodes every part on
// every flush, including the large settled ones, so its total work grows
// quadratically with the stream; the partsEncoder re-encodes only the
// part that changed. Run against the same growing message the two differ
// only in how much of the parts list is re-serialized.
func BenchmarkFlushEncode(b *testing.B) {
	for _, shape := range flushShapes {
		delta := strings.Repeat("x", shape.delta)
		b.Run(shape.name+"/full", func(b *testing.B) {
			b.ReportAllocs()
			var size int64
			for b.Loop() {
				msg := flushMessage()
				for range shape.flushes {
					msg.AppendToolCallInput("c1", delta)
					data, err := marshalParts(msg.Parts)
					if err != nil {
						b.Fatal(err)
					}
					size += int64(len(data))
				}
			}
			b.SetBytes(size / int64(b.N))
		})
		b.Run(shape.name+"/cached", func(b *testing.B) {
			b.ReportAllocs()
			var size int64
			for b.Loop() {
				msg := flushMessage()
				var enc partsEncoder
				for range shape.flushes {
					msg.AppendToolCallInput("c1", delta)
					data, err := enc.marshal(msg.Parts)
					if err != nil {
						b.Fatal(err)
					}
					size += int64(len(data))
				}
			}
			b.SetBytes(size / int64(b.N))
		})
	}
}
