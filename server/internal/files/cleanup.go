package files

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	oldVersionsLast = 30 * 24 * time.Hour // all of them. After that, the last one of each day stays
	trashLasts      = 7 * 24 * time.Hour  // so that a backup of the database from then still works

	// A run that would remove more than both of these from a library looks like a bug.
	usualChunks  = 1000
	usualPercent = 20

	cleanupLock = 7_236_002 // stops two servers from cleaning up at once

	// How much is done in one transaction. The library is locked for that long.
	uploadsAtOnce = 100
	filesAtOnce   = 100
	chunksAtOnce  = 1000

	deletesAtOnce = 16 // in the bucket
)

// Remover deletes objects from the bucket. bucket.Remover is one.
type Remover interface {
	Delete(ctx context.Context, object uuid.UUID) error
}

// Cleaner removes what nobody can get back anymore. It can be stopped at any moment: each step is whole, and the
// next run goes on from there.
type Cleaner struct {
	db     *pgxpool.Pool
	bucket Remover

	// For tests.
	ahead time.Duration           // how far its clock is ahead
	step  func(what string) error // after each step. An error stops it
}

// NewCleaner returns a Cleaner. If bucket is nil, everything else is done, and objects wait in bucket_trash.
func NewCleaner(db *pgxpool.Pool, bucket Remover) *Cleaner {
	return &Cleaner{db: db, bucket: bucket, step: func(string) error { return nil }}
}

// Run cleans up once, unless another server is doing that. Trouble with one library doesn't stop the others.
func (c *Cleaner) Run(ctx context.Context) (err error) {
	conn, err := c.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Release()
	// With the schema, because tests have one each.
	const key = `($1, hashtext(current_schema()))`
	var first bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock`+key, cleanupLock).Scan(&first); err != nil || !first {
		return err
	}
	defer func() {
		// Otherwise the connection would keep the lock.
		if _, failed := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock`+key, cleanupLock); failed != nil {
			err = errors.Join(err, failed, conn.Conn().Close(context.WithoutCancel(ctx)))
		}
	}()

	// The database's clock, because it's also the one that wrote all times.
	var now time.Time
	if err := conn.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return err
	}
	now = now.Add(c.ahead)
	rows, err := conn.Query(ctx, `SELECT id FROM libraries ORDER BY id`)
	if err != nil {
		return err
	}
	libraries, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range libraries {
		if err := c.library(ctx, id, now); err != nil {
			errs = append(errs, fmt.Errorf("library %s: %w", id, err))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err := c.emptyTrash(ctx, now); err != nil {
		errs = append(errs, fmt.Errorf("bucket: %w", err))
	}
	return errors.Join(errs...)
}

func (c *Cleaner) library(ctx context.Context, library uuid.UUID, now time.Time) error {
	old, err := c.withOldVersions(ctx, library, now)
	if err != nil {
		return fmt.Errorf("find old versions: %w", err)
	}
	// First, so that nothing at all is lost if this is a bug.
	fine, confirmed, err := c.isUsual(ctx, library, old, now)
	if err != nil {
		return fmt.Errorf("count what would go: %w", err)
	}
	if !fine {
		return nil
	}
	if err := c.endUploads(ctx, library, now); err != nil {
		return fmt.Errorf("remove uploads: %w", err)
	}
	for ; len(old) > 0; old = old[min(len(old), filesAtOnce):] {
		if err := c.removeVersions(ctx, library, old[:min(len(old), filesAtOnce)], now); err != nil {
			return fmt.Errorf("remove old versions: %w", err)
		}
	}
	if err := c.removeDeleted(ctx, library, now); err != nil {
		return fmt.Errorf("remove deleted files: %w", err)
	}
	if err := c.trashChunks(ctx, library, now); err != nil {
		return fmt.Errorf("remove chunks: %w", err)
	}
	if confirmed {
		_, err = c.db.Exec(ctx, `UPDATE libraries SET cleanup_confirmed = false WHERE id = $1`, library)
	}
	return err
}

// locked does something about a library while nobody else can change it, and then counts as a step.
func (c *Cleaner) locked(ctx context.Context, what string, library uuid.UUID, do func(tx pgx.Tx) error) error {
	if err := pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM libraries WHERE id = $1 FOR NO KEY UPDATE`, library); err != nil {
			return err
		}
		return do(tx)
	}); err != nil {
		return err
	}
	return c.step(what)
}

// withOldVersions returns the files that aren't deleted and have a version that may go. A version that goes has a
// later one from the same day, see prune.
func (c *Cleaner) withOldVersions(ctx context.Context, library uuid.UUID, now time.Time) ([]uuid.UUID, error) {
	rows, err := c.db.Query(ctx, `
		SELECT id FROM files WHERE library_id = $1 AND deleted_at IS NULL AND EXISTS (
			SELECT 1 FROM versions v WHERE v.file_id = files.id AND v.replaced_at < $2 AND v.title IS NULL AND v.tag IS NULL AND EXISTS (
				SELECT 1 FROM versions later WHERE later.file_id = v.file_id AND later.number > v.number
					AND (later.created_at AT TIME ZONE 'UTC')::date = (v.created_at AT TIME ZONE 'UTC')::date))
		ORDER BY id`, library, now.Add(-oldVersionsLast))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// versionsOf returns all versions of these files that aren't deleted, by number.
func versionsOf(ctx context.Context, db queryer, files []uuid.UUID) (map[uuid.UUID][]oldVersion, error) {
	rows, err := db.Query(ctx, `
		SELECT v.file_id, v.id, v.parent_id, v.merged_id, v.number, v.created_at, v.replaced_at,
			v.id = f.version_id OR v.title IS NOT NULL OR v.tag IS NOT NULL OR EXISTS (SELECT 1 FROM side_branches WHERE version_id = v.id)
		FROM versions v JOIN files f ON f.id = v.file_id
		WHERE v.file_id = ANY ($1) AND f.deleted_at IS NULL ORDER BY v.file_id, v.number`, files)
	if err != nil {
		return nil, err
	}
	versions := map[uuid.UUID][]oldVersion{}
	var file uuid.UUID
	var v oldVersion
	var parent, merged *uuid.UUID
	var replaced *time.Time
	_, err = pgx.ForEachRow(rows, []any{&file, &v.id, &parent, &merged, &v.number, &v.made, &replaced, &v.needed}, func() error {
		one := v
		if one.parent, one.merged = orNil(parent), orNil(merged); replaced != nil {
			one.replaced = *replaced
		}
		versions[file] = append(versions[file], one)
		return nil
	})
	return versions, err
}

// isUsual counts the chunks that nothing would need after this run. If that's too many, it says so in the log, and
// the library waits until somebody confirms it.
func (c *Cleaner) isUsual(ctx context.Context, library uuid.UUID, old []uuid.UUID, now time.Time) (fine, confirmed bool, err error) {
	gone := []uuid.UUID{}
	for ; len(old) > 0; old = old[min(len(old), filesAtOnce):] {
		files, err := versionsOf(ctx, c.db, old[:min(len(old), filesAtOnce)])
		if err != nil {
			return false, false, err
		}
		for _, versions := range files {
			gone = append(gone, ids(prune(versions, now.Add(-oldVersionsLast)))...)
		}
	}
	var all, unused int
	if err := c.db.QueryRow(ctx, `
		WITH gone AS MATERIALIZED (
			SELECT unnest($2::uuid[]) AS id
			UNION ALL SELECT v.id FROM versions v JOIN files f ON f.id = v.file_id WHERE f.library_id = $1 AND f.deleted_at <= $3
		), used AS (
			SELECT chunk FROM version_chunks WHERE library_id = $1 AND NOT EXISTS (SELECT 1 FROM gone WHERE gone.id = version_id)
			UNION SELECT chunk FROM upload_chunks JOIN uploads ON uploads.id = upload_id WHERE upload_chunks.library_id = $1 AND expires_at > $4
		)
		SELECT count(*), count(*) FILTER (WHERE used.chunk IS NULL), (SELECT cleanup_confirmed FROM libraries WHERE id = $1)
		FROM chunks LEFT JOIN used ON used.chunk = name WHERE library_id = $1`,
		library, gone, now.Add(-deletedLasts), now).Scan(&all, &unused, &confirmed); err != nil {
		return false, false, err
	}
	if unused > usualChunks && unused*100 > all*usualPercent && !confirmed {
		slog.Error("cleaning up would remove a large part of a library, so it waits. If that's right, set libraries.cleanup_confirmed",
			"library", library, "chunks", unused, "of", all, "versions", len(gone))
		return false, false, nil
	}
	return true, confirmed, nil
}

// endUploads removes the uploads that ran out, finished or not. Their chunks stay for now.
func (c *Cleaner) endUploads(ctx context.Context, library uuid.UUID, now time.Time) error {
	for more := true; more; {
		if err := c.locked(ctx, "uploads", library, func(tx pgx.Tx) error {
			done, err := tx.Exec(ctx, `
				DELETE FROM uploads WHERE id IN (SELECT id FROM uploads WHERE library_id = $1 AND expires_at <= $2 LIMIT $3)`,
				library, now, uploadsAtOnce)
			more = done.RowsAffected() == uploadsAtOnce
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// removeVersions removes the old versions of some files, and joins what's before them with what's after.
func (c *Cleaner) removeVersions(ctx context.Context, library uuid.UUID, files []uuid.UUID, now time.Time) error {
	return c.locked(ctx, "versions", library, func(tx pgx.Tx) error {
		// Again, because now nobody can change them.
		all, err := versionsOf(ctx, tx, files)
		if err != nil {
			return err
		}
		var gone, changed []uuid.UUID
		var parents, merged []*uuid.UUID
		for _, versions := range all {
			old := prune(versions, now.Add(-oldVersionsLast))
			gone = append(gone, ids(old)...)
			for _, v := range rejoin(versions, old) {
				changed, parents, merged = append(changed, v.id), append(parents, orNone(v.parent)), append(merged, orNone(v.merged))
			}
		}
		if len(gone) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE versions SET parent_id = new.parent, merged_id = new.merged
			FROM unnest($1::uuid[], $2::uuid[], $3::uuid[]) AS new (id, parent, merged) WHERE versions.id = new.id`, changed, parents, merged); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM versions WHERE id = ANY ($1)`, gone)
		return err
	})
}

// removeDeleted removes everything about files that were deleted long ago, but for their ids. A computer that was
// off for months still has to learn that they're deleted.
func (c *Cleaner) removeDeleted(ctx context.Context, library uuid.UUID, now time.Time) error {
	for more := true; more; {
		if err := c.locked(ctx, "deleted files", library, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
				SELECT id FROM files WHERE library_id = $1 AND deleted_at <= $2 AND path IS NOT NULL LIMIT $3`,
				library, now.Add(-deletedLasts), filesAtOnce)
			if err != nil {
				return err
			}
			files, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			more = len(files) == filesAtOnce
			if err != nil || len(files) == 0 {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM versions WHERE file_id = ANY ($1)`, files); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE files SET path = NULL, path_key = NULL WHERE id = ANY ($1)`, files)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

const isUnused = `
	NOT EXISTS (SELECT 1 FROM version_chunks v WHERE v.library_id = chunks.library_id AND v.chunk = chunks.name)
	AND NOT EXISTS (SELECT 1 FROM upload_chunks u WHERE u.library_id = chunks.library_id AND u.chunk = chunks.name)`

// trashChunks moves the chunks that nothing uses to bucket_trash.
//
// An upload can start at any moment, because that doesn't lock the library. So the chunks are locked first. Then
// no upload can begin to refer to them, and a second look finds those that did just before.
func (c *Cleaner) trashChunks(ctx context.Context, library uuid.UUID, now time.Time) error {
	after := []byte{}
	for more := true; more; {
		if err := c.locked(ctx, "chunks", library, func(tx pgx.Tx) error {
			// Whoever has one locked is starting an upload with it.
			rows, err := tx.Query(ctx, `
				SELECT name FROM chunks WHERE library_id = $1 AND name > $2 AND `+isUnused+`
				ORDER BY name LIMIT $3 FOR UPDATE SKIP LOCKED`, library, after, chunksAtOnce)
			if err != nil {
				return err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if more = len(names) == chunksAtOnce; err != nil || len(names) == 0 {
				return err
			}
			after = names[len(names)-1]
			_, err = tx.Exec(ctx, `
				WITH gone AS (
					DELETE FROM chunks WHERE library_id = $1 AND name = ANY ($2) AND `+isUnused+` RETURNING object_key, stored_size, stored_at
				), trashed AS (
					INSERT INTO bucket_trash (object_key, trashed_at) SELECT object_key, $3 FROM gone
				)
				UPDATE libraries SET stored_bytes = stored_bytes - (SELECT coalesce(sum(stored_size), 0) FROM gone WHERE stored_at IS NOT NULL)
				WHERE id = $1`, library, names, now)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// emptyTrash deletes objects from the bucket that were in the trash for long enough. Their rows go after that, so
// it's tried again if anything fails.
func (c *Cleaner) emptyTrash(ctx context.Context, now time.Time) error {
	if c.bucket == nil {
		return nil
	}
	for {
		// A chunk's object is never in the trash. But if that were wrong, this is the last chance to notice.
		rows, err := c.db.Query(ctx, `
			SELECT object_key FROM bucket_trash WHERE trashed_at <= $1
				AND NOT EXISTS (SELECT 1 FROM chunks WHERE chunks.object_key = bucket_trash.object_key)
			ORDER BY trashed_at LIMIT $2`, now.Add(-trashLasts), chunksAtOnce)
		if err != nil {
			return err
		}
		objects, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil || len(objects) == 0 {
			return err
		}
		deleted, failed := c.deleteAll(ctx, objects)
		if err := c.step("bucket"); err != nil {
			return err
		}
		if _, err := c.db.Exec(ctx, `DELETE FROM bucket_trash WHERE object_key = ANY ($1)`, deleted); err != nil {
			return err
		}
		if err := c.step("trash"); err != nil || failed != nil {
			return errors.Join(err, failed)
		}
	}
}

// deleteAll deletes objects, some at a time, and returns those that worked and the first error.
func (c *Cleaner) deleteAll(ctx context.Context, objects []uuid.UUID) (deleted []uuid.UUID, failed error) {
	var mu sync.Mutex
	var deleting sync.WaitGroup
	turns := make(chan struct{}, deletesAtOnce)
	for _, object := range objects {
		turns <- struct{}{}
		mu.Lock()
		stop := failed != nil
		mu.Unlock()
		if stop {
			<-turns
			break
		}
		deleting.Go(func() {
			defer func() { <-turns }()
			err := c.bucket.Delete(ctx, object)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				deleted = append(deleted, object)
			} else if failed == nil {
				failed = err
			}
		})
	}
	deleting.Wait()
	return deleted, failed
}
