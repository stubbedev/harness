// Package claudesession discovers the Claude Code sessions running on
// this machine and delivers peer messages into their inbox sockets.
//
// Each Claude Code session with cross-session messaging enabled writes a
// JSON record under <config dir>/sessions/<pid>.json and binds a Unix
// socket (a named pipe on Windows) named in that record's
// messagingSocketPath field. A peer delivers a message by writing one
// JSON line to that socket, so any process owned by the same user can
// coordinate with a session without going through Anthropic servers.
package claudesession

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stubbedev/harness/internal/procalive"
)

const (
	// ConfigDirEnv relocates Claude Code's configuration directory, which
	// holds the session records.
	ConfigDirEnv = "CLAUDE_CONFIG_DIR"

	// SelfSocketEnv carries the inbox socket of the session whose
	// process exported it, set for hooks and Bash commands.
	SelfSocketEnv = "CLAUDE_CODE_MESSAGING_SOCKET"

	// SelfTokenEnv carries that session's peer token.
	SelfTokenEnv = "CLAUDE_CODE_MESSAGING_TOKEN"
)

// Session is one live Claude Code session on this machine.
type Session struct {
	PID          int       `json:"pid"`
	SessionID    string    `json:"session_id"`
	Name         string    `json:"name"`
	CWD          string    `json:"cwd"`
	Status       string    `json:"status"`
	Kind         string    `json:"kind"`
	Version      string    `json:"version"`
	Socket       string    `json:"socket"`
	PeerFeatures []string  `json:"peer_features"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// IsHarness reports whether the record was published by a harness
// instance, as opposed to another agent that speaks the same protocol.
func (s Session) IsHarness() bool { return s.Version == RecordVersion }

// SessionsDir returns the directory holding the session records.
func SessionsDir() (string, error) {
	if dir := os.Getenv(ConfigDirEnv); dir != "" {
		return filepath.Join(dir, "sessions"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to locate home directory: %w", err)
	}
	return filepath.Join(home, ".claude", "sessions"), nil
}

// Discover lists the live Claude Code sessions on this machine.
func Discover() ([]Session, error) {
	dir, err := SessionsDir()
	if err != nil {
		return nil, err
	}
	return DiscoverIn(dir)
}

// DiscoverIn lists the live sessions recorded in dir, ordered by name. A
// record counts as live while its process runs and its inbox socket
// still exists, so records left behind by a session that exited
// uncleanly are skipped rather than reported.
func DiscoverIn(dir string) ([]Session, error) {
	f, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read Claude Code session directory %s: %w", dir, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to read Claude Code session directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("failed to read Claude Code session directory %s: %s is not a directory", dir, dir)
	}
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("failed to read Claude Code session directory %s: %w", dir, err)
	}

	sessions := make([]Session, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		session, ok := readRecord(filepath.Join(dir, entry.Name()))
		if !ok {
			continue
		}
		sessions = append(sessions, session)
	}

	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].Name != sessions[j].Name {
			return sessions[i].Name < sessions[j].Name
		}
		return sessions[i].PID < sessions[j].PID
	})
	return sessions, nil
}

func readRecord(path string) (Session, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("Failed to read Claude Code session record", "path", path, "error", err)
		}
		return Session{}, false
	}

	rec, err := decodeRecord(raw)
	if err != nil {
		slog.Debug("Skipping unparsable Claude Code session record", "path", path, "error", err)
		return Session{}, false
	}
	if rec.PID == 0 || rec.Socket == "" || !procalive.Alive(rec.PID) {
		return Session{}, false
	}
	if _, err := os.Stat(rec.Socket); err != nil {
		return Session{}, false
	}
	return rec.session(), true
}

// Match resolves target against sessions. It accepts a session name, a
// PID, an inbox socket path, or a substring of either a name or a working
// directory, and fails when the target is missing or ambiguous.
func Match(sessions []Session, target string) (Session, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Session{}, errors.New("no session named")
	}

	if pid, err := strconv.Atoi(target); err == nil {
		for _, s := range sessions {
			if s.PID == pid {
				return s, nil
			}
		}
		return Session{}, fmt.Errorf("no live agent session has pid %d%s", pid, available(sessions))
	}

	if matches := filter(sessions, func(s Session) bool {
		return strings.EqualFold(s.Name, target) || s.Socket == target
	}); len(matches) > 0 {
		return oneOf(matches, target)
	}

	return oneOf(filter(sessions, func(s Session) bool {
		needle := strings.ToLower(target)
		return strings.Contains(strings.ToLower(s.Name), needle) ||
			strings.Contains(strings.ToLower(s.CWD), needle)
	}), target)
}

func oneOf(matches []Session, target string) (Session, error) {
	switch len(matches) {
	case 0:
		return Session{}, fmt.Errorf("no live agent session matches %q", target)
	case 1:
		return matches[0], nil
	default:
		names := make([]string, len(matches))
		for i, s := range matches {
			names[i] = fmt.Sprintf("%s (%s)", s.Name, s.CWD)
		}
		return Session{}, fmt.Errorf("%q matches %d sessions, name one of: %s", target, len(matches), strings.Join(names, ", "))
	}
}

func filter(sessions []Session, keep func(Session) bool) []Session {
	var out []Session
	for _, s := range sessions {
		if keep(s) {
			out = append(out, s)
		}
	}
	return out
}

func available(sessions []Session) string {
	if len(sessions) == 0 {
		return "; no live agent sessions found"
	}
	names := make([]string, len(sessions))
	for i, s := range sessions {
		names[i] = s.Name
	}
	return "; available: " + strings.Join(names, ", ")
}

// senderPattern is the shape a Claude Code session accepts in a peer
// message's from field: no spaces, at most 300 characters. A peer address
// is one of the shapes it accepts, socket extension included.
var senderPattern = regexp.MustCompile(`[^A-Za-z0-9%:_/\\.,-]`)

const (
	maxSenderLen  = 300
	defaultSender = "harness"
)

func normalizeSender(sender string) string {
	clean := strings.Trim(senderPattern.ReplaceAllString(sender, "-"), "-")
	if clean == "" {
		return defaultSender
	}
	if len(clean) > maxSenderLen {
		clean = clean[:maxSenderLen]
	}
	return clean
}
