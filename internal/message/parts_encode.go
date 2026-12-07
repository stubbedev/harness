package message

import (
	"bytes"
	"encoding/json"
)

// partsEncoder re-encodes a message's parts for one more debounced
// flush, reusing the bytes of every part that did not change since the
// previous flush. A long stream rewrites the whole parts blob every
// flush, but between two flushes only one part — the text, reasoning or
// tool input still arriving — grows. Re-encoding every other part as
// well, including large settled reasoning and text, made the total work
// quadratic in the response length; with this cache only the changed
// part is encoded and the settled parts are copied from the last flush.
//
// The output is exactly what marshalParts produces: the same compact
// JSON array of {"type":…,"data":…} wrappers, byte for byte, so a round
// trip through the database is unchanged.
type partsEncoder struct {
	prev []encodedPart
}

// encodedPart is one part as it was last encoded: the concrete value
// used to tell whether the part changed, and its wrapper encoding.
type encodedPart struct {
	part    ContentPart
	wrapper []byte
}

// marshal encodes parts like marshalParts, reusing the cached encoding
// of any part equal to the one at the same index in the previous call.
func (e *partsEncoder) marshal(parts []ContentPart) ([]byte, error) {
	if cap(e.prev) < len(parts) {
		e.prev = make([]encodedPart, len(parts))
	} else {
		e.prev = e.prev[:len(parts)]
	}

	total := 2 // '[' and ']'
	if len(parts) > 1 {
		total += len(parts) - 1 // commas
	}
	for i, part := range parts {
		if !sameContentPart(e.prev[i].part, part) {
			wrapper, err := json.Marshal(partWrapper{Type: part.partType(), Data: part})
			if err != nil {
				return nil, err
			}
			e.prev[i] = encodedPart{part: normalizePart(part), wrapper: wrapper}
		}
		total += len(e.prev[i].wrapper)
	}

	out := make([]byte, 0, total)
	out = append(out, '[')
	for i := range e.prev {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, e.prev[i].wrapper...)
	}
	out = append(out, ']')
	return out, nil
}

// reset drops the cache. Call it when the message's parts are no longer
// held, so the cached encodings do not pin a streamed response's bytes.
func (e *partsEncoder) reset() { e.prev = e.prev[:0] }

// normalizePart returns a pointer-held text or reasoning part as a
// value, so a part held one way in one flush and the other way in the
// next still compares equal.
func normalizePart(p ContentPart) ContentPart {
	switch c := p.(type) {
	case *TextContent:
		return *c
	case *ReasoningContent:
		return *c
	default:
		return p
	}
}

// sameContentPart reports whether two parts encode the same. Both are
// normalized to values first. The explicit cases keep the common streamed
// part a string compare instead of a reflection walk; every other part
// type is a struct of comparable fields and compares with ==.
func sameContentPart(a, b ContentPart) bool {
	a, b = normalizePart(a), normalizePart(b)
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch x := a.(type) {
	case TextContent:
		y, ok := b.(TextContent)
		return ok && x.Text == y.Text
	case ReasoningContent:
		y, ok := b.(ReasoningContent)
		return ok && x == y
	case BinaryContent:
		y, ok := b.(BinaryContent)
		return ok && x.Path == y.Path && x.MIMEType == y.MIMEType && bytes.Equal(x.Data, y.Data)
	default:
		return a == b
	}
}
