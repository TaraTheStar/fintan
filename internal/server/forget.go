// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import "net/http"

// handleForgetting lists the memories a persona has asked, in one
// conversation, to have forgotten. Each is approved as removing one on the
// Memory page is, by memory.remove, which shows it whole.
func (s *Server) handleForgetting(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	recs, err := a.home.Store.ForgetAsks(c.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]recordJSON, 0, len(recs))
	for _, rec := range recs {
		out = append(out, recordOut(rec, c.Persona))
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": out})
}

// handleForgettingDecline drops an ask, and the memory stays.
func (s *Server) handleForgettingDecline(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathID(r, "record")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := a.home.Store.DeclineForget(c.ID, id); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
