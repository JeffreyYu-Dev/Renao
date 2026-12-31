package syncengine

// moving is a file that has another path on the server.
type moving struct {
	in   incoming // its path is where the file goes
	mine row      // and here's where it is
}

// moveStep moves one file. with is the one that it swaps places with, if any.
type moveStep struct {
	file moving
	with *moving
}

// order says how to do moves one after another without putting a file over another. holders
// says which file is at a path now, by its row. What's blocked wants the place of a file that
// doesn't move, or waits for one that does.
func order(moves []moving, holders map[string]int64) (steps []moveStep, blocked []moving) {
	left := make(map[int64]*moving, len(moves))
	where := make(map[int64]string, len(moves))
	for i, m := range moves {
		left[m.mine.ID], where[m.mine.ID] = &moves[i], m.mine.Path
	}
	arrived := func(m *moving) {
		holders[m.in.Path], where[m.mine.ID] = m.mine.ID, m.in.Path
		delete(left, m.mine.ID)
	}
	for progress := true; progress; {
		progress = false
		for i := range moves {
			m := &moves[i]
			id := m.mine.ID
			if left[id] == nil || holders[m.in.Path] != 0 && holders[m.in.Path] != id {
				continue
			}
			delete(holders, where[id])
			arrived(m)
			steps, progress = append(steps, moveStep{file: *m}), true
		}
		if progress {
			continue
		}
		// Now each one that's left wants a place that's taken. Going round a circle, each swap
		// brings one to its place.
		for i := range moves {
			m := &moves[i]
			if left[m.mine.ID] == nil || !inCircle(m, left, holders) {
				continue
			}
			with := left[holders[m.in.Path]]
			steps, progress = append(steps, moveStep{file: *m, with: with}), true
			from := where[m.mine.ID]
			arrived(m)
			if holders[from], where[with.mine.ID] = with.mine.ID, from; with.in.Path == from {
				delete(left, with.mine.ID)
			}
		}
	}
	for i := range moves {
		if left[moves[i].mine.ID] != nil {
			blocked = append(blocked, moves[i])
		}
	}
	return steps, blocked
}

// inCircle says whether going from each file to the one that has its place comes back to m.
func inCircle(m *moving, left map[int64]*moving, holders map[string]int64) bool {
	next := m
	for range len(left) {
		if next = left[holders[next.in.Path]]; next == nil {
			return false
		}
		if next == m {
			return true
		}
	}
	return false
}
