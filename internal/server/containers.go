// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
)

type containersParams struct {
	Person string `json:"person"`
}

// containersGive checks who is asking and names who is given. Only the
// operator gives containers: they run on the operator's hardware, beside
// the models. The operator is a person like any other here and has none
// until given them.
func (s *Server) containersGive(a *authn, raw json.RawMessage) (box.Person, error) {
	var p containersParams
	if err := decodeParams(raw, &p); err != nil {
		return box.Person{}, err
	}
	if !a.person.Operator {
		return box.Person{}, forbidden("only the operator says who may run code on this box")
	}
	if a.device.Narrowed {
		return box.Person{}, errNarrowed
	}
	if !s.d.Containers() {
		return box.Person{}, bad("this box is not set up to run code: its configuration has no [containers] section")
	}
	return s.d.Box.Person(p.Person)
}

func containersGiveSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	who, err := s.containersGive(a, raw)
	if err != nil {
		return shown{}, err
	}
	return say("Let %q run code on this box. Their personas can then run commands in containers that use this machine's memory, processors and disk, within the limits in its configuration, until you take it back.", who.Name)
}

func containersGiveRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	who, err := s.containersGive(a, raw)
	if err != nil {
		return nil, err
	}
	switch err := s.d.GiveContainers(who.ID); {
	case errors.Is(err, box.ErrNoRange):
		return nil, conflict("this box has given out every range of users it has, one to each person with containers; it has none for another")
	case errors.Is(err, daemon.ErrNoContainers):
		return nil, bad(err.Error())
	case err != nil:
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// handleContainersOff takes containers back from a person. Taking away asks
// for no passkey, as everywhere else. What is running in theirs is stopped,
// and no file is removed by it.
func (s *Server) handleContainersOff(w http.ResponseWriter, r *http.Request, a *authn) {
	if !a.person.Operator || a.device.Narrowed {
		s.fail(w, r, errNotFound)
		return
	}
	who, err := s.d.Box.Person(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.d.TakeContainers(who.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
