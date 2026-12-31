package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"daemon/internal/api/daemonv1"
)

// historyRoutes deletes files, and brings them and their versions back.
func (f *fakeServer) historyRoutes(mux *http.ServeMux, mayUse func(w http.ResponseWriter, r *http.Request, library string) bool) {
	at := time.Now().UTC()
	// with finds the library of a file, or takes the one in the path.
	with := func(route string, do func(r *http.Request, n *news, file map[string]any) any) {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			for library, n := range f.news {
				i := slices.IndexFunc(n.files, func(f map[string]any) bool { return f["id"] == r.PathValue("id") })
				if i < 0 && library != r.PathValue("id") {
					continue
				}
				if !mayUse(w, r, library) {
					return
				}
				var file map[string]any
				if i >= 0 {
					file = maps.Clone(n.files[i])
				}
				json.NewEncoder(w).Encode(do(r, n, file))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})
	}
	outcome := func(n *news, file map[string]any) map[string]any {
		id := file["id"].(string)
		return map[string]any{"result": "committed", "file_id": id, "version_id": file["version_id"], "number": len(n.history[id]), "change": file["change"]}
	}
	with("POST /libraries/{id}/changes", func(r *http.Request, n *news, _ map[string]any) any {
		var body struct {
			Changes []struct {
				FileID  string `json:"file_id"`
				Deleted bool
			}
		}
		json.NewDecoder(r.Body).Decode(&body)
		results := []any{}
		for _, one := range body.Changes {
			file := maps.Clone(n.files[slices.IndexFunc(n.files, func(f map[string]any) bool { return f["id"] == one.FileID })])
			file["deleted"] = one.Deleted
			n.tell(file)
			results = append(results, outcome(n, file))
		}
		return map[string]any{"results": results}
	})
	with("GET /libraries/{id}/deleted", func(_ *http.Request, n *news, _ map[string]any) any {
		files := []any{}
		for _, file := range slices.Backward(n.files) {
			if file["deleted"] == true {
				files = append(files, map[string]any{"id": file["id"], "path": file["path"], "size": file["size"], "change": file["change"],
					"deleted_at": at, "gone_at": at.Add(30*24*time.Hour + time.Hour)})
			}
		}
		return map[string]any{"files": files}
	})
	with("GET /files/{id}/versions", func(r *http.Request, n *news, file map[string]any) any {
		versions, all := []any{}, n.history[file["id"].(string)]
		var before int
		json.Unmarshal([]byte(r.URL.Query().Get("before")), &before)
		for i, id := range slices.Backward(all) {
			if before == 0 || i+1 < before {
				versions = append(versions, map[string]any{"id": id, "number": i + 1, "size": n.versions[id]["size"], "device": computerName,
					"created_at": at, "newest": i == len(all)-1})
			}
		}
		return map[string]any{"versions": versions}
	})
	with("POST /files/{id}/restore", func(r *http.Request, n *news, file map[string]any) any {
		var body struct {
			VersionID string `json:"version_id"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		delete(file, "deleted")
		if id := file["id"].(string); body.VersionID != "" && body.VersionID != file["version_id"] {
			for _, what := range []string{"size", "content_id", "modified_ns"} {
				file[what] = n.versions[body.VersionID][what]
			}
			next := uuid.New().String()
			file["version_id"], n.chunks[next], n.history[id] = next, n.chunks[body.VersionID], append(n.history[id], next)
			n.versions[next] = maps.Clone(file)
		}
		n.tell(file)
		return outcome(n, file)
	})
}

// Somebody brings a deleted file back with renao on one computer, and then an old version. Both get it.
func TestRestoreTwoComputers(t *testing.T) {
	t.Parallel()
	run := buildRenao(t)
	server := newServer(t)
	macDir, linuxDir := shortDir(t), shortDir(t)
	mac := startComputer(t, server, "ada", macDir)
	a := t.TempDir()
	write(t, a, map[string]string{"Soil report.txt": "first", "other": "same"})
	mac.set(t, a)
	linux := startComputer(t, server, "ada", linuxDir)
	b := linux.connect(t, server, "ada")
	// both waits until both computers have this, or nothing if it's empty, and nothing left to do.
	both := func(what, content string) {
		t.Helper()
		eventually(t, what, func() bool {
			for c, folder := range map[*wholeComputer]string{mac: a, linux: b} {
				f := c.folder(t, folder)
				_, err := os.Stat(filepath.Join(folder, "Soil report.txt"))
				if (err == nil) != (content != "") || content != "" && !holds(folder, map[string]string{"Soil report.txt": content}) || !holds(folder, map[string]string{"other": "same"}) ||
					f.GetPhase() != daemonv1.FolderPhase_FOLDER_PHASE_WATCHING || f.GetChanges()+f.GetToDownload() > 0 {
					return false
				}
			}
			return true
		})
	}
	both("both have it", "first")
	write(t, a, map[string]string{"Soil report.txt": "second"})
	both("both have the edit", "second")
	if err := os.Remove(filepath.Join(a, "Soil report.txt")); err != nil {
		t.Fatal(err)
	}
	both("it's gone", "")

	out, err := run(linuxDir, b, "deleted")
	if err != nil || !strings.HasPrefix(out, b+"\n  ") || !strings.HasSuffix(out, "    6 bytes  Soil report.txt, 30 days left\n") {
		t.Errorf("got %q, %v", out, err)
	}
	if out, err := run(linuxDir, b, "restore", "Soil report.txt"); err != nil || out != "Soil report.txt is back\n" {
		t.Fatalf("got %q, %v", out, err)
	}
	both("it's back", "second")
	if out, err := run(macDir, a, "restore", "Soil report.txt"); err == nil || !strings.Contains(out, "Say which version") {
		t.Errorf("it isn't deleted anymore: got %q, %v", out, err)
	}
	if out, err := run(macDir, a, "restore", "Soil report.txt", "1"); err != nil || out != "Soil report.txt is as it was in version 1. That's version 3 now\n" {
		t.Fatalf("got %q, %v", out, err)
	}
	both("it's as it was first", "first")
	out, err = run(linuxDir, b, "history", "Soil report.txt")
	if lines := strings.Split(out, "\n"); err != nil || len(lines) != 4 || !strings.HasPrefix(lines[0], "v3  ") || !strings.HasSuffix(lines[0], "5 bytes  MacBook Pro, newest") ||
		!strings.HasSuffix(lines[1], "6 bytes  MacBook Pro") {
		t.Errorf("got %q, %v", out, err)
	}
}
