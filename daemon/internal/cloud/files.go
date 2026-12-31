package cloud

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"daemon/internal/syncengine"
)

// The Client is what the sync engine needs.
var _ syncengine.Server = (*Client)(nil)

type wireChunk struct {
	Name []byte `json:"name"`
	Size int    `json:"size"`
}

type wireVersion struct {
	FileID     string `json:"file_id,omitempty"`
	BasedOn    string `json:"based_on,omitempty"`
	Path       string `json:"path,omitempty"`
	Size       int64  `json:"size"`
	ContentID  []byte `json:"content_id"`
	ModifiedNS int64  `json:"modified_ns"`
	Executable bool   `json:"executable"`
	Chunks     []int  `json:"chunks"`
	Side       bool   `json:"side,omitempty"`
}

type wireSealed struct {
	Chunk  int    `json:"chunk"`
	Size   int64  `json:"size"`
	SHA256 []byte `json:"sha256"`
}

type wireChange struct {
	FileID  string `json:"file_id"`
	BasedOn string `json:"based_on"`
	Path    string `json:"path"`
	Deleted bool   `json:"deleted"`
	Branch  string `json:"branch,omitempty"`
}

type wireSettling struct {
	FileID   string   `json:"file_id"`
	Keep     string   `json:"keep,omitempty"`
	Separate bool     `json:"separate"`
	Seen     []string `json:"seen"`
}

type wireOutcome struct {
	Result    string `json:"result"`
	FileID    string `json:"file_id"`
	VersionID string `json:"version_id"`
	Number    int    `json:"number"`
	Change    int64  `json:"change"`
	Branch    string `json:"branch"`
}

// noID is how the server writes that there's none.
const noID = "00000000-0000-0000-0000-000000000000"

type wireMissing struct {
	Missing []int `json:"missing"`
}

type wirePositions struct {
	Chunks []int `json:"chunks"`
}

// StartUpload is for syncengine.Server, like the others here.
func (c *Client) StartUpload(ctx context.Context, library string, u syncengine.Upload) ([]int, error) {
	body := struct {
		ID     string        `json:"id"`
		Chunks []wireChunk   `json:"chunks"`
		Files  []wireVersion `json:"files"`
	}{u.ID, make([]wireChunk, len(u.Chunks)), make([]wireVersion, len(u.Files))}
	for i, chunk := range u.Chunks {
		body.Chunks[i] = wireChunk{chunk.Name[:], chunk.Size}
	}
	for i, file := range u.Files {
		body.Files[i] = wireVersion{file.FileID, file.BasedOn, file.Path, file.Size, file.ContentID[:], file.ModifiedNS,
			file.Executable, append([]int{}, file.Chunks...), file.Side}
	}
	var reply wireMissing
	err := c.long(ctx, http.MethodPost, "libraries/"+url.PathEscape(library)+"/uploads", body, &reply)
	return reply.Missing, err
}

func (c *Client) Missing(ctx context.Context, upload string) ([]int, error) {
	var reply wireMissing
	err := c.long(ctx, http.MethodGet, uploadPath(upload, ""), nil, &reply)
	return reply.Missing, err
}

func (c *Client) Links(ctx context.Context, upload string, chunks []syncengine.Sealed) ([]syncengine.Link, error) {
	body := struct {
		Chunks []wireSealed `json:"chunks"`
	}{make([]wireSealed, len(chunks))}
	for i, chunk := range chunks {
		body.Chunks[i] = wireSealed{chunk.Chunk, chunk.Size, chunk.SHA256[:]}
	}
	return c.links(ctx, uploadPath(upload, "/links"), body, len(chunks))
}

func (c *Client) Stored(ctx context.Context, upload string, chunks []int) ([]int, error) {
	var reply wireMissing
	err := c.long(ctx, http.MethodPost, uploadPath(upload, "/stored"), wirePositions{chunks}, &reply)
	return reply.Missing, err
}

func (c *Client) FinishUpload(ctx context.Context, upload string) (files []syncengine.Outcome, missing []int, err error) {
	var reply struct {
		Missing []int         `json:"missing"`
		Files   []wireOutcome `json:"files"`
	}
	path := uploadPath(upload, "/finish")
	if err := c.long(ctx, http.MethodPost, path, nil, &reply); err != nil {
		return nil, nil, err
	}
	files, err = outcomes("POST /"+path, reply.Files)
	return files, reply.Missing, err
}

func (c *Client) SendChanges(ctx context.Context, library string, changes []syncengine.FileChange) ([]syncengine.Outcome, error) {
	body := struct {
		Changes []wireChange `json:"changes"`
	}{make([]wireChange, len(changes))}
	for i, change := range changes {
		body.Changes[i] = wireChange(change)
	}
	return c.results(ctx, "libraries/"+url.PathEscape(library)+"/changes", body, len(changes))
}

func (c *Client) Settle(ctx context.Context, library string, files []syncengine.Settling) ([]syncengine.Outcome, error) {
	body := struct {
		Files []wireSettling `json:"files"`
	}{make([]wireSettling, len(files))}
	for i, file := range files {
		body.Files[i] = wireSettling(file)
	}
	return c.results(ctx, "libraries/"+url.PathEscape(library)+"/settle", body, len(files))
}

// results asks for something about n files, and returns the answer for each.
func (c *Client) results(ctx context.Context, path string, body any, n int) ([]syncengine.Outcome, error) {
	var reply struct {
		Results []wireOutcome `json:"results"`
	}
	if err := c.long(ctx, http.MethodPost, path, body, &reply); err != nil {
		return nil, err
	}
	if len(reply.Results) != n {
		return nil, invalid("POST /"+path, fmt.Sprintf("%d answers for %d files", len(reply.Results), n))
	}
	return outcomes("POST /"+path, reply.Results)
}

func uploadPath(upload, rest string) string { return "uploads/" + url.PathEscape(upload) + rest }

// outcomes checks answers. What's done has ids, and a refusal may have some.
func outcomes(call string, wire []wireOutcome) ([]syncengine.Outcome, error) {
	list := make([]syncengine.Outcome, len(wire))
	for i, one := range wire {
		for _, id := range []*string{&one.FileID, &one.VersionID, &one.Branch} {
			if *id == noID {
				*id = ""
			}
			if *id != "" && !plainID(*id) {
				return nil, invalid(call, "an id can't be right")
			}
		}
		done := one.Result == "committed" || one.Result == "branched"
		if done && (one.FileID == "" || one.VersionID == "") || (one.Result == "branched") != (one.Branch != "") {
			return nil, invalid(call, "an answer can't be right")
		}
		list[i] = syncengine.Outcome(one)
	}
	return list, nil
}
