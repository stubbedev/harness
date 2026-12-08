package claudesession

import (
	"encoding/json"
	"time"
)

// record is the on-disk shape of a peer's session record. The field names
// are the ones a Claude Code session writes and its peer listing reads: a
// missing required field makes the record unusable, so this type is the
// single definition used for both writing this process's record and
// reading everyone else's.
type record struct {
	PID             int      `json:"pid"`
	SessionID       string   `json:"sessionId"`
	CWD             string   `json:"cwd,omitempty"`
	StartedAt       int64    `json:"startedAt"`
	Version         string   `json:"version,omitempty"`
	Kind            string   `json:"kind"`
	Entrypoint      string   `json:"entrypoint,omitempty"`
	PIDDomain       string   `json:"pidDomain,omitempty"`
	ProcStart       string   `json:"procStart,omitempty"`
	Socket          string   `json:"messagingSocketPath"`
	Name            string   `json:"name"`
	NameSource      string   `json:"nameSource,omitempty"`
	NameSince       int64    `json:"nameSince,omitempty"`
	Status          string   `json:"status,omitempty"`
	StatusUpdatedAt int64    `json:"statusUpdatedAt,omitempty"`
	PeerProtocol    int      `json:"peerProtocol,omitempty"`
	PeerFeatures    []string `json:"peerFeatures,omitempty"`
	Actor           string   `json:"actor,omitempty"`
	UpdatedAtMS     int64    `json:"updatedAt,omitempty"`
}

func (r record) session() Session {
	return Session{
		PID:          r.PID,
		SessionID:    r.SessionID,
		Name:         r.Name,
		CWD:          r.CWD,
		Status:       r.Status,
		Kind:         r.Kind,
		Version:      r.Version,
		Socket:       r.Socket,
		PeerFeatures: r.PeerFeatures,
		UpdatedAt:    time.UnixMilli(r.UpdatedAtMS),
	}
}

func decodeRecord(raw []byte) (record, error) {
	var rec record
	err := json.Unmarshal(raw, &rec)
	return rec, err
}
