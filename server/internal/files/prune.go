package files

import (
	"slices"
	"time"
	"uuid"
)

// oldVersion is what matters about a version when old ones are removed.
type oldVersion struct {
	id, parent, merged uuid.UUID // the last two may be none
	number             int
	made               time.Time
	replaced           time.Time // when a newer one came, or zero
	needed             bool      // it's the newest, or the newest of an open side branch, or somebody named it
}

func (v *oldVersion) day() string { return v.made.UTC().Format(time.DateOnly) }

// prune returns which versions of a file go: those that were replaced before a moment, except the last one of each
// day. versions are all of them, by number, so each comes after what it was made from.
//
// A first version also stays if several lines begin with it. Without it they'd have nothing in common.
func prune(versions []oldVersion, before time.Time) (gone map[uuid.UUID]bool) {
	last := map[string]uuid.UUID{}
	for i := range versions {
		last[versions[i].day()] = versions[i].id
	}
	gone = map[uuid.UUID]bool{}
	for i := range versions {
		v := &versions[i]
		if !v.needed && !v.replaced.IsZero() && v.replaced.Before(before) && last[v.day()] != v.id {
			gone[v.id] = true
		}
	}

	first := map[uuid.UUID]uuid.UUID{} // the first version that each one leads back to, if everything between them goes
	lines := map[uuid.UUID]int{}       // how many of those that stay are next after it
	for _, v := range versions {
		from, open := first[v.parent]
		switch {
		case v.parent == uuid.Nil() && gone[v.id]:
			first[v.id] = v.id
		case open && gone[v.id]:
			first[v.id] = from
		case open:
			lines[from]++
		}
	}
	for id, n := range lines {
		if n > 1 {
			delete(gone, id)
		}
	}
	return gone
}

// rejoin returns the versions that stay but refer to one that goes, with what they refer to instead: the next one
// back that stays. If a merge goes, the version after it has merged that side branch, unless it did so itself.
func rejoin(versions []oldVersion, gone map[uuid.UUID]bool) (changed []oldVersion) {
	if len(gone) == 0 {
		return nil
	}
	// merge is a side branch that came in with a version that goes, or with one before it that goes too.
	type merge struct {
		version uuid.UUID
		before  *merge
	}
	at := make(map[uuid.UUID]*oldVersion, len(versions))
	stays := make(map[uuid.UUID]uuid.UUID, len(versions)) // the version itself, or the next one back that stays
	merges := map[uuid.UUID]*merge{}
	for i := range versions {
		v := &versions[i]
		at[v.id] = v
		parent, merged := stays[v.parent], stays[v.merged]
		brought := merges[v.parent] // only if the parent goes
		if merged != uuid.Nil() {
			brought = &merge{merged, brought}
		}
		if gone[v.id] {
			stays[v.id], merges[v.id] = parent, brought
			continue
		}
		stays[v.id] = v.id
		if !gone[v.parent] && !gone[v.merged] {
			continue
		}
		next := *v
		next.parent, next.merged = parent, uuid.Nil()
		if brought != nil {
			known := lineage(at, parent)
			for ; brought != nil; brought = brought.before {
				if !known[brought.version] { // or it would only point back at its own line
					next.merged = brought.version
					break
				}
			}
		}
		changed = append(changed, next)
	}
	return changed
}

// lineage returns a version with everything it came from.
func lineage(at map[uuid.UUID]*oldVersion, version uuid.UUID) map[uuid.UUID]bool {
	known, next := map[uuid.UUID]bool{}, []uuid.UUID{version}
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if v := at[id]; v != nil && !known[id] {
			known[id] = true
			next = append(next, v.parent, v.merged)
		}
	}
	return known
}

// ids returns the keys in some order.
func ids(set map[uuid.UUID]bool) []uuid.UUID {
	list := make([]uuid.UUID, 0, len(set))
	for id := range set {
		list = append(list, id)
	}
	return slices.Clip(list)
}
