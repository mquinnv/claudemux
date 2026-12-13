package main

import (
	"net/http"
	"strconv"
)

// The wide web remote's head keys that have no phone button: p (priority),
// X (forget a sleeper) and c (restart a head). Each runs the same write as
// the lobby's key. See docs/superpowers/specs/2026-12-12-web-switchboard-terminal-look-design.md.

type remotePriorityReq struct {
	Name string `json:"name"`
	On   bool   `json:"on"`
}

type remoteForgetReq struct {
	Name string `json:"name"`
}

type remoteRestartReq struct {
	Name    string `json:"name"`
	Episode string `json:"episode"`
	Fresh   bool   `json:"fresh"`
}

// handlePriority is POST /api/remote/priority: the lobby's p, setting or
// clearing the session's front-of-queue mark.
func (r *webRemote) handlePriority(w http.ResponseWriter, req *http.Request) {
	var body remotePriorityReq
	if !decodeRemote(w, req, &body) {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := req.Context().Err(); err != nil {
		teardownLogf("remote: priority=%v for %s dropped, client gone: %v", body.On, body.Name, err)
		return
	}
	s, ok := r.lookup(body.Name)
	if !ok {
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
		return
	}
	if s.Sleeping {
		remoteError(w, http.StatusConflict, "sleeping", s.Name+" is asleep; there is no queue position to set")
		return
	}
	if err := r.tmux.run(priorityArgs(swDeferTarget(s), body.On)); err != nil {
		teardownLogf("remote: priority=%v for %s failed: %v", body.On, s.Name, err)
		remoteError(w, http.StatusBadGateway, "tmux", "tmux: "+err.Error())
		return
	}
	teardownLogf("remote: priority=%v for %s", body.On, s.Name)
	remoteJSON(w, remoteOK{OK: true})
}

// handleForget is POST /api/remote/forget: the lobby's X on a sleeper. The
// lobby re-reads its sleep records from disk on every poll (the snapshot
// command's readSleepRecords), so removing the record is the whole job; no
// lobby round trip is needed.
func (r *webRemote) handleForget(w http.ResponseWriter, req *http.Request) {
	var body remoteForgetReq
	if !decodeRemote(w, req, &body) {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := req.Context().Err(); err != nil {
		teardownLogf("remote: forget for %s dropped, client gone: %v", body.Name, err)
		return
	}
	s, ok := r.lookup(body.Name)
	if !ok {
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
		return
	}
	if !s.Sleeping {
		remoteError(w, http.StatusConflict, "awake", s.Name+" is awake; only a sleeper can be forgotten")
		return
	}
	removeSleepRecord(sleepDirFn(), s.Name)
	teardownLogf("remote: forgot sleeper %s", s.Name)
	remoteJSON(w, remoteOK{OK: true})
}

// handleRestart is POST /api/remote/restart: the head's c then c (resume) or
// n (fresh), typed into the session's head pane.
func (r *webRemote) handleRestart(w http.ResponseWriter, req *http.Request) {
	var body remoteRestartReq
	if !decodeRemote(w, req, &body) {
		return
	}
	if body.Episode == "" {
		remoteError(w, http.StatusBadRequest, "episode", "this restart has no episode; reload the page")
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if err := req.Context().Err(); err != nil {
		teardownLogf("remote: restart for %s dropped, client gone: %v", body.Name, err)
		return
	}
	s, ok := r.lookup(body.Name)
	if !ok {
		remoteError(w, http.StatusNotFound, "gone", "no session named "+strconv.Quote(body.Name))
		return
	}
	if s.Sleeping {
		remoteAsleep(w, s.Name)
		return
	}
	if s.HeadPane == "" {
		remoteError(w, http.StatusConflict, "headless", s.Name+" has no head pane to restart Claude from")
		return
	}
	if body.Episode != webRemoteEpisode(s) {
		remoteError(w, http.StatusConflict, "stale", s.Name+" has moved on since you looked: now "+webStateWord(s.State))
		return
	}
	second := "c"
	if body.Fresh {
		second = "n"
	}
	// Two sends, as the head's own prompt takes them: c arms the restart,
	// the second key picks resume or fresh.
	for _, k := range []string{"c", second} {
		if err := r.tmux.run([]string{"send-keys", "-t", s.HeadPane, k}); err != nil {
			teardownLogf("remote: restart %s: key %s failed: %v", s.Name, k, err)
			remoteError(w, http.StatusBadGateway, "tmux", "tmux: "+err.Error())
			return
		}
	}
	teardownLogf("remote: restart %s fresh=%v", s.Name, body.Fresh)
	remoteJSON(w, remoteOK{OK: true})
}
