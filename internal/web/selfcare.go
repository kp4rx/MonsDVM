package web

import (
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	selfCareKeep   = 55 * time.Second // the page asks once a minute
	selfCareSettle = 10 * time.Second // the networks show a change only after some seconds
)

// selfCareAnswer is the last answer of BrandMeister or TGIF. Opening the page again, or a
// second browser, must not ask them again.
type selfCareAnswer struct {
	mu    sync.Mutex
	key   string
	at    time.Time
	value any
}

// selfCare answers from memory, or with load. "?fresh=1" always loads: for the Refresh
// button and after a call that may have linked something.
func (s *Server) selfCare(w http.ResponseWriter, r *http.Request, a *selfCareAnswer, load func() (any, error)) {
	key := ""
	if c := s.backend.Config(); c != nil {
		key = fmt.Sprint(c.General.ID, c.DMR.ID, c.Web.BrandMeisterKey)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	settled := time.Unix(0, s.selfCareChanged.Load()).Add(selfCareSettle)
	if r.URL.Query().Get("fresh") != "1" && a.value != nil && a.key == key && time.Since(a.at) < selfCareKeep && a.at.After(settled) {
		writeJSON(w, http.StatusOK, a.value)
		return
	}
	at := time.Now()
	v, err := load()
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	a.key, a.at, a.value = key, at, v
	writeJSON(w, http.StatusOK, v)
}

// changesSelfCare is for the routes that link or drop something.
func (s *Server) changesSelfCare(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() { s.selfCareChanged.Store(time.Now().UnixNano()) }()
		next(w, r)
	}
}
