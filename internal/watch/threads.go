package watch

// Thread is a Thread a watch fed, live or gone.
type Thread struct {
	ID    string
	Key   string
	Gone  bool // the watch stopped printing the key
	Flood bool
}

// Changes is what one run does to a watch's Threads.
type Changes struct {
	New  []Finding          // open a Thread each (or feed another source's Thread with the key)
	Feed map[string]Finding // thread id → the finding: count, last seen, summary; live again if gone
	Gone []string           // thread ids whose key the run no longer printed
	// Flood: one Thread stands for a run with more new keys than threads.flood.
	Flood       []string // the new keys a flood Thread stands for (nil: none)
	FloodThread string   // the open flood Thread to refresh ("" opens one)
	EndFlood    string   // the flood Thread a good run under the limit makes gone
}

// Plan works out a run's changes. A failed run changes nothing.
func Plan(threads []Thread, findings []Finding, ok bool, flood int) Changes {
	var ch Changes
	if !ok {
		return ch
	}
	ch.Feed = map[string]Finding{}
	byKey, printed := map[string]Thread{}, map[string]bool{}
	var fl *Thread
	for _, t := range threads {
		if t.Flood {
			if !t.Gone {
				fl = &t
			}
			continue
		}
		byKey[t.Key] = t
	}
	var fresh []Finding
	for _, f := range findings {
		if printed[f.Key] {
			continue // the same key twice in one run counts once
		}
		printed[f.Key] = true
		if t, ok := byKey[f.Key]; ok {
			ch.Feed[t.ID] = f
		} else {
			fresh = append(fresh, f)
		}
	}
	for _, t := range threads {
		if !t.Flood && !t.Gone && !printed[t.Key] {
			ch.Gone = append(ch.Gone, t.ID)
		}
	}
	keys := func() []string {
		ks := make([]string, len(fresh))
		for i, f := range fresh {
			ks[i] = f.Key
		}
		return ks
	}
	switch {
	case fl != nil && len(printed) < flood: // the flood is over: what is still there opens as usual
		ch.EndFlood, ch.New = fl.ID, fresh
	case fl != nil:
		if len(fresh) > 0 {
			ch.Flood, ch.FloodThread = keys(), fl.ID
		}
	case len(fresh) > flood:
		ch.Flood = keys()
	default:
		ch.New = fresh
	}
	return ch
}
