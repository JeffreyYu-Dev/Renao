package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"uuid"

	"daemon/internal/api/daemonv1"
)

// computerName is what the server calls each of them. They have the same token, so it can't tell them apart.
const computerName = "MacBook Pro"

// edit adds a version to a file: on the main line if it's based on the newest one there, or else on a side
// branch. That's as much as TestSettleTwoComputers needs.
func (n *news) edit(u *upload, position int) map[string]any {
	sent := u.Files[position]
	file := maps.Clone(n.files[slices.IndexFunc(n.files, func(f map[string]any) bool { return f["id"] == sent.FileID })])
	next := n.version(u, position)
	n.versions[next["version_id"].(string)] = next
	outcome := map[string]any{"file_id": sent.FileID, "version_id": next["version_id"], "number": 2}
	switch {
	case file["version_id"] == sent.BasedOn:
		n.versions[sent.BasedOn] = maps.Clone(file)
		maps.Copy(file, next)
		n.history[sent.FileID] = append(n.history[sent.FileID], next["version_id"].(string))
		outcome["result"] = "committed"
	case sent.Side && file["branches"] == nil:
		branch := uuid.New().String()
		file["branches"] = []any{map[string]any{"id": branch, "version_id": next["version_id"], "device": computerName}}
		outcome["result"], outcome["branch"] = "branched", branch
	default:
		return map[string]any{"result": "outdated"}
	}
	n.tell(file)
	outcome["change"] = file["change"]
	return outcome
}

// settleRoute lets one version of a file win, if nothing newer came.
func (f *fakeServer) settleRoute(mux *http.ServeMux, mayUse func(w http.ResponseWriter, r *http.Request, library string) bool) {
	mux.HandleFunc("POST /libraries/{id}/settle", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !mayUse(w, r, r.PathValue("id")) {
			return
		}
		var body struct {
			Files []struct {
				FileID string `json:"file_id"`
				Keep   string
				Seen   []string
			}
		}
		json.NewDecoder(r.Body).Decode(&body)
		n, results := f.newsOf(r.PathValue("id")), []any{}
		for _, one := range body.Files {
			file := maps.Clone(n.files[slices.IndexFunc(n.files, func(f map[string]any) bool { return f["id"] == one.FileID })])
			branches, _ := file["branches"].([]any)
			if len(branches) != 1 || !slices.Contains(one.Seen, file["version_id"].(string)) ||
				!slices.Contains(one.Seen, branches[0].(map[string]any)["version_id"].(string)) {
				results = append(results, map[string]any{"result": "outdated"})
				continue
			}
			for _, what := range []string{"size", "content_id", "modified_ns"} {
				file[what] = n.versions[one.Keep][what]
			}
			id := uuid.New().String()
			n.chunks[id], file["version_id"] = n.chunks[one.Keep], id
			delete(file, "branches")
			n.tell(file)
			results = append(results, map[string]any{"result": "committed", "file_id": one.FileID, "version_id": id, "number": 4, "change": file["change"]})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
}

// buildRenao returns what runs renao in folder, for the daemon whose socket is in dir.
func buildRenao(t *testing.T) (run func(dir, folder string, args ...string) (string, error)) {
	t.Helper()
	renao := filepath.Join(t.TempDir(), "renao")
	if out, err := exec.Command("go", "build", "-o", renao, "../renao").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return func(dir, folder string, args ...string) (string, error) {
		cmd := exec.Command(renao, args...)
		cmd.Dir, cmd.Env = folder, append(os.Environ(), "RENAO_SOCKET="+filepath.Join(dir, "daemon.sock"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

// Two whole daemons change the same file before it syncs. Somebody settles it with renao on one of them.
func TestSettleTwoComputers(t *testing.T) {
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
	eventually(t, "both have it", func() bool { return holds(b, map[string]string{"Soil report.txt": "first", "other": "same"}) })
	rests := func(c *wholeComputer, folder string, changes int64) func() bool {
		return func() bool {
			f := c.folder(t, folder)
			return f.GetPhase() == daemonv1.FolderPhase_FOLDER_PHASE_WATCHING && f.GetChanges() == changes && f.GetOutdated() == changes && f.GetToDownload() == 0
		}
	}
	eventually(t, "nothing is left to do", func() bool { return rests(mac, a, 0)() && rests(linux, b, 0)() })

	linux.stop()
	write(t, b, map[string]string{"Soil report.txt": "edited on linux"})
	write(t, a, map[string]string{"Soil report.txt": "edited on the mac"})
	eventually(t, "the first edit is there", func() bool { return rests(mac, a, 0)() && server.changes() == 3 })
	linux = startComputer(t, server, "ada", linuxDir)
	eventually(t, "both computers say so", func() bool { return rests(mac, a, 1)() && rests(linux, b, 1)() })
	for dir, folder := range map[string]string{macDir: a, linuxDir: b} {
		if out, err := run(dir, folder, "changes"); err != nil || !strings.HasSuffix(out, "\n  edited   Soil report.txt, changed on MacBook Pro too\n") {
			t.Errorf("got %q, %v", out, err)
		}
	}
	if !holds(a, map[string]string{"Soil report.txt": "edited on the mac"}) || !holds(b, map[string]string{"Soil report.txt": "edited on linux"}) {
		t.Error("somebody's edit was replaced")
	}

	if out, err := run(macDir, a, "settle", "Soil report.txt", "theirs"); err != nil || out != "1 file settled\n" {
		t.Fatalf("got %q, %v", out, err)
	}
	want := map[string]string{"Soil report.txt": "edited on linux", "other": "same"}
	eventually(t, "both have the same", func() bool { return holds(a, want) && holds(b, want) && rests(mac, a, 0)() && rests(linux, b, 0)() })
	if out, err := run(linuxDir, b, "settle", ".", "mine"); err != nil || out != "Nothing to settle\n" {
		t.Errorf("afterwards: got %q, %v", out, err)
	}
}

// changes returns the number of the last change in the only library.
func (f *fakeServer) changes() (last int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.news {
		last = max(last, n.change)
	}
	return last
}
