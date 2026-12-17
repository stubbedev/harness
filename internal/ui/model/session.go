package model

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/diff"
	"github.com/stubbedev/harness/internal/history"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/ui/util"
)

// loadSessionMsg is a message indicating that a session and its files have
// been loaded.
type loadSessionMsg struct {
	session   *session.Session
	files     []SessionFile
	readFiles []string
	// msgs is the session's transcript and busy whether it was running,
	// fetched with the session so the switch applies them together.
	msgs []message.Message
	busy bool
}

// lspFilePaths returns deduplicated file paths from both modified and read
// files for starting LSP servers.
func (msg loadSessionMsg) lspFilePaths() []string {
	seen := make(map[string]struct{}, len(msg.files)+len(msg.readFiles))
	paths := make([]string, 0, len(msg.files)+len(msg.readFiles))
	for _, f := range msg.files {
		p := f.LatestVersion.Path
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	for _, p := range msg.readFiles {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	return paths
}

// SessionFile tracks the first and latest versions of a file in a session,
// along with the total additions and deletions.
type SessionFile struct {
	FirstVersion  history.File
	LatestVersion history.File
	Additions     int
	Deletions     int
}

// continueSessionMsg names a session to open while the landing screen is
// up: the most recent one, resolved off-thread for --continue, or the one
// a message from another agent session started.
type continueSessionMsg struct {
	sessionID string
}

// recentSessionsMsg carries the workspace's sessions for the landing
// empty state. The workspace lists them newest first, so the head is the
// session "continue last" would open.
type recentSessionsMsg struct {
	sessions []session.Session
	err      error
}

// loadRecentSessions returns a tea.Cmd that lists the workspace's
// sessions for the landing screen. It runs off the Update goroutine; the
// list is the same data the session picker shows.
func (m *UI) loadRecentSessions() tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		ctx, cancel := common.WorkspaceCallContext()
		defer cancel()
		sessions, err := ws.ListSessions(ctx)
		return recentSessionsMsg{sessions: sessions, err: err}
	}
}

// loadSession requests a switch to sessionID: it records the request and
// returns a tea.Cmd that fetches the session, its associated files with
// their diff statistics (additions and deletions), its transcript and
// whether it is busy, and returns a loadSessionMsg. Only the latest
// request's message is applied.
//
// The returned batch also reports the new current-session selection to
// the workspace so the server can update its per-client presence map.
// That report is fire-and-forget: errors are logged at debug and the
// UI never blocks on the call.
func (m *UI) loadSession(sessionID string) tea.Cmd {
	m.sessionLoadRequested = sessionID
	load := func() tea.Msg {
		ctx, cancel := common.WorkspaceCallContext()
		defer cancel()
		return m.fetchSession(ctx, sessionID)
	}
	return tea.Batch(load, m.reportCurrentSession(sessionID))
}

// fetchSession gathers everything a switch to sessionID applies. It runs
// off the Update goroutine.
func (m *UI) fetchSession(ctx context.Context, sessionID string) tea.Msg {
	ws := m.com.Workspace
	session, err := ws.GetSession(ctx, sessionID)
	if err != nil {
		return util.NewErrorMsg(fmt.Errorf("load session %s: %w", sessionID, err))
	}

	sessionFiles, err := m.loadSessionFiles(ctx, sessionID)
	if err != nil {
		return util.NewErrorMsg(fmt.Errorf("load files of session %s: %w", sessionID, err))
	}

	readFiles, err := ws.FileTrackerListReadFiles(ctx, sessionID)
	if err != nil {
		slog.Error("Failed to load read files for session", "error", err)
	}

	msgs, err := ws.ListMessages(ctx, sessionID)
	if err != nil {
		return util.NewErrorMsg(fmt.Errorf("load messages of session %s: %w", sessionID, err))
	}

	busy, err := sessionBusy(ctx, ws, sessionID)
	if err != nil {
		return util.NewErrorMsg(fmt.Errorf("load busy state of session %s: %w", sessionID, err))
	}

	return loadSessionMsg{
		session:   &session,
		files:     sessionFiles,
		readFiles: readFiles,
		msgs:      msgs,
		busy:      busy,
	}
}

// fetchParentMeta fetches the parent session title (for the breadcrumb) and
// this child's subagent color (from the in-memory runtime). Both lookups run
// off the Update path. childSessionID may be empty when only the title
// matters. The closure captures only locals (never m) so it is safe
// off-thread.
func (m *UI) fetchParentMeta(parentSessionID, childSessionID string) tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		sess, err := ws.GetSession(context.Background(), parentSessionID)
		if err != nil {
			return nil
		}
		var color string
		for _, entry := range ws.RunningSubagents(parentSessionID) {
			if entry.ChildSessionID == childSessionID {
				color = entry.Color
				break
			}
		}
		return parentTitleMsg{forSession: childSessionID, title: sess.Title, color: color}
	}
}

// refreshRunningSubagents resolves the running-subagent list for sessionID off
// the Update path (RunningSubagents hits the DB to enrich token counts) and
// delivers it as a runningSubagentsMsg. The closure captures only locals
// (never m) so it is safe off-thread.
func (m *UI) refreshRunningSubagents(sessionID string) tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		return runningSubagentsMsg{forSession: sessionID, list: ws.RunningSubagents(sessionID)}
	}
}

// refreshRunningJobs resolves a session's background-job list off the Update
// path and delivers it as a runningJobsMsg. The closure captures only locals
// (never m) so it is safe off-thread.
func (m *UI) refreshRunningJobs(sessionID string) tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		return runningJobsMsg{forSession: sessionID, list: ws.RunningJobs(sessionID)}
	}
}

// reportCurrentSession returns a fire-and-forget tea.Cmd that
// informs the workspace which session this client is currently
// viewing. Errors are logged at debug only; the call is a hint
// for server-side presence tracking, not correctness-critical
// state.
func (m *UI) reportCurrentSession(sessionID string) tea.Cmd {
	return func() tea.Msg {
		if err := m.com.Workspace.SetCurrentSession(context.Background(), sessionID); err != nil {
			slog.Debug("Failed to report current session", "session_id", sessionID, "error", err)
		}
		return nil
	}
}

func (m *UI) loadSessionFiles(ctx context.Context, sessionID string) ([]SessionFile, error) {
	files, err := m.com.Workspace.ListSessionHistory(ctx, sessionID)
	if err != nil {
		return nil, err
	}

	filesByPath := make(map[string][]history.File)
	for _, f := range files {
		filesByPath[f.Path] = append(filesByPath[f.Path], f)
	}
	sessionFiles := make([]SessionFile, 0, len(filesByPath))
	for _, versions := range filesByPath {
		if len(versions) == 0 {
			continue
		}

		first := versions[0]
		last := versions[0]
		for _, v := range versions {
			if v.Version < first.Version {
				first = v
			}
			if v.Version > last.Version {
				last = v
			}
		}

		_, additions, deletions := diff.GenerateDiff(first.Content, last.Content, first.Path)

		sessionFiles = append(sessionFiles, SessionFile{
			FirstVersion:  first,
			LatestVersion: last,
			Additions:     additions,
			Deletions:     deletions,
		})
	}

	slices.SortFunc(sessionFiles, func(a, b SessionFile) int {
		if c := cmp.Compare(b.LatestVersion.UpdatedAt, a.LatestVersion.UpdatedAt); c != 0 {
			return c
		}
		// A burst of writes lands several files on the same timestamp;
		// the path keeps the list from following map iteration order.
		return cmp.Compare(a.FirstVersion.Path, b.FirstVersion.Path)
	})
	return sessionFiles, nil
}

// handleFileEvent processes file change events and updates the session file
// list with new or updated file information.
func (m *UI) handleFileEvent(file history.File) tea.Cmd {
	if m.session == nil {
		return nil
	}
	if file.SessionID != m.session.ID && !m.knownChildSessionIDs[file.SessionID] {
		return nil
	}
	return m.loadSessionFilesCmd()
}

// loadSessionFilesCmd reloads the current session's file list, unless a
// load for it is already running: then the change is noted and one more
// load follows that one. Each load reads and diffs every version of
// every file the session touched, so running one per file event turns a
// burst of writes into a quadratic pile of identical reloads.
func (m *UI) loadSessionFilesCmd() tea.Cmd {
	if m.session == nil {
		return nil
	}
	// Capture the ID now: the command runs off the Update goroutine, where
	// m.session may already be nil or point at another session.
	sessionID := m.session.ID
	if m.sessionFilesLoading == sessionID {
		m.sessionFilesStale = true
		return nil
	}
	m.sessionFilesLoading = sessionID
	m.sessionFilesStale = false
	return func() tea.Msg {
		ctx, cancel := common.WorkspaceCallContext()
		defer cancel()
		sessionFiles, err := m.loadSessionFiles(ctx, sessionID)
		return sessionFilesUpdatesMsg{
			forSession:   sessionID,
			sessionFiles: sessionFiles,
			err:          err,
		}
	}
}

// filesInfo renders the modified files section for the sidebar, showing files
// with their addition/deletion counts.
func (m *UI) filesInfo(cwd string, width, maxItems int, isSection bool) string {
	t := m.com.Styles

	title := t.Files.SectionTitle.Render("Modified Files")
	if isSection {
		title = common.Section(t, "Modified Files", width)
	}
	list := t.Files.EmptyMessage.Render("None")
	var filesWithChanges []SessionFile
	for _, f := range m.sessionFiles {
		if f.Additions == 0 && f.Deletions == 0 {
			continue
		}
		filesWithChanges = append(filesWithChanges, f)
	}
	if len(filesWithChanges) > 0 {
		list = fileList(t, cwd, filesWithChanges, width, maxItems)
	}

	return lipgloss.NewStyle().Width(width).Render(fmt.Sprintf("%s\n\n%s", title, list))
}

// fileList renders a list of files with their diff statistics, truncating to
// maxItems and naming how many files are out of view.
func fileList(t *styles.Styles, cwd string, filesWithChanges []SessionFile, width, maxItems int) string {
	if maxItems <= 0 {
		return ""
	}
	var renderedFiles []string
	filesShown := 0

	for _, f := range filesWithChanges {
		// Skip files with no changes
		if filesShown >= maxItems {
			break
		}

		// Build stats string with colors
		parts := common.DiffStatParts(f.Additions, f.Deletions)
		for i, part := range parts {
			if strings.HasPrefix(part, "+") {
				parts[i] = t.Files.Additions.Render(part)
			} else {
				parts[i] = t.Files.Deletions.Render(part)
			}
		}
		extraContent := strings.Join(parts, " ")

		filePath := common.ShortPath(cwd, f.FirstVersion.Path)
		suffix := ""
		if extraContent != "" {
			suffix = " " + extraContent
		}
		maxPathWidth := max(width-lipgloss.Width(suffix), 0)
		filePath = ansi.Truncate(filePath, maxPathWidth, t.Display.Marks().Truncation)

		line := t.Files.Path.Render(filePath)
		if extraContent != "" {
			line = fmt.Sprintf("%s %s", line, extraContent)
		}

		renderedFiles = append(renderedFiles, line)
		filesShown++
	}

	if len(filesWithChanges) > maxItems {
		remaining := len(filesWithChanges) - maxItems
		renderedFiles = append(renderedFiles, t.Files.TruncationHint.Render(t.Display.Marks().Truncation+common.MoreCount(remaining, "file")))
	}

	return lipgloss.JoinVertical(lipgloss.Left, renderedFiles...)
}

// startLSPs starts LSP servers for the given file paths.
func (m *UI) startLSPs(paths []string) tea.Cmd {
	if len(paths) == 0 {
		return nil
	}

	return func() tea.Msg {
		ctx := context.Background()
		for _, path := range paths {
			if err := m.com.Workspace.LSPStart(ctx, path); err != nil {
				return util.NewErrorMsg(err)
			}
		}
		return nil
	}
}
