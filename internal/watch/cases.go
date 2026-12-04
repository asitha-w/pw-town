package watch

// Case is a Case a watch fed, live or gone.
type Case struct {
	ID    string
	Key   string
	Gone  bool // the watch stopped printing the key
	Flood bool
}

// Changes is what one run does to a watch's Cases.
type Changes struct {
	New  []Finding          // open a Case each (or feed another source's Case with the key)
	Feed map[string]Finding // case id → the finding: count, last seen, summary; live again if gone
	Gone []string           // case ids whose key the run no longer printed
	// Flood: one Case stands for a run with more new keys than cases.flood.
	Flood     []string // the new keys a flood Case stands for (nil: none)
	FloodCase string   // the open flood Case to refresh ("" opens one)
	EndFlood  string   // the flood Case a good run under the limit makes gone
}

// Plan works out a run's changes. A failed run changes nothing.
func Plan(cases []Case, findings []Finding, ok bool, flood int) Changes {
	var ch Changes
	if !ok {
		return ch
	}
	ch.Feed = map[string]Finding{}
	byKey, printed := map[string]Case{}, map[string]bool{}
	var fl *Case
	for _, t := range cases {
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
	for _, t := range cases {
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
			ch.Flood, ch.FloodCase = keys(), fl.ID
		}
	case len(fresh) > flood:
		ch.Flood = keys()
	default:
		ch.New = fresh
	}
	return ch
}
