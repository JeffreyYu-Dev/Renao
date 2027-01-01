package syncengine

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
)

var (
	// ErrNoDir means that a path isn't a folder here, and that none is on its way.
	ErrNoDir = errors.New("there's no such folder")
	// ErrAway means that a folder that syncs isn't there, such as on a drive that isn't connected.
	ErrAway = errors.New("the folder isn't there right now")
	// ErrNotAllowed means that the disk doesn't let the daemon read or write somewhere.
	ErrNotAllowed = errors.New("the folder can't be opened here")
)

// FileState is how a file here compares with the server's.
type FileState int

const (
	Synced FileState = iota
	ToUpload
	ToDownload
	Waits // it can't be uploaded or downloaded for now
	TwoEdits
)

// Totals counts files in a folder, at any depth.
type Totals struct {
	Files      int // here
	Size       int64
	ModifiedNS int64 // of the latest file, or 0
	ToUpload   int   // with those that wait
	ToDownload int   // that are newer on the server, or aren't here yet
	Waiting    int
}

func (t Totals) plus(other Totals) Totals {
	return Totals{t.Files + other.Files, t.Size + other.Size, max(t.ModifiedNS, other.ModifiedNS),
		t.ToUpload + other.ToUpload, t.ToDownload + other.ToDownload, t.Waiting + other.Waiting}
}

// Entry is a file or folder, as somebody sees it who opens the one it's in.
type Entry struct {
	Name string
	Dir  bool
	Here bool // or it's still to come from the server

	// Only for files.
	Size, ModifiedNS int64
	State            FileState
	Waiting          Reason // if it waits

	In Totals // only for folders
}

const (
	isWaitingHere = `(waiting <> '' AND change <> 'none' OR ` + hasTwoEdits + `)`
	// A file in ?2 itself has no folder below that. length counts letters, and so does substr.
	selectTotals = `
		SELECT CASE instr(rest, '/') WHEN 0 THEN rest ELSE substr(rest, 1, instr(rest, '/') - 1) END AS sub,
			count(*), sum(size), max(modified_ns), sum(changed), sum(waits)
		FROM (
			SELECT '' AS rest, size, modified_ns, change <> 'none' AS changed, ` + isWaitingHere + ` AS waits
				FROM files WHERE folder_id = ?1 AND dir = ?2 AND change <> 'deleted'
			UNION ALL
			SELECT substr(dir, length(?5) + 1), size, modified_ns, change <> 'none', ` + isWaitingHere + `
				FROM files WHERE folder_id = ?1 AND dir >= ?3 AND dir < ?4 AND change <> 'deleted'
		) GROUP BY sub`
	selectNewsTotals = `
		SELECT CASE instr(rest, '/') WHEN 0 THEN rest ELSE substr(rest, 1, instr(rest, '/') - 1) END AS sub, count(*), sum(stuck)
		FROM (
			SELECT '' AS rest, ` + isStuck + ` AS stuck FROM incoming WHERE folder_id = ?1 AND deleted = 0 AND dir = ?2
			UNION ALL
			SELECT substr(dir, length(?5) + 1), ` + isStuck + `
				FROM incoming WHERE folder_id = ?1 AND deleted = 0 AND dir >= ?3 AND dir < ?4
		) GROUP BY sub`

	// News about what's in a folder, or for it.
	isNewsFor = `deleted = 0 AND (dir = ? OR server_file IN
		(SELECT server_file FROM files WHERE folder_id = ? AND dir = ? AND server_file <> ''))`
)

// totals counts what's in dir by the folder directly in it that it's in. What's in dir itself has no name.
func (x index) totals(ctx context.Context, dir string) (map[string]Totals, error) {
	from, to := below(dir)
	inside := ""
	if dir != "" {
		inside = dir + "/"
	}
	all := map[string]Totals{}
	err := x.each(ctx, selectTotals, []any{x.folder, dir, from, to, inside}, func(scan func(...any) error) error {
		var name string
		var t Totals
		err := scan(&name, &t.Files, &t.Size, &t.ModifiedNS, &t.ToUpload, &t.Waiting)
		all[name] = t
		return err
	})
	if err != nil {
		return nil, err
	}
	err = x.each(ctx, selectNewsTotals, []any{x.folder, dir, from, to, inside}, func(scan func(...any) error) error {
		var name string
		var t Totals
		err := scan(&name, &t.ToDownload, &t.Waiting)
		all[name] = all[name].plus(t)
		return err
	})
	return all, err
}

func (x index) each(ctx context.Context, query string, args []any, row func(scan func(...any) error) error) error {
	rows, err := x.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Totals counts everything in the folder at path.
func (g *Group) Totals(ctx context.Context, path string) (Totals, error) {
	h, inside, err := g.historian(path)
	if err != nil {
		return Totals{}, err
	}
	all, err := h.index.totals(ctx, inside)
	sum := Totals{}
	for _, t := range all {
		sum = sum.plus(t)
	}
	return sum, err
}

// List calls each with what's directly in the folder at path, some at a time and in no order: what's on disk,
// and what's still to come.
func (g *Group) List(ctx context.Context, path string, each func([]Entry) error) error {
	h, inside, err := g.historian(path)
	if err != nil {
		return err
	}
	entries, err := h.list(ctx, inside)
	if err != nil {
		return err
	}
	for some := range slices.Chunk(entries, changesAtOnce) {
		if err := each(some); err != nil {
			return err
		}
	}
	return nil
}

func (h historian) list(ctx context.Context, dir string) ([]Entry, error) {
	if !HasMarker(h.folder.Path, h.folder.Marker) {
		return nil, ErrAway
	}
	w, err := newWalk(ctx, looker{root: h.folder.Path}, nil)
	if err != nil {
		return nil, ErrAway
	}
	found := listing{}
	real, there := w.find(dir)
	if there {
		dir = real
		switch found, _, err = w.read(dir); {
		case errors.Is(err, fs.ErrNotExist):
			there = false
		case errors.Is(err, fs.ErrPermission):
			return nil, ErrNotAllowed
		case err != nil:
			return nil, err
		}
	}
	// The disk says what there is, and the table how it's going. If they don't agree, the table is about to
	// hear of it.
	in, err := h.index.totals(ctx, dir)
	if err != nil {
		return nil, err
	}
	rows, err := h.index.rows(ctx, `dir = ? AND change <> 'deleted'`, dir)
	if err != nil {
		return nil, err
	}
	apart, err := h.index.versionsOf(ctx, rows)
	if err != nil {
		return nil, err
	}
	news, err := h.index.incoming(ctx, h.index.db, isNewsFor, dir, h.folder.ID, dir)
	if err != nil {
		return nil, err
	}
	if !there && len(news) == 0 && len(in) == 0 {
		return nil, ErrNoDir
	}
	byName, byServer := map[string]row{}, map[string]string{}
	for _, r := range rows {
		byName[path.Base(r.Path)] = r
		if r.ServerFile != "" {
			byServer[r.ServerFile] = path.Base(r.Path)
		}
	}
	entries := map[string]Entry{}
	for name, e := range found.entries {
		if e.dir {
			entries[name] = Entry{Name: name, Dir: true, Here: true, In: in[name]}
			continue
		}
		r, known := byName[name]
		one := Entry{Name: name, Here: true, Size: e.stat.Size, ModifiedNS: e.stat.ModifiedNS}
		switch {
		case known && len(apart[r.ServerFile]) > 0:
			one.State = TwoEdits
		case known && r.Waiting != "" && r.Change != None:
			one.State, one.Waiting = Waits, r.Waiting
		case !known || r.Change != None || r.Stat != e.stat:
			one.State = ToUpload
		}
		entries[name] = one
	}
	for _, n := range news {
		state, why := ToDownload, Reason("")
		if slices.Contains([]Reason{NameTaken, NoRoom, Unwritable, Failing}, n.Waiting) {
			state, why = Waits, n.Waiting
		}
		if here, ok := entries[byServer[n.FileID]]; ok && !here.Dir {
			if here.State == Synced {
				here.State, here.Waiting = state, why
				entries[here.Name] = here
			}
			continue
		}
		name := path.Base(n.Path)
		if _, taken := entries[name]; !taken && parent(n.Path) == dir {
			entries[name] = Entry{Name: name, Size: n.Size, ModifiedNS: n.ModifiedNS, State: state, Waiting: why}
		}
	}
	for name, t := range in {
		if _, listed := entries[name]; name != "" && !listed && t.ToDownload > 0 {
			entries[name] = Entry{Name: name, Dir: true, In: Totals{ToDownload: t.ToDownload, Waiting: t.Waiting}}
		}
	}
	return slices.Collect(maps.Values(entries)), nil
}
