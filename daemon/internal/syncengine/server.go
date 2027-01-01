package syncengine

import (
	"context"
	"errors"
	"time"

	"daemon/internal/chunks"
)

var (
	// ErrNotThere means the server has no such upload or library. An upload runs out.
	ErrNotThere = errors.New("the server doesn't have it")
	// ErrInvalid means the server will never accept what was sent.
	ErrInvalid = errors.New("the server doesn't accept this")
	// ErrLinkEnded means that the bucket doesn't accept a link, or not anymore.
	ErrLinkEnded = errors.New("the bucket doesn't accept the link")
	// ErrRefused means that the bucket doesn't accept a chunk.
	ErrRefused = errors.New("the bucket doesn't accept the chunk")
	// ErrStorageFull means that the account has no room for an upload.
	ErrStorageFull = errors.New("the storage is full")
)

// Upload is one large file, or many small ones.
type Upload struct {
	ID     string
	Chunks []chunks.Chunk // each one once
	Files  []NewVersion
}

// NewVersion is what a file should become.
type NewVersion struct {
	FileID, BasedOn string // empty for a new file. BasedOn also if no version of the file was ever here
	Path            string // only for a new file
	Size            int64
	ContentID       chunks.Name
	ModifiedNS      int64
	Executable      bool
	Chunks          []int // positions in the upload's chunks
	Side            bool  // make it a side branch if it's outdated. Only then can an edit do without BasedOn
}

// Sealed says what an encrypted chunk is like.
type Sealed struct {
	Chunk  int // its position in the upload
	Size   int64
	SHA256 [32]byte
}

// Link is where one sealed chunk can be sent to, or fetched from. Never log it.
type Link struct {
	URL     string
	Headers map[string]string
}

// FileChange moves or deletes a file.
type FileChange struct {
	FileID, BasedOn string
	Path            string // where it is now. Empty if it's deleted
	Deleted         bool
	Branch          string // the side branch that a deleted file was on, or empty
}

// Settling says which version of a file wins.
type Settling struct {
	FileID   string
	Keep     string // one of Seen. Empty if they become separate files
	Separate bool   // each side branch becomes a file beside it
	// Seen is what there was to choose from: the newest version of the main line and of each side branch.
	Seen []string
}

// What the server says about a change.
const (
	committed = "committed"
	outdated  = "outdated"   // the file was changed on another computer first
	nameTaken = "name_taken" // another file has that name
	branched  = "branched"   // the file was changed on another computer first, so it's on a side branch
	gone      = "gone"       // the file was deleted so long ago that nothing is left of it
)

// Outcome is the server's answer to a change. A refusal has no ids, but if a new file's exact path is
// taken, FileID and Change say by which one.
type Outcome struct {
	Result            string
	FileID, VersionID string // the newest version, on its side branch if it's branched
	Number            int
	// Change is the library's number when the file last changed. 0 if the server doesn't say.
	Change int64
	Branch string // the side branch, if it's branched
}

// Remote is a file as the server has it now.
type Remote struct {
	Change                  int64 // the library's number when it last changed
	FileID, VersionID, Path string
	Size, ModifiedNS        int64
	ContentID               chunks.Name
	Executable, Deleted     bool
	Device                  string   // where its newest version was made
	Branches                []Branch // the oldest first
}

// Branch is an edit of a file that came second. It's beside the main line until somebody settles it.
type Branch struct {
	ID, Version string // the newest on it
	Device      string // where it was made
}

// FileVersion is what a file was at one moment.
type FileVersion struct {
	ID         string
	Number     int
	Size       int64
	CreatedAt  time.Time
	Device     string // where it was made
	Title, Tag string
	Newest     bool   // on the main line
	Branch     string // the open side branch that it's the newest of, or empty
	Parent     string // the id of the one that it was made from, or empty
	Merged     string // the id of the one from a side branch that it brought in, or empty
	Here       bool   // it's what the file on this computer is, or was before it was edited here
}

// DeletedFile is one that can still be brought back.
type DeletedFile struct {
	ID, Path          string
	Size              int64
	DeletedAt, GoneAt time.Time
	Change            int64 // the library's number when it was deleted
}

const (
	maxListed  = 1000 // files or versions that are listed at once
	maxSettled = 1000 // files that can be settled at once
)

// Server is what the engine needs from it. cloud.Client is one.
type Server interface {
	// LimitUploads changes how many bytes a second Send may send, for all chunks together. 0 is no
	// limit.
	LimitUploads(bytes int64)

	// StartUpload returns the positions of the chunks that have to be sent. It's safe to
	// try again with the same id.
	StartUpload(ctx context.Context, library string, u Upload) (missing []int, err error)
	Missing(ctx context.Context, upload string) ([]int, error)
	Links(ctx context.Context, upload string, chunks []Sealed) ([]Link, error)
	Send(ctx context.Context, link Link, sealed []byte) error
	// Stored makes the server look for these chunks, and returns those that aren't there.
	Stored(ctx context.Context, upload string, chunks []int) (missing []int, err error)
	// FinishUpload returns what became of each file, or the chunks that are missing.
	FinishUpload(ctx context.Context, upload string) (files []Outcome, missing []int, err error)
	SendChanges(ctx context.Context, library string, changes []FileChange) ([]Outcome, error)
	// Settle ends all side branches of up to maxSettled files. If there's something newer than what
	// was seen, a file is outdated, and nothing happens to it.
	Settle(ctx context.Context, library string, files []Settling) ([]Outcome, error)

	// History returns the versions of a file with a number below before, or all if that's 0. The newest
	// comes first. If there are maxListed, there may be more.
	History(ctx context.Context, file string, before int) ([]FileVersion, error)
	// DeletedFiles returns those that were deleted at a change below before, or all if that's 0. The last
	// one comes first. If there are maxListed, there may be more.
	DeletedFiles(ctx context.Context, library string, before int64) ([]DeletedFile, error)
	// Restore makes a version the newest again, and brings the file back if it's deleted. Without a
	// version it's the newest.
	Restore(ctx context.Context, file, version string) (Outcome, error)
	// Label gives a version a title or a tag, and leaves what's nil as it is.
	Label(ctx context.Context, version string, title, tag *string) error

	// ChangesAfter returns the files that changed after a number, the oldest change first. If
	// there are maxListed, there may be more.
	ChangesAfter(ctx context.Context, library string, change int64) ([]Remote, error)
	// Versions returns the chunks of up to 100 versions, in order.
	Versions(ctx context.Context, library string, versions []string) ([][]chunks.Chunk, error)
	// Downloads returns a link to get each of up to 100 chunks.
	Downloads(ctx context.Context, library string, names []chunks.Name) ([]Link, error)
	// Fetch gets a sealed chunk of up to most bytes.
	Fetch(ctx context.Context, link Link, most int) ([]byte, error)
	// Listen tells news which number each library is at, and then whenever that changes. It
	// always ends with an error: ctx's, or why the connection broke.
	Listen(ctx context.Context, libraries []string, news func(library string, change int64)) error
}
