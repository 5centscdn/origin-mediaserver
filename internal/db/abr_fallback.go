package db

import "context"

// ABRFallbackGroup is a manual ABR group with a fallback source stream
// (schema v18), as internal/abrfallback needs it.
type ABRFallbackGroup struct {
	ID       string
	App      string // the group's application
	Name     string // the group's playback name (abr_groups.stream_name)
	Fallback string // source stream in App
	Tracks   []ABRFallbackTrack
}

// ABRFallbackTrack is one track of the group: an exact stream name or a
// pattern ("stream%i", "cam_*").
type ABRFallbackTrack struct {
	App    string
	Stream string
}

// ListABRFallbackGroups returns every ABR group that has a fallback
// source, with its tracks. One query: the pool has a single connection.
func (db *DB) ListABRFallbackGroups(ctx context.Context) ([]ABRFallbackGroup, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT g.id, g.app_name, g.stream_name, g.fallback_stream,
		       COALESCE(v.src_app_name, ''), COALESCE(v.stream_name, '')
		FROM abr_groups g
		LEFT JOIN abr_variants v ON v.group_id = g.id
		WHERE g.fallback_stream != ''
		ORDER BY g.id, v.sort_order`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ABRFallbackGroup
	for rows.Next() {
		var g ABRFallbackGroup
		var t ABRFallbackTrack
		if err := rows.Scan(&g.ID, &g.App, &g.Name, &g.Fallback, &t.App, &t.Stream); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != g.ID {
			out = append(out, g)
		}
		if t.Stream != "" {
			if t.App == "" {
				t.App = g.App
			}
			last := &out[len(out)-1]
			last.Tracks = append(last.Tracks, t)
		}
	}
	return out, rows.Err()
}

// ABRGroupFallback returns the fallback source of the manual group served
// at app/name, or "" (none, or no such group).
func (db *DB) ABRGroupFallback(ctx context.Context, app, name string) string {
	var f string
	_ = db.QueryRowContext(ctx,
		`SELECT fallback_stream FROM abr_groups WHERE app_name = ? AND stream_name = ? LIMIT 1`,
		app, name).Scan(&f)
	return f
}
