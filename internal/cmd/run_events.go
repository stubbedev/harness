package cmd

import (
	"encoding/json"
	"io"
)

type runEventType string

const (
	runEventSession runEventType = "session"
	runEventText    runEventType = "text"
)

type runEvent struct {
	Type      runEventType `json:"type"`
	SessionID string       `json:"session_id,omitempty"`
	Text      string       `json:"text,omitempty"`
}

type runEvents struct{ enc *json.Encoder }

func newRunEvents(w io.Writer) *runEvents { return &runEvents{enc: json.NewEncoder(w)} }

func (e *runEvents) session(id string) error {
	return e.enc.Encode(runEvent{Type: runEventSession, SessionID: id})
}

func (e *runEvents) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := e.enc.Encode(runEvent{Type: runEventText, Text: string(p)}); err != nil {
		return 0, err
	}
	return len(p), nil
}
