package syncengine

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxTransfers = 20              // that are shown
	steady       = 5 * time.Second // over which a speed is an average
	tooSoon      = time.Second     // to say how fast it is
)

// Transfer is a file that's on its way.
type Transfer struct {
	Folder      string // the full path
	Path        string // inside it
	Download    bool
	Done, Total int64 // bytes. Done also has what was there already
}

// traffic is what's on its way in all folders. Its own lock comes after any other.
type traffic struct {
	tell func() // is called after each change, without the lock

	mu       sync.Mutex
	underWay map[any][]Transfer // by worker
	busy     map[any]bool       // workers that aren't done, and whether they download
	up, down meter
}

func newTraffic() *traffic {
	return &traffic{tell: func() {}, underWay: map[any][]Transfer{}, busy: map[any]bool{}}
}

func (t *traffic) meter(download bool) *meter {
	if download {
		return &t.down
	}
	return &t.up
}

func (t *traffic) change(do func()) {
	t.mu.Lock()
	do()
	t.mu.Unlock()
	t.tell()
}

// begin says which files a worker is busy with now. They all go the same way.
func (t *traffic) begin(worker any, files []Transfer) {
	if len(files) == 0 {
		return
	}
	t.change(func() {
		download := files[0].Download
		if !t.isBusy(download) {
			*t.meter(download) = meter{began: time.Now()}
		}
		t.busy[worker], t.underWay[worker] = download, files
	})
}

func (t *traffic) isBusy(download bool) bool {
	for _, one := range t.busy {
		if one == download {
			return true
		}
	}
	return false
}

// add notes that there's more of the nth file.
func (t *traffic) add(worker any, nth int, bytes int64) {
	t.change(func() {
		if files := t.underWay[worker]; nth < len(files) {
			files[nth].Done = min(files[nth].Done+bytes, files[nth].Total)
		}
	})
}

// moved notes that bytes went over the network.
func (t *traffic) moved(download bool, bytes int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.meter(download).add(int64(bytes), time.Now())
}

// end says that a worker is done with its files. More may come.
func (t *traffic) end(worker any) {
	t.change(func() { delete(t.underWay, worker) })
}

// rest says that a worker has nothing left to do, or not for now.
func (t *traffic) rest(worker any) {
	t.mu.Lock()
	_, busy := t.busy[worker]
	delete(t.busy, worker)
	delete(t.underWay, worker)
	t.mu.Unlock()
	if busy {
		t.tell()
	}
}

// report adds to o what's on its way, and takes what has gone up from what's left.
func (t *traffic) report(o *Overview) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, files := range t.underWay {
		for _, f := range files {
			if at := slices.IndexFunc(o.Folders, func(s State) bool { return s.Folder.Path == f.Folder }); at >= 0 && !f.Download {
				o.Folders[at].ToUploadBytes = max(o.Folders[at].ToUploadBytes-f.Done, 0)
			}
		}
		o.Transfers = append(o.Transfers, files...)
	}
	slices.SortFunc(o.Transfers, func(a, b Transfer) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), strings.Compare(a.Folder, b.Folder), strings.Compare(a.Path, b.Path))
	})
	o.Transfers = slices.Clip(o.Transfers[:min(len(o.Transfers), maxTransfers)])
	if t.isBusy(false) {
		o.UploadSpeed = t.up.speed(time.Now())
	}
	if t.isBusy(true) {
		o.DownloadSpeed = t.down.speed(time.Now())
	}
}

// meter measures a speed. What was long ago counts less.
type meter struct {
	began, last time.Time
	bytes       float64
}

func (m *meter) add(bytes int64, now time.Time) {
	m.bytes, m.last = m.left(now)+float64(bytes), now
}

func (m *meter) left(now time.Time) float64 {
	return m.bytes * math.Exp(-now.Sub(m.last).Seconds()/steady.Seconds())
}

// speed is in bytes a second, or 0 if it's too soon to say.
func (m *meter) speed(now time.Time) int64 {
	if now.Sub(m.began) < tooSoon {
		return 0
	}
	whole := 1 - math.Exp(-now.Sub(m.began).Seconds()/steady.Seconds()) // it began not long ago
	return int64(m.left(now) / whole / steady.Seconds())
}
