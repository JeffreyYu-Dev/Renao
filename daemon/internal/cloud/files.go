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
}

type wireOutcome struct {
	Result    string `json:"result"`
	FileID    string `json:"file_id"`
	VersionID string `json:"version_id"`
	Number    int    `json:"number"`
}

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
			file.Executable, append([]int{}, file.Chunks...)}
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
	var reply struct {
		Links []struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"links"`
	}
	path := uploadPath(upload, "/links")
	if err := c.long(ctx, http.MethodPost, path, body, &reply); err != nil {
		return nil, err
	}
	if len(reply.Links) != len(chunks) {
		return nil, fmt.Errorf("POST /%s: %d links for %d chunks", path, len(reply.Links), len(chunks))
	}
	links := make([]syncengine.Link, len(chunks))
	for i, link := range reply.Links {
		links[i] = syncengine.Link{URL: link.URL, Headers: link.Headers}
	}
	return links, nil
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
	err = c.long(ctx, http.MethodPost, uploadPath(upload, "/finish"), nil, &reply)
	return outcomes(reply.Files), reply.Missing, err
}

func (c *Client) SendChanges(ctx context.Context, library string, changes []syncengine.FileChange) ([]syncengine.Outcome, error) {
	body := struct {
		Changes []wireChange `json:"changes"`
	}{make([]wireChange, len(changes))}
	for i, change := range changes {
		body.Changes[i] = wireChange(change)
	}
	var reply struct {
		Results []wireOutcome `json:"results"`
	}
	path := "libraries/" + url.PathEscape(library) + "/changes"
	if err := c.long(ctx, http.MethodPost, path, body, &reply); err != nil {
		return nil, err
	}
	if len(reply.Results) != len(changes) {
		return nil, fmt.Errorf("POST /%s: %d answers for %d changes", path, len(reply.Results), len(changes))
	}
	return outcomes(reply.Results), nil
}

func uploadPath(upload, rest string) string { return "uploads/" + url.PathEscape(upload) + rest }

func outcomes(wire []wireOutcome) []syncengine.Outcome {
	list := make([]syncengine.Outcome, len(wire))
	for i, one := range wire {
		list[i] = syncengine.Outcome(one)
	}
	return list
}
