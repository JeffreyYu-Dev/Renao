package syncengine

import "daemon/internal/chunks"

// incoming is a file as the server has it, while this computer doesn't.
type incoming struct {
	ID int64
	Remote
	Waiting Reason
	RetryAt int64
	Behind  int64 // the row that's in its way, if one is

	Doing doing
	Put   putting
}

// doing is what's being done on disk right now.
type doing string

const (
	puttingNew  doing = "put"    // a new version goes to its place
	removingOld doing = "old"    // and the one that was there before goes away
	movingFile  doing = "move"   // maybe with another one that has its place
	deleting    doing = "delete" // by way of .renao/incoming
)

// putting is the file that something is being done with. The news may be about a newer
// version by now.
type putting struct {
	Stat       Stat
	Version    string
	Path       string // where it goes
	ContentID  chunks.Name
	Executable bool // as the server has it. Not every drive can keep that
}

// action is what to do about news.
type action int

const (
	toForget   action = iota // both sides agree, or this one is ahead
	toWait                   // for something else to happen first
	toRelabel                // only the row changes
	toMove                   // to the server's path
	toDelete                 // the file here
	toDownload               // and put it in place
)

// decide says what comes next for in. mine is the row with the same file on the server, and
// there is the one at in's path, if they exist. next is mine after a relabel, without an ID
// if the row goes. why is only for a wait.
//
// An edit is never lost: one here that isn't on the server yet goes there first, or waits. And a
// file on a side branch stays as it is until somebody settles that.
func decide(in incoming, mine, there *row) (do action, next row, why Reason) {
	if mine == nil {
		if in.Deleted {
			return toForget, row{}, ""
		}
		return arrive(nil, there)
	}
	// The answer changes the row. If the last one was a refusal, an earlier one may be lost, and
	// then the news tells what it was.
	if mine.Sending || mine.Asked != "" && mine.Waiting == "" {
		return toWait, row{}, Queued
	}
	if mine.ServerVersion == "" { // it's about to go up as an edit of this file, because of its path
		if in.Deleted || spelling(in.Path) != spelling(mine.Path) {
			return toRelabel, row{File: mine.File}, ""
		}
		return toWait, row{}, Queued
	}
	next = *mine
	if mine.Branch != "" && !mine.Open {
		next.Branch = ""
		return toRelabel, next, ""
	}
	if in.Deleted {
		return deletedThere(in, *mine)
	}
	knownAs, moved := mine.Path, mine.MovedFrom != ""
	if moved {
		knownAs = mine.MovedFrom
	}
	if mine.Change != Deleted && spelling(in.Path) != spelling(knownAs) {
		if !moved {
			return toMove, row{}, ""
		}
		// Ours comes last, so it wins.
		if next.MovedFrom = in.Path; spelling(in.Path) == spelling(mine.Path) {
			next.MovedFrom = ""
			if next.Change == Moved {
				next.Change = None
			}
		}
		return toRelabel, next, ""
	}
	switch {
	case mine.Branch != "":
		return toForget, row{}, "" // settling it brings new news
	case in.VersionID == mine.ServerVersion && mine.Change == Deleted:
		return toWait, row{}, Queued // the delete goes first
	case in.VersionID == mine.ServerVersion:
		return toForget, row{}, ""
	case in.ContentID == mine.ContentID && in.Executable == mine.ServerExecutable:
		if next.ServerVersion = in.VersionID; next.Waiting == Outdated {
			next.Waiting, next.RetryAt = "", 0
		}
		return toRelabel, next, ""
	case mine.Change == Deleted:
		return arrive(mine, there) // an edit is worth more than a delete
	case mine.Change != Edited:
		return toDownload, row{}, ""
	case mine.Waiting == "":
		return toWait, row{}, Queued // the upload finds out whether they're the same
	default:
		return toWait, row{}, Outdated
	}
}

// arrive is for a file that isn't here. mine is its row if it was deleted here.
func arrive(mine, there *row) (do action, next row, why Reason) {
	switch {
	case there == nil || mine != nil && there.ID == mine.ID:
		return toDownload, row{}, ""
	case there.Sending || (there.Asked != "" || there.Change != None) && there.Waiting == "":
		return toWait, row{}, Queued // it goes up first. It may be the same file, or make room
	default:
		return toWait, row{}, NameTaken
	}
}

// deletedThere is for a file that the server has deleted.
func deletedThere(in incoming, mine row) (do action, next row, why Reason) {
	switch {
	case mine.Change == Deleted:
		return toRelabel, row{}, ""
	case mine.MovedFrom != "":
		mine.Change, mine.MovedFrom = Added, ""
		return toRelabel, row{File: mine.File}, ""
	case mine.Change != Edited:
		return toDelete, row{}, ""
	case mine.ServerVersion == in.VersionID && mine.ContentID == chunks.Name{}:
		return toForget, row{}, "" // it goes up, and then the file is back
	default:
		// Without contents to compare with, it's sent even if they're the same.
		mine.ServerVersion, mine.ContentID, mine.ServerExecutable = in.VersionID, chunks.Name{}, in.Executable
		mine.Waiting, mine.RetryAt = "", 0
		return toRelabel, mine, ""
	}
}
