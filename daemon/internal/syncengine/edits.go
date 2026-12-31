package syncengine

import (
	"context"
	"database/sql"
	"path"
)

const (
	deleteEdits = `DELETE FROM edits WHERE folder_id = ? AND server_file = ?`

	// Whether nobody has settled the side branch that a row in files is on.
	isOpen = `branch <> '' AND EXISTS (SELECT 1 FROM edits
		WHERE edits.folder_id = files.folder_id AND edits.server_file = files.server_file AND edits.branch = files.branch)`
)

// setEdits saves which versions of a file somebody has to choose from, or that there's nothing to
// choose. That's as new as the news.
func (x index) setEdits(ctx context.Context, tx *sql.Tx, r Remote) error {
	if _, err := tx.ExecContext(ctx, deleteEdits, x.folder, r.FileID); err != nil {
		return err
	}
	if len(r.Branches) == 0 || r.Deleted {
		return nil
	}
	if isClutter(path.Base(r.Path)) {
		if known, err := x.isKnownAs(ctx, tx, r.FileID, 0); err != nil || !known {
			return err // it won't be here
		}
	}
	for _, b := range append([]Branch{{Version: r.VersionID, Device: r.Device}}, r.Branches...) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO edits (folder_id, server_file, branch, version, device) VALUES (?, ?, ?, ?, ?)`,
			x.folder, r.FileID, b.ID, b.Version, b.Device); err != nil {
			return err
		}
	}
	return nil
}
