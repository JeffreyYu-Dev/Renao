package cloud

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"time"

	"daemon/internal/syncengine"
)

func (c *Client) History(ctx context.Context, file string, before int) ([]syncengine.FileVersion, error) {
	path := "files/" + url.PathEscape(file) + "/versions"
	var reply struct {
		Versions []struct {
			ID        string    `json:"id"`
			Number    int       `json:"number"`
			Size      int64     `json:"size"`
			CreatedAt time.Time `json:"created_at"`
			Device    string    `json:"device"`
			Title     string    `json:"title"`
			Tag       string    `json:"tag"`
			Newest    bool      `json:"newest"`
			Branch    string    `json:"branch"`
			Parent    string    `json:"parent_id"`
			Merged    string    `json:"merged_id"`
			Here      bool      `json:"-"`
		} `json:"versions"`
	}
	if err := c.long(ctx, http.MethodGet, fmt.Sprint(path, "?before=", before), nil, &reply); err != nil {
		return nil, err
	}
	versions := make([]syncengine.FileVersion, len(reply.Versions))
	last := before
	if before == 0 {
		last = math.MaxInt
	}
	for i, v := range reply.Versions {
		for _, id := range []*string{&v.Branch, &v.Parent, &v.Merged} {
			if *id == noID {
				*id = ""
			}
		}
		if !plainID(v.ID) || v.Number < 1 || v.Number >= last || v.Size < 0 || v.Size > maxFileSize || !plainName(v.Device) ||
			!plainName(v.Title) || !plainName(v.Tag) || v.Branch != "" && !plainID(v.Branch) ||
			v.Parent != "" && !plainID(v.Parent) || v.Merged != "" && !plainID(v.Merged) {
			return nil, invalid("GET /"+path, "a version can't be right")
		}
		last, versions[i] = v.Number, syncengine.FileVersion(v)
	}
	return versions, nil
}

func (c *Client) DeletedFiles(ctx context.Context, library string, before int64) ([]syncengine.DeletedFile, error) {
	path := "libraries/" + url.PathEscape(library) + "/deleted"
	var reply struct {
		Files []struct {
			ID        string    `json:"id"`
			Path      string    `json:"path"`
			Size      int64     `json:"size"`
			DeletedAt time.Time `json:"deleted_at"`
			GoneAt    time.Time `json:"gone_at"`
			Change    int64     `json:"change"`
		} `json:"files"`
	}
	if err := c.long(ctx, http.MethodGet, fmt.Sprint(path, "?before=", before), nil, &reply); err != nil {
		return nil, err
	}
	files := make([]syncengine.DeletedFile, len(reply.Files))
	last := before
	if before == 0 {
		last = math.MaxInt64
	}
	for i, f := range reply.Files {
		if !plainID(f.ID) || f.Path == "" || f.Size < 0 || f.Size > maxFileSize || f.Change < 1 || f.Change >= last {
			return nil, invalid("GET /"+path, "a file can't be right")
		}
		last = f.Change
		files[i] = syncengine.DeletedFile{ID: f.ID, Path: f.Path, Size: f.Size, DeletedAt: f.DeletedAt, GoneAt: f.GoneAt, Change: f.Change}
	}
	return files, nil
}

func (c *Client) Restore(ctx context.Context, file, version string) (syncengine.Outcome, error) {
	path := "files/" + url.PathEscape(file) + "/restore"
	body := struct {
		VersionID string `json:"version_id,omitempty"`
	}{version}
	var reply wireOutcome
	if err := c.long(ctx, http.MethodPost, path, body, &reply); err != nil {
		return syncengine.Outcome{}, err
	}
	list, err := outcomes("POST /"+path, []wireOutcome{reply})
	if err != nil {
		return syncengine.Outcome{}, err
	}
	return list[0], nil
}

func (c *Client) Label(ctx context.Context, version string, title, tag *string) error {
	body := struct {
		Title *string `json:"title,omitempty"`
		Tag   *string `json:"tag,omitempty"`
	}{title, tag}
	return c.call(ctx, http.MethodPatch, "versions/"+url.PathEscape(version), body, nil)
}
