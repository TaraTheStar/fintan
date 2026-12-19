// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/TaraTheStar/fintan/internal/daemon"
)

type modelJSON struct {
	// Name is the model's name at the endpoint, and how a conversation
	// names it. The default is also reached by the empty name.
	Name    string `json:"name"`
	Label   string `json:"label"`
	Default bool   `json:"default,omitempty"`
	// Images says it can see pictures, so the page knows whether to take
	// them.
	Images bool `json:"images,omitempty"`
}

// modelsFor is what a person may choose from. A restricted model they have
// not been offered is left out, not marked: they are not told it exists.
func (s *Server) modelsFor(person string) ([]modelJSON, error) {
	models, err := s.d.ModelsFor(person)
	if err != nil {
		return nil, err
	}
	out := make([]modelJSON, 0, len(models))
	for _, m := range models {
		out = append(out, modelJSON{Name: m.Name, Label: m.Label, Default: m.Default, Images: m.Vision})
	}
	return out, nil
}

// handleConversationModel changes the model a conversation is answered by.
// The session alone is enough: every model a person is offered is one the
// operator chose to offer them, so picking among them grants nothing.
func (s *Server) handleConversationModel(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Model string `json:"model"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch err := a.home.SetModel(c.ID, in.Model); {
	case errors.Is(err, daemon.ErrNoSuchModel):
		s.fail(w, r, bad(err.Error()))
	case errors.Is(err, daemon.ErrBusy):
		s.fail(w, r, conflict("wait for this answer to finish, then change the model"))
	case err != nil:
		s.fail(w, r, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// ---- offering a restricted model ----

type modelOfferParams struct {
	Person string `json:"person"`
	Model  string `json:"model"`
}

// modelOffer checks an offer and names its two ends. Only the operator
// offers, and only a model the configuration marks as restricted: the others
// are everybody's already.
func (s *Server) modelOffer(a *authn, raw json.RawMessage) (person, personName string, m daemon.Model, err error) {
	var p modelOfferParams
	if err := decodeParams(raw, &p); err != nil {
		return "", "", daemon.Model{}, err
	}
	if !a.person.Operator {
		return "", "", daemon.Model{}, forbidden("only the operator says who may use a model")
	}
	if a.device.Narrowed {
		return "", "", daemon.Model{}, errNarrowed
	}
	who, err := s.d.Box.Person(p.Person)
	if err != nil {
		return "", "", daemon.Model{}, err
	}
	for _, listed := range s.d.Models() {
		if listed.Name == p.Model && listed.Restricted {
			if who.Operator {
				return "", "", daemon.Model{}, bad("the operator is offered every model already")
			}
			return who.ID, who.Name, listed, nil
		}
	}
	return "", "", daemon.Model{}, bad("there is no such restricted model")
}

func modelOfferSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	_, name, m, err := s.modelOffer(a, raw)
	if err != nil {
		return shown{}, err
	}
	return say("Let %q use the model %q. They can choose it for their conversations until you take it back.", name, m.Label)
}

func modelOfferRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	person, _, m, err := s.modelOffer(a, raw)
	if err != nil {
		return nil, err
	}
	if err := s.d.Box.OfferModel(person, m.Name); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// handleModelWithdraw takes a restricted model back from a person. Taking
// away asks for no passkey, as everywhere else: it narrows what someone can
// do. Their conversations on it go back to the default at their next turn.
func (s *Server) handleModelWithdraw(w http.ResponseWriter, r *http.Request, a *authn) {
	if !a.person.Operator || a.device.Narrowed {
		s.fail(w, r, errNotFound)
		return
	}
	var in struct {
		Model string `json:"model"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	who, err := s.d.Box.Person(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.d.Box.WithdrawModel(who.ID, in.Model); err != nil {
		s.fail(w, r, err)
		return
	}
	home, err := s.d.Home(who.ID)
	if err == nil {
		err = home.ModelWithdrawn(in.Model)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
