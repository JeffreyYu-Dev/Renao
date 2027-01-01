package syncengine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"syscall"
	"time"
	"uuid"

	"daemon/internal/chunks"
)

const (
	maxFileSize = 100 << 30 // the server takes no more

	// A batch is what's encrypted and sent before the server is told.
	batchChunks = 100
	batchFiles  = 100
	batchBytes  = 8 << 20

	// maxTries is how often a chunk can fail before its files have to wait.
	maxTries = 5
)

// errChanged means that a file isn't anymore what it was when it was split.
var errChanged = errors.New("the file has changed")

// unreadableError means that one file of an upload can't be read anymore.
type unreadableError struct {
	file int // which one
	err  error
}

func (e *unreadableError) Error() string { return e.err.Error() }
func (e *unreadableError) Unwrap() error { return e.err }

// uploader sends files of one folder. Everything it has to remember is in the table before
// the server hears of it, so it can be stopped at any moment.
type uploader struct {
	*engine
	server  Server
	library uuid.UUID
	keys    chunks.Keys
	lane    *lane
	more    func() // is called when there may be more to do, here or for others

	tries    map[string]int // without any progress, by upload
	progress bool           // since somebody set it to false
	changing map[int64]bool // files that aren't worth another try until the next look
}

func newUploader(e *engine, server Server, library uuid.UUID, keys chunks.Keys, lane *lane) *uploader {
	return &uploader{engine: e, server: server, library: library, keys: keys, lane: lane, more: func() {},
		tries: map[string]int{}, changing: map[int64]bool{}}
}

// start uploads files together. Those that have changed again are left for later. An error
// means that it's worth trying again with resume, or with start if it isn't open yet.
func (u *uploader) start(ctx context.Context, files []row) error {
	upload := openUpload{id: uuid.New().String(), large: u.lane.large}
	var err error
	if upload.files, err = u.splitAll(ctx, files); err != nil {
		return err
	}
	u.step("split")
	if err := u.save(ctx, &upload); err != nil || len(upload.files) == 0 {
		return err
	}
	u.step("saved")
	return u.send(ctx, upload, true)
}

// splitAll splits files into chunks, and leaves out those that needn't or can't be sent.
func (u *uploader) splitAll(ctx context.Context, files []row) (split []openFile, err error) {
	tools, err := u.lane.take(ctx)
	if err != nil {
		return nil, err
	}
	defer u.lane.pass(tools)
	root, err := os.OpenRoot(u.folder.Path)
	if err != nil {
		return nil, u.awayOr(err)
	}
	defer root.Close()
	for _, file := range files {
		contents, err := u.split(ctx, tools, root, file.File)
		switch why := whyNot(err); {
		case err == nil && file.ServerFile != "" && contents.ID == file.ContentID && file.Stat.Executable == file.ServerExecutable:
			if err := u.set(ctx, file, same); err != nil { // it was only touched
				return nil, err
			}
		case err == nil:
			split = append(split, openFile{sentFile{file.File, contents.ID}, file.ServerFile, file.ServerVersion, contents.Chunks})
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !HasMarker(u.folder.Path, u.folder.Marker):
			return nil, errAway
		case errors.Is(err, errChanged):
			u.lookAgain(file.File)
		default:
			slog.Warn("can't read a file", "folder", u.folder.Path, "file", file.Path, "err", err)
			if err := u.set(ctx, file, func(now row) row {
				now.Waiting, now.RetryAt = why, retryAt(why, time.Now())
				return now
			}); err != nil {
				return nil, err
			}
		}
	}
	return split, nil
}

// lookAgain leaves a file alone until it was looked at again.
func (u *uploader) lookAgain(file File) {
	u.changing[file.ID] = true
	u.queue.addFile(file.Path, time.Now())
}

// whyNot returns why a file that can't be read has to wait.
func whyNot(err error) Reason {
	if errors.Is(err, errTooLarge) {
		return TooLarge
	}
	return Unreadable
}

var errTooLarge = errors.New("the file is too large")

// set changes one row, unless the file has changed since.
func (u *uploader) set(ctx context.Context, file row, to func(now row) row) error {
	u.table.Lock()
	defer u.table.Unlock()
	now, there, err := u.index.row(ctx, u.index.db, file.ID)
	if err != nil || !there || !now.isStill(file.File, file.ServerFile, file.ServerVersion) {
		return err
	}
	u.stale = true
	if err := u.index.atOnce(ctx, func(tx *sql.Tx) error {
		return errors.Join(u.index.setRow(ctx, tx, to(now)), u.index.release(ctx, tx, now.ServerFile, now.ID))
	}); err != nil {
		return err
	}
	u.more() // news may have waited for it
	return nil
}

// save keeps an upload in the table. Files that have changed since are left out.
func (u *uploader) save(ctx context.Context, upload *openUpload) error {
	u.table.Lock()
	defer u.table.Unlock()
	return u.index.atOnce(ctx, func(tx *sql.Tx) error {
		var files []openFile
		for _, file := range upload.files {
			now, there, err := u.index.row(ctx, tx, file.File.ID)
			if err != nil {
				return err
			}
			if there && now.isStill(file.File, file.serverFile, file.basedOn) {
				files = append(files, file)
			}
		}
		if upload.files = files; len(files) == 0 {
			return nil
		}
		return u.index.saveUpload(ctx, tx, *upload)
	})
}

// open opens a file to read it. Nothing outside the folder can be opened, wherever links
// lead by now.
func (u *uploader) open(root *os.Root, path string) (*os.File, fs.FileInfo, error) {
	// Without O_NONBLOCK, a pipe that took the file's place would hang.
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, errChanged
	}
	if err != nil {
		// A link that leads out of the folder is an error of its own kind.
		info, now := root.Lstat(path)
		refused, bySystem := errors.AsType[syscall.Errno](now)
		switch {
		case now == nil && info.Mode().IsRegular():
			return nil, nil, err
		case bySystem && refused != syscall.ENOENT && refused != syscall.ENOTDIR:
			return nil, nil, err // such as a closed folder. Another look wouldn't help
		}
		return nil, nil, errChanged
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errChanged
	}
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// split reads a whole file. It has to look the same before and after, or it could be a mix
// of two states.
func (u *uploader) split(ctx context.Context, tools *tools, root *os.Root, file File) (chunks.Contents, error) {
	if file.Stat.Size > maxFileSize {
		return chunks.Contents{}, errTooLarge
	}
	opened, info, err := u.open(root, file.Path)
	if err != nil {
		return chunks.Contents{}, err
	}
	defer opened.Close()
	if statOf(info) != file.Stat {
		return chunks.Contents{}, errChanged
	}
	if tools.splitter == nil {
		if tools.splitter, err = chunks.NewSplitter(); err != nil {
			return chunks.Contents{}, err
		}
	}
	// One byte more than there should be, to notice that it grew.
	contents, err := tools.splitter.Split(&untilDone{ctx, io.LimitReader(opened, file.Stat.Size+1)}, u.keys)
	if err != nil {
		return chunks.Contents{}, err
	}
	if info, err = opened.Stat(); err != nil {
		return chunks.Contents{}, err
	}
	if statOf(info) != file.Stat || contents.Size != file.Stat.Size {
		return chunks.Contents{}, errChanged
	}
	return contents, nil
}

// untilDone stops reading when ctx ends.
type untilDone struct {
	ctx context.Context
	r   io.Reader
}

func (r *untilDone) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// resume carries on with an upload that's in the table.
func (u *uploader) resume(ctx context.Context, id string) error {
	upload, err := u.index.readUpload(ctx, id)
	if err != nil {
		return err
	}
	return u.send(ctx, upload, false)
}

// send sends what's missing, and finishes the upload. isNew means that the server hasn't
// heard of it.
func (u *uploader) send(ctx context.Context, upload openUpload, isNew bool) error {
	p := newParcel(upload)
	defer u.traffic.end(u)
	err := u.try(ctx, p, isNew)
	if errors.Is(err, ErrNotThere) { // it never heard of it, or the upload ran out
		err = u.try(ctx, p, true)
	}
	if errors.Is(err, ErrNotThere) { // then the id is used up
		old := p.ID
		p.ID = uuid.New().String()
		if err := u.index.renameUpload(ctx, old, p.ID); err != nil {
			return err
		}
		err = u.try(ctx, p, true)
	}
	closed, isUnreadable := errors.AsType[*unreadableError](err)
	switch {
	case err == nil:
		delete(u.tries, upload.id)
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, errChanged), isUnreadable:
		if !HasMarker(u.folder.Path, u.folder.Marker) {
			return errAway // so it says nothing about the files
		}
		if isUnreadable {
			// The others go again without it.
			file := upload.files[closed.file].File
			slog.Warn("can't read a file", "folder", u.folder.Path, "file", file.Path, "err", err)
			return u.settle(ctx, p, nil, func(i int) Reason {
				if i == closed.file {
					return Unreadable
				}
				return ""
			})
		}
		for _, file := range upload.files {
			u.lookAgain(file.File)
		}
		return u.settle(ctx, p, nil, func(int) Reason { return "" })
	case errors.Is(err, ErrStorageFull):
		slog.Warn("no room for an upload", "folder", u.folder.Path, "files", len(upload.files), "err", err)
		return u.settle(ctx, p, nil, func(int) Reason { return StorageFull })
	case errors.Is(err, ErrInvalid):
	case errors.Is(err, ErrRefused), errors.Is(err, ErrLinkEnded):
		if u.tries[p.ID]++; u.tries[p.ID] < maxTries {
			return err
		}
	default:
		return u.awayOr(err)
	}
	slog.Error("an upload fails", "folder", u.folder.Path, "upload", p.ID, "files", len(upload.files), "err", err)
	return u.settle(ctx, p, nil, func(int) Reason { return Failing })
}

func (u *uploader) try(ctx context.Context, p *parcel, isNew bool) error {
	var missing []int
	var err error
	if isNew {
		missing, err = u.server.StartUpload(ctx, u.library.String(), p.Upload)
	} else if missing, err = u.server.Missing(ctx, p.ID); err == nil && len(missing) > 0 {
		// The first ones may have arrived just before the daemon stopped.
		n := min(len(missing), batchChunks)
		var first []int
		first, err = u.server.Stored(ctx, p.ID, missing[:n])
		missing = append(first, missing[n:]...)
	}
	if err != nil {
		return err
	}
	u.step("started")
	p.left, p.known = missing, true
	u.traffic.begin(u, p.transfers(u.folder.Path))
	for {
		if len(missing) > 0 && p.asked {
			if err := u.notFinished(ctx, p); err != nil {
				return err
			}
		}
		for len(missing) > 0 {
			n := p.batch(missing)
			failed, err := u.sendBatch(ctx, p, missing[:n])
			if err != nil {
				return err
			}
			missing = missing[n:]
			if p.left = append(failed, missing...); len(failed) > 0 {
				return fmt.Errorf("%w: %d of %d didn't arrive", ErrRefused, len(failed), n)
			}
		}
		if !p.asked {
			if err := u.index.setAsked(ctx, u.index.db, p.ID, true); err != nil {
				return err
			}
			p.asked = true
		}
		var files []Outcome
		if files, missing, err = u.server.FinishUpload(ctx, p.ID); err != nil {
			return err
		}
		p.left = missing
		if len(missing) == 0 {
			if len(files) != len(p.files) {
				return fmt.Errorf("%w: %d answers for %d files", ErrInvalid, len(files), len(p.files))
			}
			for i, file := range p.files {
				u.traffic.add(u, i, file.File.Stat.Size) // whatever was there already
			}
			u.step("finished")
			if err := u.settle(ctx, p, files, nil); err != nil {
				return err
			}
			u.step("settled")
			return nil
		}
	}
}

// notFinished notes that the server didn't finish an upload yet, so no news can be about it.
func (u *uploader) notFinished(ctx context.Context, p *parcel) error {
	u.table.Lock()
	defer u.table.Unlock()
	if err := u.index.atOnce(ctx, func(tx *sql.Tx) error {
		return errors.Join(u.index.setAsked(ctx, tx, p.ID, false), u.index.releaseUnknown(ctx, tx))
	}); err != nil {
		return err
	}
	p.asked = false
	u.more()
	return nil
}

// sendBatch sends some chunks, and returns those that the server can't find afterwards.
func (u *uploader) sendBatch(ctx context.Context, p *parcel, positions []int) (failed []int, err error) {
	tools, err := u.lane.take(ctx)
	if err != nil {
		return nil, err
	}
	defer u.lane.pass(tools)
	bodies, sealed, err := u.seal(tools, p, positions)
	if err != nil {
		return nil, err
	}
	links, err := u.server.Links(ctx, p.ID, sealed)
	if err != nil {
		return nil, err
	}
	u.step("linked")
	errs := make([]error, len(links))
	var sending sync.WaitGroup
	for i, link := range links {
		sending.Go(func() {
			if errs[i] = u.lane.enter(ctx); errs[i] != nil {
				return
			}
			defer u.lane.leave()
			if errs[i] = u.server.Send(ctx, link, bodies[i]); errs[i] == nil {
				piece := p.pieces[positions[i]]
				u.traffic.moved(false, len(bodies[i]))
				u.traffic.add(u, piece.file, piece.bytes)
				u.step("sent")
			}
		})
	}
	sending.Wait()
	var arrived []int
	for i, err := range errs {
		if err == nil {
			arrived = append(arrived, positions[i])
		}
	}
	if len(arrived) > 0 {
		// Even if others failed, so that these never have to be sent again.
		if failed, err = u.server.Stored(ctx, p.ID, arrived); err != nil {
			return nil, err
		}
		u.step("stored")
		if len(failed) < len(arrived) {
			delete(u.tries, p.ID)
			u.progress = true
		}
	}
	// Trouble with the network comes first. It says nothing about the chunks.
	var refused error
	for _, err := range errs {
		switch {
		case errors.Is(err, ErrRefused), errors.Is(err, ErrLinkEnded):
			refused = err
		case err != nil:
			return nil, err
		}
	}
	return failed, refused
}

// seal reads and encrypts chunks. If a file can't be read, the error says which.
func (u *uploader) seal(tools *tools, p *parcel, positions []int) (bodies [][]byte, sealed []Sealed, err error) {
	root, err := os.OpenRoot(u.folder.Path)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	if tools.sealer == nil {
		if tools.sealer, err = chunks.NewSealer(); err != nil {
			return nil, nil, err
		}
	}
	var (
		opened *os.File
		from   = -1 // which file that is
		buffer []byte
	)
	defer func() { opened.Close() }()
	for _, position := range positions {
		piece, chunk := p.pieces[position], p.Chunks[position]
		if piece.file != from {
			opened.Close()
			if opened, _, err = u.open(root, p.files[piece.file].File.Path); err != nil && !errors.Is(err, errChanged) {
				err = &unreadableError{piece.file, err}
			}
			if err != nil {
				return nil, nil, err
			}
			from = piece.file
		}
		if cap(buffer) < chunk.Size {
			buffer = make([]byte, max(chunk.Size, chunks.MinSize))
		}
		data := buffer[:chunk.Size]
		if _, err := opened.ReadAt(data, piece.offset); errors.Is(err, io.EOF) {
			return nil, nil, errChanged
		} else if err != nil {
			return nil, nil, &unreadableError{piece.file, err}
		}
		if u.keys.Name(data) != chunk.Name {
			return nil, nil, errChanged
		}
		body := tools.sealer.Seal(u.keys, u.library, chunk.Name, data)
		bodies = append(bodies, body)
		sealed = append(sealed, Sealed{Chunk: position, Size: int64(len(body)), SHA256: sha256.Sum256(body)})
	}
	return bodies, sealed, nil
}

// settle saves what became of an upload, and forgets it. Without outcomes it didn't work
// out, and why says why each file has to wait, if it does.
func (u *uploader) settle(ctx context.Context, p *parcel, outcomes []Outcome, why func(file int) Reason) error {
	u.table.Lock()
	defer u.table.Unlock()
	arrived := p.arrived()
	err := u.index.atOnce(ctx, func(tx *sql.Tx) error {
		for i, file := range p.files {
			now, there, err := u.index.row(ctx, tx, file.File.ID)
			if err != nil {
				return err
			}
			var answer Outcome
			if outcomes != nil {
				answer = outcomes[i]
			}
			if err := u.answer(ctx, tx, row{File: file.File, ServerFile: file.serverFile}, answer); err != nil {
				return err
			}
			if !there {
				continue
			}
			var reason Reason
			if outcomes == nil {
				reason = why(i)
			} else {
				reason = refusal(answer.Result)
			}
			// The server has a file at this path already, so it's another edit of that one.
			taken := answer.Result == nameTaken && answer.FileID != "" && file.serverFile == ""
			if taken || outcomes != nil && reason == "" {
				twice, err := u.index.isKnownAs(ctx, tx, answer.FileID, now.ID)
				if err != nil {
					return err
				}
				if twice {
					// Two names here that only differ in how an accent is written are one for the
					// server. If both had the same file there, deleting one would delete the other.
					reason, taken = NameTaken, false
				}
			}
			var next row
			switch {
			case answer.Result == gone:
				next = startAgain(now)
			case taken:
				next = pathTaken(file.File, answer.FileID, now)
			case outcomes != nil && reason == "":
				next = accepted(file.sentFile, answer, now)
				err = u.index.finished(ctx, tx, file.File.Path, file.File.Stat.Size, false)
			default:
				next = notSent(file.File, reason, retryAt(reason, time.Now()), now)
				if p.known && next.Waiting != "" {
					next.Kept = arrived[i]
				}
			}
			if err != nil {
				return err
			}
			if next.ID == 0 {
				err = u.index.removeRow(ctx, tx, now.ID)
			} else {
				err = u.index.setRow(ctx, tx, next)
			}
			if err != nil {
				return err
			}
		}
		if err := u.index.removeUpload(ctx, tx, p.ID); err != nil {
			return err
		}
		return u.index.releaseUnknown(ctx, tx)
	})
	if err != nil {
		return err
	}
	u.progress, u.stale = true, true
	u.more()                         // also to download, because news may have waited for the answer
	return u.tell(ctx, u.lane.large) // or its bytes would seem to be left for a moment
}

// refusal returns why a file waits after the server's answer, or nothing if it took that.
func refusal(result string) Reason {
	switch result {
	case committed, branched:
		return ""
	case outdated:
		return Outdated
	case nameTaken:
		return NameTaken
	}
	return Failing // a newer server may have others
}

// parcel is an upload as the server knows it, and where to read its chunks.
type parcel struct {
	Upload
	files  []openFile
	pieces []piece // for each chunk
	asked  bool    // the server was asked to finish it, and may have
	left   []int   // the chunks that it doesn't have
	known  bool    // it said so
}

type piece struct {
	file   int // the first one that has it
	offset int64
	bytes  int64 // of that file, which can have it more than once
}

// arrived returns how many bytes of each file the server has.
func (p *parcel) arrived() []int64 {
	bytes := make([]int64, len(p.files))
	for i, file := range p.files {
		bytes[i] = file.File.Stat.Size
	}
	for _, position := range p.left {
		piece := p.pieces[position]
		bytes[piece.file] -= piece.bytes
	}
	return bytes
}

func (p *parcel) transfers(folder string) []Transfer {
	files := make([]Transfer, len(p.files))
	for i, done := range p.arrived() {
		files[i] = Transfer{Folder: folder, Path: p.files[i].File.Path, Done: done, Total: p.files[i].File.Stat.Size}
	}
	return files
}

func newParcel(u openUpload) *parcel {
	p := &parcel{Upload: Upload{ID: u.id}, files: u.files, asked: u.asked}
	positions := map[chunks.Name]int{}
	for i, file := range u.files {
		next := NewVersion{FileID: file.serverFile, BasedOn: file.basedOn, Size: file.File.Stat.Size, ContentID: file.ContentID,
			ModifiedNS: file.File.Stat.ModifiedNS, Executable: file.File.Stat.Executable}
		if next.FileID == "" {
			next.Path = file.File.Path
		} else {
			next.Side = true // if somebody else was first, the server has both, and nobody has to wait
		}
		var offset int64
		for _, chunk := range file.chunks {
			position, known := positions[chunk.Name]
			if !known {
				position = len(p.Chunks)
				positions[chunk.Name] = position
				p.Chunks, p.pieces = append(p.Chunks, chunk), append(p.pieces, piece{file: i, offset: offset})
			}
			if p.pieces[position].file == i {
				p.pieces[position].bytes += int64(chunk.Size)
			}
			next.Chunks = append(next.Chunks, position)
			offset += int64(chunk.Size)
		}
		p.Files = append(p.Files, next)
	}
	return p
}

// batch returns how many of the missing chunks to send next.
func (p *parcel) batch(missing []int) int {
	size := 0
	for i, position := range missing {
		if size += p.Chunks[position].Size; i > 0 && (i == batchChunks || size > batchBytes) {
			return i
		}
	}
	return len(missing)
}
