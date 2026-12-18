package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/proto"
	"github.com/stubbedev/harness/internal/pubsub"
)

func decodeRunEvents(t *testing.T, out *bytes.Buffer) []runEvent {
	t.Helper()
	var events []runEvent
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		var ev runEvent
		require.NoError(t, json.Unmarshal(sc.Bytes(), &ev), "line %q", sc.Text())
		events = append(events, ev)
	}
	require.NoError(t, sc.Err())
	return events
}

func TestRunEventsNameTheSessionThenStreamTheReply(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	events := newRunEvents(&out)
	require.NoError(t, events.session("S1"))
	_, err := fmt.Fprint(events, "Hel")
	require.NoError(t, err)
	_, err = fmt.Fprint(events, "lo\nworld")
	require.NoError(t, err)
	require.Equal(t, []runEvent{
		{Type: runEventSession, SessionID: "S1"},
		{Type: runEventText, Text: "Hel"},
		{Type: runEventText, Text: "lo\nworld"},
	}, decodeRunEvents(t, &out))
}

func TestRunEventsWriteNothingForAnEmptyReplyChunk(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	n, err := newRunEvents(&out).Write(nil)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Empty(t, out.String())
}

func TestRunStreamWritesItsReplyAsJSONEvents(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	events := newRunEvents(&out)
	s := &runStream{sessionID: "S", out: events, read: map[string]int{}}
	done, err := s.handle(pubsub.Event[proto.RunComplete]{Payload: proto.RunComplete{SessionID: "S", MessageID: "M", Text: "Answer"}}, nil)
	require.NoError(t, err)
	require.True(t, done)
	require.Equal(t, []runEvent{{Type: runEventText, Text: "Answer"}}, decodeRunEvents(t, &out))
}
