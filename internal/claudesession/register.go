package claudesession

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/stubbedev/harness/internal/procalive"
	"github.com/stubbedev/harness/internal/unixsock"
)

const (
	// heartbeatInterval is how often the record's updatedAt, status and
	// cwd are rewritten. A peer reads those fields to tell a live
	// registration from a leftover one.
	heartbeatInterval = 10 * time.Second

	// peerProtocol is the cross-session protocol version this
	// implementation speaks: newline-delimited JSON frames with the
	// fields a Claude Code session sends.
	peerProtocol = 1

	// recordKind is the session kind advertised. Claude Code lists
	// interactive sessions in every peer listing; the other kinds
	// describe its own background workers.
	recordKind = "interactive"

	// socketDirPerm and recordPerm keep both artifacts private to the
	// user, matching what a Claude Code session does.
	socketDirPerm = 0o700
	recordPerm    = 0o600

	// socketPrefix names this process's inbox socket, and identifies the
	// sockets a harness process that died left behind.
	socketPrefix = "harness-"

	// RecordVersion is what this implementation stamps into a record's
	// version field, which is how its own leftovers are told apart from
	// the records Claude Code sessions publish there.
	RecordVersion = "harness"
)

// Snapshot is the part of a registration that changes while it lives.
type Snapshot struct {
	// Name renames the registration when set, so a server that switches
	// workspaces is listed under the workspace it now serves. Empty keeps
	// the name it registered with.
	Name    string
	CWD     string
	Session string
	Status  string
}

// RegisterOptions configures a [Registry].
type RegisterOptions struct {
	// Name is the session name peers see and address. It is reduced to
	// the characters a peer accepts, and falls back to "harness".
	Name string

	// Snapshot reports the state written on every heartbeat. Nil means a
	// registration with no directory, session or status.
	Snapshot func() Snapshot

	// SessionsDir overrides the directory holding the peer records.
	// Empty means Claude Code's own configuration directory.
	SessionsDir string

	// SocketDir overrides the directory holding inbox sockets. Empty
	// means the directory the live Claude Code sessions use.
	SocketDir string

	// Heartbeat overrides how often the record is refreshed. Empty means
	// [heartbeatInterval].
	Heartbeat time.Duration
}

// Registry advertises this process as a peer of the Claude Code sessions
// on this machine and receives the messages they send it.
//
// The advertisement is two artifacts, both private to the user: a record
// at <config dir>/sessions/<pid>.json naming this process's inbox socket,
// and the socket itself in the directory a Claude Code session uses for
// its own. A peer lists the record and delivers a message by writing one
// JSON line to the socket, so no message leaves the machine.
type Registry struct {
	name      string
	socket    string
	record    string
	listener  net.Listener
	snapshot  func() Snapshot
	startedAt time.Time
	pidDomain string
	procStart string
	started   time.Time
	heartbeat time.Duration

	// nameMu guards the values write reads from the snapshot, because the
	// heartbeat writes them while a caller may close the registry.
	nameMu    sync.Mutex
	lastName  string
	nameSince time.Time

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}

	// budget bounds what peers may push at this process, and how many of
	// them are served at once.
	budget *deliveryBudget
}

// Register binds an inbox socket and publishes the record that points at
// it. The returned Registry answers peers until [Registry.Close].
func Register(ctx context.Context, opts RegisterOptions) (*Registry, error) {
	pidDomain, procStart, err := processIdentity()
	if err != nil {
		return nil, fmt.Errorf("cross-session registration is unavailable: %w", err)
	}

	sessionsDir := opts.SessionsDir
	if sessionsDir == "" {
		dir, err := SessionsDir()
		if err != nil {
			return nil, err
		}
		sessionsDir = dir
	}
	if err := os.MkdirAll(sessionsDir, socketDirPerm); err != nil {
		return nil, fmt.Errorf("failed to create the peer session directory %s: %w", sessionsDir, err)
	}

	socketDir, err := resolveSocketDir(opts.SocketDir, sessionsDir)
	if err != nil {
		return nil, err
	}

	socket := filepath.Join(socketDir, socketPrefix+strconv.Itoa(os.Getpid())+".sock")
	if err := unixsock.CheckPath(socket); err != nil {
		return nil, fmt.Errorf("failed to place the peer inbox socket in %s: %w", socketDir, err)
	}

	pruneLeftovers(sessionsDir, socketDir)

	if err := removeStaleSocket(socket); err != nil {
		return nil, err
	}
	ln, err := listen(socket)
	if err != nil {
		return nil, fmt.Errorf("failed to bind the peer inbox socket %s: %w", socket, err)
	}
	// The bind applies the umask, not socketDirPerm, so the socket is
	// narrowed explicitly: only this user may deliver to it.
	if chmodErr := os.Chmod(socket, recordPerm); chmodErr != nil {
		_ = ln.Close()
		_ = os.Remove(socket)
		return nil, fmt.Errorf("failed to restrict the peer inbox socket %s: %w", socket, chmodErr)
	}

	r := &Registry{
		name:      normalizeSender(opts.Name),
		socket:    socket,
		record:    filepath.Join(sessionsDir, strconv.Itoa(os.Getpid())+".json"),
		listener:  ln,
		snapshot:  opts.Snapshot,
		startedAt: time.Now(),
		pidDomain: pidDomain,
		procStart: procStart,
		started:   time.Now(),
		heartbeat: heartbeatOrDefault(opts.Heartbeat),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		budget:    newDeliveryBudget(),
	}

	if err := r.write(); err != nil {
		_ = ln.Close()
		_ = os.Remove(socket)
		return nil, err
	}

	go r.beat()
	return r, nil
}

// SocketPath returns the inbox socket this registry listens on.
func (r *Registry) SocketPath() string { return r.socket }

// RecordPath returns the record published for this registry.
func (r *Registry) RecordPath() string { return r.record }

// Name is the peer name this registry answers to: the one its snapshots
// last published, and the one it registered with before the first beat.
func (r *Registry) Name() string {
	r.nameMu.Lock()
	defer r.nameMu.Unlock()
	return cmp.Or(r.lastName, r.name)
}

// Accept delivers every message a peer writes to the inbox socket to
// handle, until ctx is done or the registry is closed. Malformed lines are
// dropped: the sender is another agent, so its bugs are not this
// process's to crash on.
func (r *Registry) Accept(ctx context.Context, handle func(context.Context, Inbound)) error {
	// Closing the listener is what releases a blocked Accept, so the
	// context is wired to it rather than polled between connections.
	closed := make(chan struct{})
	defer close(closed)
	go func() {
		select {
		case <-ctx.Done():
			_ = r.listener.Close()
		case <-r.stop:
			_ = r.listener.Close()
		case <-closed:
		}
	}()

	for {
		served := r.listener
		conn, err := served.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			select {
			case <-r.stop:
				return nil
			case <-ctx.Done():
				return nil
			default:
			}
			return fmt.Errorf("failed to accept a peer connection: %w", err)
		}
		if !r.budget.enter() {
			slog.Warn("Dropping a peer connection: the inbox is already serving its maximum", "max", maxInFlight)
			_ = conn.Close()
			continue
		}
		go r.serveConn(ctx, conn, handle)
	}
}

func (r *Registry) serveConn(ctx context.Context, conn net.Conn, handle func(context.Context, Inbound)) {
	defer r.budget.leave()
	defer conn.Close()

	identity, identified := identifyPeer(conn)
	if identified && !identity.sameUser() {
		slog.Warn("Dropping a peer connection from another user", "uid", identity.uid)
		return
	}
	// A peer opens the connection only once the message is ready and
	// closes its write side after the last byte, so a bounded read
	// collects exactly one frame.
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(frameReadTimeout))
	}
	reader := bufio.NewReaderSize(conn, maxInboundBytes)
	for {
		raw, err := readFrame(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				slog.Debug("Stopping a peer connection", "error", err)
			}
			return
		}
		in, ok := parseInbound(raw)
		if !ok {
			slog.Debug("Dropping a frame this process does not act on")
			continue
		}
		if !r.budget.allow(budgetKey(identity, identified, in.From)) {
			slog.Warn("Dropping a peer message: the sender is over its burst budget",
				"from", in.Name, "messages", burstMessages, "window", burstWindow)
			continue
		}
		handle(ctx, in)
	}
}

// Close stops the heartbeat, removes the record and releases the socket.
// A peer that finds the record gone treats this process as departed.
func (r *Registry) Close() error {
	var err error
	r.stopOnce.Do(func() {
		close(r.stop)
		<-r.done
		// Accept closes the listener itself when the context ends, so an
		// already closed socket is the state this call wants, not a
		// failure.
		if closeErr := r.listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			err = errors.Join(err, fmt.Errorf("failed to close the peer inbox %s: %w", r.socket, closeErr))
		}
		if removeErr := os.Remove(r.record); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("failed to remove the peer record %s: %w", r.record, removeErr))
		}
		if removeErr := os.Remove(r.socket); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("failed to remove the peer socket %s: %w", r.socket, removeErr))
		}
	})
	return err
}

func heartbeatOrDefault(interval time.Duration) time.Duration {
	if interval > 0 {
		return interval
	}
	return heartbeatInterval
}

// pruneLeftovers removes what a harness process that died left behind: an
// inbox socket named after a pid that is gone, and a record this
// implementation published for such a pid. Records written by anyone else
// are left alone, since this process does not own them.
func pruneLeftovers(sessionsDir, socketDir string) {
	entries, err := os.ReadDir(socketDir)
	if err != nil {
		slog.Warn("Failed to list the peer socket directory", "dir", socketDir, "error", err)
	}
	for _, entry := range entries {
		pid, ok := socketOwnerPID(entry.Name())
		if !ok || procalive.Alive(pid) {
			continue
		}
		path := filepath.Join(socketDir, entry.Name())
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("Failed to remove a stale peer socket", "path", path, "error", err)
		}
	}

	records, err := os.ReadDir(sessionsDir)
	if err != nil {
		slog.Warn("Failed to list the peer session directory", "dir", sessionsDir, "error", err)
	}
	for _, entry := range records {
		pid, ok := recordOwnerPID(entry.Name())
		if !ok || procalive.Alive(pid) {
			continue
		}
		path := filepath.Join(sessionsDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rec, err := decodeRecord(raw)
		if err != nil || rec.Version != RecordVersion {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("Failed to remove a stale peer record", "path", path, "error", err)
		}
	}
}

// socketOwnerPID parses the pid out of a harness inbox socket name.
func socketOwnerPID(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, socketPrefix)
	if !ok {
		return 0, false
	}
	digits, ok := strings.CutSuffix(rest, ".sock")
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	return pid, err == nil
}

// recordOwnerPID parses the pid out of a peer record file name, which a
// peer requires to be the pid itself.
func recordOwnerPID(name string) (int, bool) {
	digits, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	return pid, err == nil
}

func (r *Registry) beat() {
	defer close(r.done)
	ticker := time.NewTicker(r.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-ticker.C:
			if err := r.write(); err != nil {
				slog.Warn("Failed to refresh the peer record", "error", err)
			}
		}
	}
}

func (r *Registry) write() error {
	snapshot := Snapshot{}
	if r.snapshot != nil {
		snapshot = r.snapshot()
	}
	if snapshot.Name != "" {
		snapshot.Name = normalizeSender(snapshot.Name)
	}

	r.nameMu.Lock()
	name := cmp.Or(snapshot.Name, r.name)
	if name != r.lastName {
		r.lastName = name
		r.nameSince = time.Now()
	}
	nameSince := r.nameSince
	r.nameMu.Unlock()

	rec := record{
		PID:          os.Getpid(),
		SessionID:    snapshot.Session,
		CWD:          snapshot.CWD,
		StartedAt:    r.startedAt.UnixMilli(),
		Version:      RecordVersion,
		Kind:         recordKind,
		PIDDomain:    r.pidDomain,
		ProcStart:    r.procStart,
		Socket:       r.socket,
		Name:         name,
		NameSource:   "derived",
		NameSince:    nameSince.UnixMilli(),
		Status:       normalizeStatus(snapshot.Status),
		PeerProtocol: peerProtocol,
		PeerFeatures: []string{},
		Actor:        "harness",
		UpdatedAtMS:  time.Now().UnixMilli(),
	}
	if rec.Status != "" {
		rec.StatusUpdatedAt = rec.UpdatedAtMS
	}

	body, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("failed to encode the peer record: %w", err)
	}
	// Write through a temporary file and rename, so a peer never reads a
	// half-written record.
	tmp := r.record + ".tmp." + uuid.NewString()
	if err := os.WriteFile(tmp, body, recordPerm); err != nil {
		return fmt.Errorf("failed to stage the peer record: %w", err)
	}
	if err := os.Rename(tmp, r.record); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to publish the peer record %s: %w", r.record, err)
	}
	return nil
}

// normalizeStatus maps a harness status onto the vocabulary a peer
// accepts, and reports "" for anything it would not recognise.
func normalizeStatus(status string) string {
	switch status {
	case "busy", "shell", "idle", "waiting":
		return status
	case "working", "running":
		return "busy"
	case "":
		return "idle"
	default:
		return ""
	}
}

// resolveSocketDir picks the directory a Claude Code session keeps its
// inbox sockets in, so a peer's namespace check accepts this one.
func resolveSocketDir(override, sessionsDir string) (string, error) {
	if override != "" {
		if err := os.MkdirAll(override, socketDirPerm); err != nil {
			return "", fmt.Errorf("failed to create the peer socket directory %s: %w", override, err)
		}
		return override, nil
	}

	dir, err := liveSocketDir(sessionsDir)
	if err != nil {
		return "", err
	}
	if dir != "" {
		return dir, nil
	}
	return firstCreatableDir(socketDirCandidates())
}

// liveSocketDir returns the directory of a live Claude Code session's
// inbox socket, which is by definition one a peer accepts, or "" when no
// live session is recorded in sessionsDir.
func liveSocketDir(sessionsDir string) (string, error) {
	sessions, err := DiscoverIn(sessionsDir)
	if err != nil {
		return "", fmt.Errorf("failed to find the socket directory of a live peer in %s: %w", sessionsDir, err)
	}
	for _, s := range sessions {
		if dir := filepath.Dir(s.Socket); dir != "" && dir != "." {
			return dir, nil
		}
	}
	return "", nil
}

// firstCreatableDir creates the first of candidates it can, and otherwise
// reports every candidate tried with the reason it failed.
func firstCreatableDir(candidates []string) (string, error) {
	if len(candidates) == 0 {
		return "", fmt.Errorf("no directory is available for a peer inbox socket: %s has no candidate directories", runtime.GOOS)
	}
	errs := make([]error, 0, len(candidates))
	for _, candidate := range candidates {
		err := os.MkdirAll(candidate, socketDirPerm)
		if err == nil {
			return candidate, nil
		}
		errs = append(errs, fmt.Errorf("creating %s: %w", candidate, err))
	}
	return "", fmt.Errorf("no directory is available for a peer inbox socket, tried %s: %w", strings.Join(candidates, ", "), errors.Join(errs...))
}

func removeStaleSocket(socket string) error {
	if _, err := os.Lstat(socket); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("failed to inspect %s: %w", socket, err)
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to remove the stale peer socket %s: %w", socket, err)
	}
	return nil
}
