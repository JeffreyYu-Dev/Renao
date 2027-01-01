package syncengine

import (
	"time"

	"daemon/internal/chunks"
)

// Reason is why a file can't be uploaded or downloaded for now. It's empty if it can.
type Reason string

const (
	Outdated   Reason = "outdated"   // the file was changed on another computer first
	NameTaken  Reason = "name_taken" // another file has that name on the other side
	Unreadable Reason = "unreadable"
	TooLarge   Reason = "too_large"
	Failing    Reason = "failing" // the server or the bucket doesn't accept it, or doesn't have it

	// Only for uploads.
	StorageFull Reason = "storage_full" // the account has no room for it

	// Only for downloads.
	Queued     Reason = "queued"  // something else comes first
	NoRoom     Reason = "no_room" // on this computer's disk
	Unwritable Reason = "unwritable"
)

// tryAgain is how long a file waits if something else than an edit may help.
const tryAgain = time.Hour

// retryAt returns when to try a file again that waits for this reason, or 0 if only a change
// to the file can help.
func retryAt(why Reason, now time.Time) int64 {
	switch why {
	case Outdated, NameTaken, Unreadable, Failing, StorageFull, NoRoom, Unwritable:
		return now.Add(tryAgain).Unix()
	default:
		return 0
	}
}

// row is a file with what the server has of it.
type row struct {
	File
	// A new file whose path the server has already is an edit of that file, so it has a ServerFile
	// without a ServerVersion.
	ServerFile, ServerVersion string
	Branch                    string // the side branch that ServerVersion is on, or empty
	Open                      bool   // and nobody has settled that yet. It's only read, and never saved
	ServerExecutable          bool
	ContentID                 chunks.Name // what's in that version
	Asked                     Change      // Moved or Deleted, while the server's answer isn't known
	Waiting                   Reason
	RetryAt                   int64
	Kept                      int64 // how much of it the server has already, once an upload was given up
}

// isStill says whether nothing happened to a file since it was read from the table: not
// here, not on the server, and there's no answer on its way that will change it.
func (r row) isStill(file File, serverFile, serverVersion string) bool {
	return r.File == file && r.ServerFile == serverFile && r.ServerVersion == serverVersion && r.Asked == ""
}

// sentFile is a file as it was when it was split.
type sentFile struct {
	File      File
	ContentID chunks.Name
}

// accepted returns the row after the server took sent. The file may have changed since.
func accepted(sent sentFile, o Outcome, now row) row {
	now.Sending, now.Waiting, now.RetryAt, now.Kept = false, "", 0, 0
	now.ServerFile, now.ServerVersion, now.Branch, now.Open = o.FileID, o.VersionID, o.Branch, false
	now.ServerExecutable, now.ContentID = sent.File.Stat.Executable, sent.ContentID
	if now.MovedFrom = sent.File.Path; now.MovedFrom == now.Path {
		now.MovedFrom = ""
	}
	switch {
	case now.Change == Deleted:
	case now.Stat != sent.File.Stat:
		now.Change = Edited
	case now.MovedFrom != "":
		now.Change = Moved
	default:
		now.Change = None
	}
	return now
}

// notSent returns the row after an upload of sent didn't work out. why is a reason to wait,
// or empty. It returns no row if there's nothing left of the file.
func notSent(sent File, why Reason, retry int64, now row) row {
	now.Sending, now.Waiting, now.RetryAt = false, "", 0
	if now.ServerVersion == "" { // so it's as new as before
		if now.Change == Deleted {
			return row{}
		}
		if now.Change, now.MovedFrom = Added, ""; now.Path != sent.Path {
			now.ServerFile = "" // it was only an edit of that one because of its path
		}
	}
	if now.Change != Deleted && now.Path == sent.Path && now.Stat == sent.Stat {
		now.Waiting, now.RetryAt = why, retry
	}
	return now
}

// pathTaken returns the row after a new file wasn't taken, because the server has file at that path.
// So these are two edits of that one, and it goes up as such.
func pathTaken(sent File, file string, now row) row {
	if now = notSent(sent, "", 0, now); now.ID != 0 && now.Path == sent.Path {
		now.ServerFile = file
	}
	return now
}

// startAgain returns the row after the server said that nothing is left of the file there. So it's a new
// one. It returns no row if it's deleted here too.
func startAgain(now row) row {
	if now.Change == Deleted {
		return row{}
	}
	now.Change, now.MovedFrom, now.Sending = Added, "", false
	return row{File: now.File}
}

// same returns the row of a file whose contents turned out to be what the server has.
func same(now row) row {
	now.Waiting, now.RetryAt, now.Kept = "", 0, 0
	if now.Change = None; now.MovedFrom != "" {
		now.Change = Moved
	}
	return now
}

// applied returns the row after the server answered to a move or a delete. sent is how the
// row was before that. It returns no row if the file is gone on both sides.
func applied(sent row, o Outcome, retry int64, now row) row {
	// Asked before that, and never answered. A refusal says nothing about it.
	now.Asked = sent.Asked
	switch {
	case o.Result == committed && sent.Change == Deleted && now.Change == Deleted:
		return row{}
	case o.Result == committed && sent.Change == Deleted,
		o.Result == outdated && sent.Change != Deleted:
		// The server has deleted it, or a move wouldn't be outdated, and it's still here or back. So
		// it's a new one, as it would be a moment later.
		return startAgain(now)
	case o.Result != committed:
		if now.File == sent.File {
			now.Waiting, now.RetryAt = refusal(o.Result), retry
		}
		return now
	}
	now.Asked = ""
	if now.MovedFrom = sent.Path; now.MovedFrom == now.Path {
		now.MovedFrom = ""
	}
	if now.Change == None || now.Change == Moved {
		now = same(now)
	}
	return now
}
