package app

import (
	"context"
	"fmt"

	"github.com/stubbedev/harness/internal/history"
)

// ListSessionHistory returns the file history for sessionID, plus the file
// history of its direct child (subagent) sessions, so the "Modified Files"
// UI reflects edits made by a subagent after it finishes and control
// returns to the parent. It does not recurse into grandchildren (nested
// subagents) — there is currently no code path that lets a subagent spawn
// its own subagent, so one level is sufficient. Uses a single query rather
// than one round trip per child, since session switches pay this cost
// synchronously before the Modified Files panel populates.
//
// The metadata query returns every version without its content, so a
// session switch reads back only the first and last body of each path,
// the pair the versions diff is drawn from.
func (app *App) ListSessionHistory(ctx context.Context, sessionID string) ([]history.File, error) {
	bounds, order, err := app.sessionFileBounds(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("listing history for %s and its children: %w", sessionID, err)
	}

	// The bodies come back in the same round trip: one query for the pair
	// of versions every path is drawn from, rather than one per path.
	ids := make([]string, 0, len(order)*2)
	for _, path := range order {
		b := bounds[path]
		ids = append(ids, b.first.ID)
		if b.last.ID != b.first.ID {
			ids = append(ids, b.last.ID)
		}
	}
	versions, err := app.History.GetMany(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("reading the first and last version of %d paths: %w", len(order), err)
	}
	byID := make(map[string]history.File, len(versions))
	for _, version := range versions {
		byID[version.ID] = version
	}

	files := make([]history.File, 0, len(ids))
	for _, path := range order {
		b := bounds[path]
		for _, id := range []string{b.first.ID, b.last.ID} {
			version, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("version %s of %s was listed but not read back", id, path)
			}
			if len(files) > 0 && files[len(files)-1].ID == version.ID {
				continue
			}
			files = append(files, version)
		}
	}
	return files, nil
}

// fileBounds holds the first and last version of one path.
type fileBounds struct {
	first history.FileMetadata
	last  history.FileMetadata
}

// sessionFileBounds finds the first and last version of every path the
// session and its children touched, in the order the paths were first
// seen. Rows arrive ordered by version then created_at, and a strict
// comparison keeps the first row of a path as its first version and the
// earliest-encountered row when two versions tie.
func (app *App) sessionFileBounds(ctx context.Context, sessionID string) (map[string]fileBounds, []string, error) {
	metas, err := app.History.ListBySessionWithChildren(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}

	bounds := make(map[string]fileBounds, len(metas))
	order := make([]string, 0, len(metas))
	for _, m := range metas {
		b, seen := bounds[m.Path]
		if !seen {
			bounds[m.Path] = fileBounds{first: m, last: m}
			order = append(order, m.Path)
			continue
		}
		if m.Version < b.first.Version {
			b.first = m
		}
		if m.Version > b.last.Version {
			b.last = m
		}
		bounds[m.Path] = b
	}
	return bounds, order, nil
}
