package sessionactivity

func dshLookup(home, sessionID string, rs RunStatus) Lookup {
	return pickLookup(home, sessionID, rs)
}

// readDSHStatus reports one DSH Session, composing the verdict in dshPhase: the
// agent registry says whether a turn runs, the folded log says whether the
// newest turn ever closed, and the write lease says whether an open turn still
// has a writer. An id the registry does not list is no longer read as idle; its
// log decides, so a turn killed with the process is an error rather than a
// finished session. not_found is reserved for a header that proves the log
// itself is gone.
func readDSHStatus(sessionID string, src dshSources) (Snapshot, error) {
	return dshPhase(sessionID, src, dshLookup(src.home, sessionID, src.runStatus))
}
