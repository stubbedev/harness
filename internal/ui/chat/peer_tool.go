package chat

import (
	"encoding/json"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
)

// peerSummary is a peer call's one-liner: the action it takes and, for a
// send, who it addresses, so a collapsed group reads "Peer send api-worker"
// or "Peer list". The header and the group read the same summary, so a call
// cannot say one thing collapsed and another expanded.
func peerSummary(input string) string {
	var params tools.PeerParams
	if err := json.Unmarshal([]byte(input), &params); err != nil {
		return ""
	}
	action := strings.ToLower(strings.TrimSpace(params.Action))
	if params.Address == "" {
		return action
	}
	return strings.TrimSpace(action + " " + params.Address)
}
