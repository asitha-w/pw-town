package watch

// Work is a Work a watch's finding started, live or gone.
type Work struct {
	ID    string
	Key   string
	Gone  bool // the watch stopped printing the key
	Flood bool
}

// Changes is what one run does to a watch's Works.
type Changes struct {
	New  []Finding          // start a Work each (or be news to another source's Work with the key)
	Feed map[string]Finding // Work id → the finding: count, last seen, summary; live again if gone
	Gone []string           // Work ids whose key the run no longer printed
	// Flood: one Work stands for a run with more new keys than findings.flood.
	Flood     []string // the new keys a flood Work stands for (nil: none)
	FloodWork string   // the live flood Work to refresh ("" starts one)
	EndFlood  string   // the flood Work a good run under the limit makes gone
}

// Plan works out a run's changes. A failed run changes nothing.
func Plan(works []Work, findings []Finding, ok bool, flood int) Changes {
	var ch Changes
	if !ok {
		return ch
	}
	ch.Feed = map[string]Finding{}
	byKey, printed := map[string]Work{}, map[string]bool{}
	var fl *Work
	for _, t := range works {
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
	for _, t := range works {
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
			ch.Flood, ch.FloodWork = keys(), fl.ID
		}
	case len(fresh) > flood:
		ch.Flood = keys()
	default:
		ch.New = fresh
	}
	return ch
}
