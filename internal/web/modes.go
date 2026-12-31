package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"monsdvm/internal/hosts"
	"monsdvm/internal/mode"
	"monsdvm/internal/model"
)

// ModesBackend is optionally implemented by Backend for the digital modes other
// than DMR.
type ModesBackend interface {
	Reflectors(ctx context.Context, kind string, refresh bool) ([]mode.Reflector, hosts.ListStatus, error)
	Lists() []hosts.ListStatus // those in use
	RefreshLists(ctx context.Context) ([]hosts.ListStatus, error)
	LinkMode(key, target string) error
	Pages() []model.Page
}

// reflectorChoice is an entry of a list. Only DMR servers have the address.
type reflectorChoice struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Country     string `json:"country,omitempty"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
}

func (s *Server) modesBackend(w http.ResponseWriter) (ModesBackend, bool) {
	b, ok := s.backend.(ModesBackend)
	if !ok {
		writeError(w, http.StatusNotImplemented, "digital modes are not available")
	}
	return b, ok
}

// handleReflectors returns a reflector list. POST downloads it first.
func (s *Server) handleReflectors(w http.ResponseWriter, r *http.Request) {
	b, ok := s.modesBackend(w)
	if !ok {
		return
	}
	list, st, err := b.Reflectors(r.Context(), r.PathValue("list"), r.Method == http.MethodPost)
	if st.Kind == "" {
		writeError(w, http.StatusNotFound, "unknown list")
		return
	}
	out := make([]reflectorChoice, len(list))
	for i, e := range list {
		out[i] = reflectorChoice{ID: e.ID, Name: e.Name, Description: e.Description}
		if e.Name == e.ID {
			out[i].Name = ""
		}
	}
	switch st.Kind {
	case mode.KindBM, mode.KindTGIF, mode.KindFreeDMR, mode.KindSystemX:
		for i, e := range list {
			out[i].Country, out[i].Host, out[i].Port = e.Country, e.Host, e.Port
		}
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{"reflectors": out, "status": st, "message": msg})
}

// handleLists returns the state of all lists in use. POST asks the server for new
// ones first, also if the page is closed meanwhile.
func (s *Server) handleLists(w http.ResponseWriter, r *http.Request) {
	b, ok := s.modesBackend(w)
	if !ok {
		return
	}
	list, msg := []hosts.ListStatus{}, ""
	if r.Method == http.MethodPost {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
		defer cancel()
		var err error
		if list, err = b.RefreshLists(ctx); err != nil {
			msg = strings.ReplaceAll(err.Error(), "\n", "; ")
		}
	} else {
		list = b.Lists()
	}
	kinds := make([]mode.Kind, len(list))
	for i, l := range list {
		kinds[i] = l.Kind
	}
	writeJSON(w, http.StatusOK, map[string]any{"lists": list, "credits": hosts.Credits(kinds), "message": msg})
}

func (s *Server) handleModeLink(w http.ResponseWriter, r *http.Request) {
	b, ok := s.modesBackend(w)
	if !ok {
		return
	}
	var body struct {
		Target string `json:"target"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := b.LinkMode(r.PathValue("mode"), body.Target); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handlePages(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.modesBackend(w); ok {
		writeJSON(w, http.StatusOK, b.Pages())
	}
}
